package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type Stream struct {
	growing                       *growingMP3
	completeUntil                 atomic.Int64
	probeSent                     atomic.Bool
	accessMu                      sync.Mutex
	lastAccess                    string
	lastTime                      time.Time
	suppressed                    int
	firstAt                       time.Time
	p                             *Player
	t                             Track
	ctx                           context.Context
	gen                           uint64
	start, exp                    time.Time
	file, remote, cache           string
	once                          sync.Once
	mp3                           bool
	sourceID                      string
	gotRequest, gotGET, delivered atomic.Bool
	first                         chan struct{}
}

func (a *App) resolve(ctx context.Context, t Track) (*Stream, string, error) {
	return a.resolveModel(ctx, ctx, t, false)
}
func (a *App) resolveModel(ctx, playback context.Context, t Track, mp3 bool) (*Stream, string, error) {
	s := &Stream{t: t, ctx: playback, mp3: mp3}
	if t.Platform == "local" {
		for _, l := range a.local() {
			if l.ID == t.ID {
				s.file = l.ID
				if mp3 && l.ID != "@test" {
					file, e := a.prepareMP3(ctx, s, "", l.ID, "320k")
					if e != nil {
						return nil, "", e
					}
					s.file = file
					s.cache = file
				}
				return s, "本地", nil
			}
		}
		return nil, "", fail("文件不存在")
	}
	if !strings.Contains(" kw kg wy tx mg ", " "+t.Platform+" ") || len(t.Platform) != 2 || strings.ContainsAny(t.ID, "/\\?#") || t.ID == ".." || t.ID == "." {
		return nil, "", fail("歌曲标识无效")
	}
	pref := envDefault(a.get("quality"), "320k")
	if mp3 && pref == "flac" {
		pref = "320k"
	}
	qualities := qualityOrder(pref)
	if mp3 {
		for _, q := range qualities {
			path := cacheName(a.dir, t, "oh2-"+q)
			if stat, e := os.Stat(path); e == nil && stat.Size() > 0 {
				s.cache = path
				s.file = path
				os.Chtimes(path, time.Now(), time.Now())
				return s, "MP3 缓存 · " + q, nil
			}
		}
	}
	if file, quality := a.findCache(t, pref); file != "" {
		if mp3 {
			if prepared, e := a.prepareMP3(ctx, s, "", file, quality); e == nil {
				s.file = prepared
				s.cache = prepared
				return s, "MP3 缓存 · " + quality, nil
			}
		} else {
			s.file = file
			s.cache = file
			os.Chtimes(file, time.Now(), time.Now())
			return s, "缓存 · " + quality, nil
		}
	}
	budget, cancel := context.WithTimeout(ctx, 21*time.Second)
	defer cancel()
	var err error
	for _, q := range qualities {
		if budget.Err() != nil {
			break
		}
		var name string
		s.cache = cacheName(a.dir, t, q)
		stage := budget
		stop := func() {}
		if mp3 && q == "320k" {
			stage, stop = context.WithTimeout(budget, 7*time.Second)
		}
		name, err = a.raceSources(stage, s, t, q)
		stop()
		if err == nil {
			return s, name + " · " + q, nil
		}
	}
	if err == nil {
		err = fail("解析超时")
	}
	return nil, "", err
}
func cacheName(dir string, t Track, quality string) string {
	if t.Platform == "wy" {
		quality = "song-id-v2:" + quality
	}
	return fmt.Sprintf("%s/cache/%x", dir, sha256.Sum256([]byte(enc([]string{t.Platform, t.ID, quality}))))
}
func (a *App) raceSources(ctx context.Context, s *Stream, t Track, quality string) (string, error) {
	sources := a.sources(true)
	if len(sources) == 0 {
		return "", fail("请先添加授权音源")
	}
	job, cancel := context.WithTimeout(ctx, 18*time.Second)
	var workers sync.WaitGroup
	defer workers.Wait()
	defer cancel()
	type result struct{ link, name, id string }
	ch := make(chan result, len(sources))
	for i, source := range sources {
		workers.Go(func() {
			if i >= 3 {
				select {
				case <-time.After(time.Duration(i) * 500 * time.Millisecond):
				case <-job.Done():
					return
				}
			}
			link, e := source.parse(job, t, quality)
			if e == nil && !s.mp3 {
				probe, err := external(job, link, "GET", map[string]string{"Range": "bytes=0-1023"}, nil)
				if err != nil {
					e = err
				} else {
					ct := probe.Header.Get("Content-Type")
					if probe.StatusCode != 206 && probe.StatusCode != 200 || !audioType(ct) {
						e = fail("无可播媒体")
					}
					probe.Body.Close()
				}
			}
			if job.Err() != nil {
				return
			}
			if e != nil {
				a.db.Exec("update sources set bad=bad+1 where id=?", source.ID)
				link = ""
			}
			ch <- result{link, source.Name, source.ID}
		})
	}
	for range sources {
		select {
		case <-job.Done():
			return "", fail("解析超时")
		case r := <-ch:
			if r.link != "" {
				if s.mp3 {
					prefetch, stop := context.WithTimeout(job, 5*time.Second)
					file, e := a.prepareMP3(prefetch, s, r.link, "", quality)
					stop()
					if e != nil {
						if job.Err() != nil {
							return "", fail("预缓存超时")
						}
						log.Printf("prepare source=%q quality=%s failed=%q", r.name, quality, e.Error())
						a.db.Exec("update sources set bad=bad+1 where id=?", r.id)
						continue
					}
					s.file = file
					s.cache = file
				} else {
					s.remote = r.link
				}
				s.sourceID = r.id
				a.db.Exec("update sources set ok=ok+1 where id=?", r.id)
				return r.name, nil
			}
		}
	}
	return "", fail("所有来源均不可用")
}
func audioType(ct string) bool {
	return strings.HasPrefix(ct, "audio/") || strings.HasPrefix(ct, "application/octet-stream") || strings.HasPrefix(ct, "video/mp4")
}
func (a *App) stream(w http.ResponseWriter, r *http.Request) {
	a.streamMu.RLock()
	s := a.streams[r.URL.Path]
	a.streamMu.RUnlock()
	start := time.Now()
	tw := &audioWriter{ResponseWriter: w, s: s}
	if s == nil || s.shouldLog(r, start) {
		logAccess(r, 0, 0, start)
		defer func() { logAccess(r, tw.status, tw.bytes, start) }()
	}
	if s != nil && (r.Method == "GET" || r.Method == "HEAD") && s.completeUntil.Load() > start.UnixMilli() {
		w.Header().Set("Cache-Control", "no-store")
		tw.WriteHeader(http.StatusNoContent)
		return
	}
	if s != nil && s.ctx.Err() == nil {
		s.gotRequest.Store(true)
		if r.Method == "GET" {
			s.gotGET.Store(true)
		}
	}

	if s == nil || time.Now().After(s.exp) || s.ctx.Err() != nil || r.Method != "GET" && r.Method != "HEAD" {
		tw.status = 404
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Cache-Control", "private,no-store")
	if s.mp3 {
		w.Header().Set("Content-Type", "audio/mpeg")
	}
	w = tw
	if s.file == "@test" {
		b, _ := embedded.ReadFile("assets/test.mp3")
		full := r.Method == "GET" && (r.Header.Get("Range") == "" || r.Header.Get("Range") == "bytes=0-")
		if s.p.mi != nil && full && s.probeSent.Load() {
			tw.WriteHeader(http.StatusNoContent)
			return
		}
		http.ServeContent(tw, r, "test.mp3", time.Time{}, bytes.NewReader(b))
		if s.p.mi != nil && tw.bytes == int64(len(b)) {
			s.probeSent.Store(true)
		}
		return
	}
	if s.growing != nil {
		s.growing.serve(tw, r)
		return
	}
	if s.file != "" {
		var f *os.File
		var e error
		name := s.file
		if s.file == s.cache {
			f, e = os.Open(s.cache)
		} else {
			f, e = os.OpenInRoot(a.dir+"/music", name)
		}
		if e != nil {
			http.NotFound(w, r)
			return
		}
		defer f.Close()
		if s.convertFLAC() {
			var head [4]byte
			f.ReadAt(head[:], 0)
			if string(head[:]) == "fLaC" {
				s.transcode(tw, r, f)
				return
			}
		}
		http.ServeContent(tw, r, name, time.Time{}, f)
		return
	}
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	stop := context.AfterFunc(s.ctx, cancel)
	defer stop()
	h := map[string]string{}
	if v := r.Header.Get("Range"); v != "" {
		h["Range"] = v
	}
	if s.convertFLAC() {
		delete(h, "Range")
	}
	res, e := external(ctx, s.remote, r.Method, h, nil)
	if e != nil {
		http.Error(w, "upstream", 502)
		return
	}
	defer res.Body.Close()
	if res.StatusCode == 416 {
		w.Header().Set("Content-Range", res.Header.Get("Content-Range"))
		w.WriteHeader(416)
		return
	}
	if (res.StatusCode != 200 && res.StatusCode != 206) || !audioType(res.Header.Get("Content-Type")) {
		http.Error(w, "upstream", 502)
		return
	}
	if s.convertFLAC() && strings.Contains(strings.ToLower(res.Header.Get("Content-Type")), "flac") {
		s.transcode(tw, r, res.Body)
		return
	}
	if s.convertFLAC() && r.Header.Get("Range") != "" {
		res.Body.Close()
		res, e = external(ctx, s.remote, r.Method, map[string]string{"Range": r.Header.Get("Range")}, nil)
		if e != nil {
			http.Error(w, "upstream", 502)
			return
		}
		defer res.Body.Close()
		if res.StatusCode != 200 && res.StatusCode != 206 || !audioType(res.Header.Get("Content-Type")) {
			http.Error(w, "upstream", 502)
			return
		}
	}
	for _, k := range []string{"Content-Type", "Content-Range", "Content-Length", "Accept-Ranges"} {
		if v := res.Header.Get(k); v != "" {
			w.Header().Set(k, v)
		}
	}
	tw.WriteHeader(res.StatusCode)
	if r.Method == "HEAD" {
		return
	}
	var dst io.Writer = tw
	full := res.StatusCode == 200 || res.Header.Get("Content-Range") == fmt.Sprintf("bytes 0-%d/%d", res.ContentLength-1, res.ContentLength)
	if full && res.ContentLength > 0 && res.ContentLength <= 128<<20 {
		if f, e := os.CreateTemp(filepath.Dir(s.cache), "part-"); e == nil {
			defer os.Remove(f.Name())
			dst = io.MultiWriter(tw, f)
			n, err := io.Copy(dst, res.Body)
			f.Close()
			if err == nil && n == res.ContentLength {
				os.Rename(f.Name(), s.cache)
				trimCache(filepath.Dir(s.cache))
			}
			return
		}
	}
	io.Copy(dst, res.Body)
}

type audioWriter struct {
	http.ResponseWriter
	s      *Stream
	status int
	bytes  int64
}

func (w *audioWriter) WriteHeader(n int) { w.status = n; w.ResponseWriter.WriteHeader(n) }
func (w *audioWriter) Write(b []byte) (int, error) {
	s := w.s
	if s.ctx.Err() != nil {
		return 0, context.Canceled
	}
	if w.status == 0 {
		w.status = 200
	}
	n, e := w.ResponseWriter.Write(b)
	w.bytes += int64(n)
	if n > 0 && e == nil && (w.status == 200 || w.status == 206) {
		s.once.Do(func() {
			s.firstAt = time.Now()
			s.delivered.Store(true)
			if f, ok := w.ResponseWriter.(http.Flusher); ok {
				f.Flush()
			}
			p := s.p
			if s.first != nil {
				close(s.first)
			}
			if s.sourceID != "" {
				p.a.db.Exec("insert into pulls(id,n) values(?,1) on conflict(id) do update set n=n+1", s.sourceID)
			}
			log.Printf("stream device=%q model=%q method=GET status=%d first_bytes=%d first_byte_ms=%d", p.dev.Name, p.dev.Model, w.status, n, s.firstAt.Sub(s.start).Milliseconds())
			p.log(s.t.Title, "已发送首包", s.start)
		})
	}
	return n, e
}
func trimCache(dir string) {
	list, _ := os.ReadDir(dir)
	var files []os.FileInfo
	var size int64
	for _, v := range list {
		if strings.HasPrefix(v.Name(), "part-") {
			continue
		}
		if f, e := v.Info(); e == nil {
			files = append(files, f)
			size += f.Size()
		}
	}
	sort.Slice(files, func(i, j int) bool { return files[i].ModTime().Before(files[j].ModTime()) })
	for _, f := range files {
		if size <= 4<<30 {
			break
		}
		if os.Remove(filepath.Join(dir, f.Name())) == nil {
			size -= f.Size()
		}
	}
}

func (s *Stream) convertFLAC() bool {
	switch s.p.dev.Model {
	case "L05B", "L05C", "LX06", "L16A":
		return true
	}
	return false
}

var converters = make(chan struct{}, 2)

func (s *Stream) transcode(w http.ResponseWriter, r *http.Request, input io.Reader) {
	w.Header().Set("Content-Type", "audio/mpeg")
	if r.Method == "HEAD" {
		return
	}
	select {
	case converters <- struct{}{}:
		defer func() { <-converters }()
	default:
		http.Error(w, "busy", 503)
		return
	}
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	stop := context.AfterFunc(s.ctx, cancel)
	defer stop()
	cmd := exec.CommandContext(ctx, "ffmpeg", "-v", "error", "-nostdin", "-protocol_whitelist", "pipe", "-f", "flac", "-i", "pipe:0", "-vn", "-ar", "44100", "-ac", "2", "-codec:a", "libmp3lame", "-b:a", "320k", "-f", "mp3", "pipe:1")
	cmd.Stdin = input
	cmd.Stdout = w
	if cmd.Run() != nil && ctx.Err() == nil {
		s.p.log(s.t.Title, "FLAC 转码失败", s.start)
	}
}

func qualityOrder(pref string) []string {
	switch pref {
	case "flac":
		return []string{"flac", "320k", "128k"}
	case "320k":
		return []string{"320k", "128k"}
	default:
		return []string{"128k"}
	}
}
func (a *App) findCache(t Track, pref string) (string, string) {
	for _, quality := range qualityOrder(pref) {
		path := cacheName(a.dir, t, quality)
		if fi, e := os.Stat(path); e == nil && fi.Size() > 0 {
			return path, quality
		}
	}
	return "", ""
}

func (a *App) hasMP3Cache(t Track, pref string) bool {
	for _, q := range qualityOrder(pref) {
		if stat, e := os.Stat(cacheName(a.dir, t, "oh2-"+q)); e == nil && stat.Size() > 0 {
			return true
		}
	}
	return false
}

// Limit identical reconnects without hiding range changes or the first late request.
func (s *Stream) shouldLog(r *http.Request, now time.Time) bool {
	host, _, _ := net.SplitHostPort(r.RemoteAddr)
	key := host + " " + r.Method + " " + r.Header.Get("Range")
	if s.completeUntil.Load() > now.UnixMilli() {
		key += " ended"
	}
	s.accessMu.Lock()
	defer s.accessMu.Unlock()
	if s.lastAccess == key && now.Sub(s.lastTime) < 5*time.Second {
		s.suppressed++
		return false
	}
	if s.suppressed > 0 {
		log.Printf("stream duplicate_requests=%d", s.suppressed)
		s.suppressed = 0
	}
	s.lastAccess = key
	s.lastTime = now
	return true
}
