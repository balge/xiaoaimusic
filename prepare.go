package main

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// OH2 has not been verified with lossless playback. Give it a seekable MP3
// with known length even when the source reports a different codec.
func (p *Player) resolveTrack(ctx context.Context, t Track) (*Stream, string, error) {
	return p.resolveFor(ctx, ctx, t)
}
func (p *Player) resolveFor(ctx, playback context.Context, t Track) (*Stream, string, error) {
	if t.LegacyWY {
		repairCtx, stop := context.WithTimeout(ctx, p.a.platformTimeout())
		defer stop()
		repaired, err := repairWY(repairCtx, t)
		if err != nil {
			return nil, "", err
		}
		t = repaired
	}
	if p.dev.Model != "OH2" || p.mi == nil {
		return p.a.resolveModel(ctx, playback, t, false)
	}
	p.mu.Lock()
	if p.ready.matches(t) && !retrying(ctx) {
		ctx = context.WithValue(ctx, readyKey{}, p.ready)
		p.ready = nil
	}
	p.mu.Unlock()
	return p.a.resolveModel(ctx, playback, t, true)
}

const maxAudio = 128 << 20

func (a *App) prepareMP3(ctx context.Context, s *Stream, link, sourceFile, quality string) (string, error) {
	key := quality
	if s.t.Platform == "local" {
		st, e := os.Stat(filepath.Join(a.dir, "music", sourceFile))
		if e != nil {
			return "", fail("本地音频不可用")
		}
		key = fmt.Sprintf("local-%d-%d", st.Size(), st.ModTime().UnixNano())
	}
	dst := cacheName(a.dir, s.t, "oh2-"+key)
	if !retrying(ctx) && usableCache(s.t, dst) {
		os.Chtimes(dst, time.Now(), time.Now())
		return dst, nil
	}
	var in io.ReadCloser
	var size int64 = -1
	// Before first dispatch the shorter resolution deadline applies. Once
	// buffered, the download belongs to playback and survives a winning race.
	ctxBody, cancelBody := context.WithTimeout(s.ctx, max(90*time.Second, a.platformTimeout()+30*time.Second))
	stop := context.AfterFunc(ctx, cancelBody)
	handedOff := false
	defer func() {
		if !handedOff {
			stop()
			cancelBody()
			if in != nil {
				in.Close()
			}
		}
	}()
	if link != "" {
		res, e := external(ctxBody, link, http.MethodGet, nil, nil)
		if e != nil {
			return "", fail("上游连接失败")
		}
		if (res.StatusCode != 200 && (res.StatusCode != 206 || res.Header.Get("Content-Range") != fmt.Sprintf("bytes 0-%d/%d", res.ContentLength-1, res.ContentLength))) || !audioType(res.Header.Get("Content-Type")) {
			res.Body.Close()
			return "", fmt.Errorf("上游未返回完整音频 HTTP %d", res.StatusCode)
		}
		size = res.ContentLength
		in = res.Body
	} else {
		var e error
		if s.t.Platform == "local" {
			in, e = os.OpenInRoot(a.dir+"/music", sourceFile)
		} else {
			in, e = os.Open(sourceFile)
		}
		if e != nil {
			return "", fail("无法读取缓存或本地文件")
		}
	}

	if !plausibleSize(s.t, size) {
		return "", fail("音频长度与曲目时长不符")
	}
	if size > maxAudio {
		return "", fail("音频超过预缓存上限")
	}
	reader := bufio.NewReader(io.LimitReader(in, maxAudio+1))
	head, _ := reader.Peek(12)
	if len(head) < 4 {
		return "", fail("音频内容为空或过短")
	}
	file, e := os.CreateTemp(filepath.Dir(dst), "part-")
	if e != nil {
		return "", fail("缓存目录不可写")
	}
	defer func() {
		if !handedOff {
			file.Close()
			os.Remove(file.Name())
		}
	}()
	mp3 := string(head[:3]) == "ID3" || head[0] == 0xff && head[1]&0xe6 == 0xe2
	if mp3 && link != "" && size > startupBytes && size < maxAudio {
		if _, err := io.CopyN(file, reader, startupBytes); err != nil || ctx.Err() != nil || !stop() {
			return "", fail("MP3 起播缓冲失败")
		}
		g := &growingMP3{track: s.t, part: file.Name(), dst: dst, size: size, written: startupBytes, changed: make(chan struct{}), cancel: cancelBody}
		s.growing = g
		handedOff = true
		go g.download(ctxBody, in, file, reader)
		return dst, nil
	}
	if mp3 {
		n, e := io.Copy(file, reader)
		if e != nil || n > maxAudio || size >= 0 && n != size {
			return "", fail("音频下载不完整")
		}
	} else {
		select {
		case converters <- struct{}{}:
			defer func() { <-converters }()
		case <-ctx.Done():
			return "", ctx.Err()
		}
		rate := "320k"
		if quality == "128k" {
			rate = quality
		}
		cmd := exec.CommandContext(ctx, "ffmpeg", "-v", "error", "-nostdin", "-protocol_whitelist", "pipe", "-format_whitelist", "flac,wav,mp3,aac,ogg,mov,matroska,webm,asf", "-i", "pipe:0", "-vn", "-ar", "44100", "-ac", "2", "-codec:a", "libmp3lame", "-b:a", rate, "-fs", "134217728", "-f", "mp3", "pipe:1")
		cmd.Stdin = reader
		cmd.Stdout = file
		if e := cmd.Run(); e != nil {
			return "", fail("转码 MP3 失败")
		}
	}
	stat, e := file.Stat()
	if e != nil || stat.Size() < 512 || stat.Size() >= maxAudio || ctx.Err() != nil || file.Close() != nil {
		return "", fail("无法完成 MP3 预缓存")
	}
	if !completeAudio(ctx, s.t, file.Name()) {
		return "", fail("音频时长不足或无法校验")
	}
	if e = os.Rename(file.Name(), dst); e != nil {
		return "", fail("缓存写入失败")
	}
	trimCache(filepath.Dir(dst))
	return dst, nil
}
func (s *Stream) suffix() string {
	if s.file == "@test" || s.mp3 {
		return ".mp3"
	}
	if s.t.Platform == "local" {
		switch ext := strings.ToLower(filepath.Ext(s.file)); ext {
		case ".flac":
			if s.convertFLAC() {
				return ".mp3"
			}
			return ext
		case ".mp3", ".m4a", ".wav", ".ogg":
			return ext
		}
	}
	return ""
}
