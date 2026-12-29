package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"sync/atomic"
	"time"
)

// The output belongs to the device. Decoders and their cancellation belong
// to individual tracks. One output clock drives progress and end-of-track.
const frameSize = 48000 * 2 * 2 / 50

type pcmFrame struct {
	data []byte
	err  error
}
type songFrames struct {
	cancel context.CancelFunc
	stream *Stream
	frames chan pcmFrame
	first  bool
	last   time.Time
}
type outputSession struct {
	p        *Player
	ctx      context.Context
	close    context.CancelFunc
	sink     string
	reader   *io.PipeReader
	writer   *io.PipeWriter
	attached chan struct{}
	listener atomic.Bool
	// Protected by p.mu.
	song      *songFrames
	paused    bool
	transport *Stream
}

func (p *Player) managed() bool { return p.mi != nil && (p.output == "pulse" || p.output == "radio") }
func audioSinks(ctx context.Context) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	b, e := exec.CommandContext(ctx, "pactl", "list", "short", "sinks").Output()
	if e != nil {
		return nil, fail("未连接宿主机音频服务，请检查 PulseAudio 套接字挂载和权限")
	}
	out := []string{}
	for _, line := range strings.Split(string(b), "\n") {
		f := strings.Fields(line)
		if len(f) > 1 {
			out = append(out, f[1])
		}
	}
	return out, nil
}
func (p *Player) setOutput(v Request) error {
	if p.mi == nil {
		return fail("请先选择实体音箱")
	}
	switch v.Value {
	case "pulse":
		sinks, e := audioSinks(p.ctx)
		if e != nil {
			return e
		}
		found := false
		for _, s := range sinks {
			if s == v.Name {
				found = true
			}
		}
		if !found {
			return fail("请选择已连接的音频端点")
		}
	case "radio", "legacy":
		v.Name = ""
	default:
		return fail("不支持的输出模式")
	}
	if p.path != "" || p.starting() {
		return fail("请先停止播放，再切换输出")
	}
	p.output, p.sink = v.Value, v.Name
	p.a.set("sink:"+p.dev.ID, p.sink)
	p.a.set("output:"+p.dev.ID, p.output)
	p.log("输出设置", "已保存 · "+p.output, time.Now())
	return nil
}
func (a *App) register(s *Stream) string {
	path := "/stream/" + id() + s.suffix()
	a.streamMu.Lock()
	defer a.streamMu.Unlock()
	for k, old := range a.streams {
		if time.Now().After(old.exp) || (old.ctx.Err() != nil && old.completeUntil.Load() <= time.Now().UnixMilli()) {
			delete(a.streams, k)
		}
	}
	a.streams[path] = s
	return path
}
func (p *Player) openOutput(s *Stream) (*Stream, error) {
	o := p.session
	var dispatch *Stream
	if o == nil {
		ctx, cancel := context.WithCancel(p.ctx)
		o = &outputSession{p: p, ctx: ctx, close: cancel, attached: make(chan struct{})}
		p.session = o
		if p.output == "pulse" {
			if p.sink == "" {
				return nil, fail("未选择音频端点")
			}
			o.sink = p.sink
			p.path = "pulse:" + id()
			close(o.attached)
		} else {
			o.reader, o.writer = io.Pipe()
			context.AfterFunc(ctx, func() { o.reader.Close(); o.writer.Close() })
			transport := &Stream{ctx: ctx, p: p, radio: o, mp3: true, label: s.label, t: s.t, start: s.start, exp: time.Now().Add(24 * time.Hour), first: make(chan struct{})}
			o.transport = transport
			p.path = p.a.register(transport)
			if p.startup != nil {
				dispatch = transport
			} else if err := p.dispatch(transport, false); err != nil {
				return nil, err
			}
		}
		var timeout <-chan time.Time
		if p.startup == nil {
			timeout = time.After(6 * time.Second)
		}
		go o.run(timeout)
	}
	return dispatch, nil
}

// Once pause has been acknowledged the receiver can connect while the
// actual recording is still being selected. No fake song is enqueued.
func (p *Player) primeRadio(v *voiceStartup) {
	if p.session != nil || p.output != "radio" || !p.a.hasSource() {
		return
	}
	transport, err := p.openOutput(&Stream{label: v.label, start: v.start})
	if err != nil || transport == nil {
		return
	}
	p.log(v.label, "连续流预连接 · 等待选曲时静音保活", v.start)
	go func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		if p.startup != v || p.session != transport.radio || v.ctx.Err() != nil {
			return
		}
		err := p.dispatch(transport, false)
		if err == nil || p.startup != v || p.session != transport.radio || transport.radio.listener.Load() {
			return
		}
		if transport.radio.song == nil {
			p.closeOutput()
			p.log(v.label, "预连接未成功 · 音频就绪后重试", v.start)
		} else {
			p.failed(v.label, err.Error(), v.start)
		}
	}()
}

func (p *Player) startOutput(s *Stream, source string) error {
	dispatch, err := p.openOutput(s)
	if err != nil {
		return err
	}
	o := p.session
	ctx, cancel := context.WithCancel(s.ctx)
	song := &songFrames{cancel: cancel, stream: s, frames: make(chan pcmFrame, 15)}
	o.song = song
	p.status = "缓冲中"
	mode := "容器连续流 · HTTP 降级"
	if o.sink != "" {
		mode = "容器推送 · 音频端点"
	}
	p.log(s.label, mode+" · "+source, s.start)
	go song.decode(ctx)
	// A speaker may wait for audio before acknowledging the cloud call.
	// Release the device lock in dispatch only after wiring up the decoder.
	if dispatch != nil {
		if err := p.dispatch(dispatch, false); err != nil && !o.listener.Load() {
			return err
		}
	}
	return nil
}

func (s *Stream) decodeInput(ctx context.Context) (io.ReadCloser, error) {
	if s.file == "@test" {
		b, e := embedded.ReadFile("assets/test.mp3")
		return io.NopCloser(bytes.NewReader(b)), e
	}
	if s.growing != nil {
		g := s.growing
		f, e := os.Open(g.part)
		if e != nil {
			f, e = os.Open(g.dst)
		}
		if e != nil {
			return nil, e
		}
		return struct {
			io.Reader
			io.Closer
		}{io.NewSectionReader(growingReader{g, f, ctx}, 0, g.size), f}, nil
	}
	if s.file != "" {
		if s.file == s.cache {
			return os.Open(s.file)
		}
		return os.OpenInRoot(s.p.a.dir+"/music", s.file)
	}
	res, e := external(ctx, s.remote, "GET", nil, nil)
	if e != nil {
		return nil, e
	}
	if res.StatusCode != 200 || !audioType(res.Header.Get("Content-Type")) {
		res.Body.Close()
		return nil, fail("上游音频不可用")
	}
	return res.Body, nil
}
func (t *songFrames) decode(ctx context.Context) {
	defer t.cancel()
	defer close(t.frames)

	emit := func(v pcmFrame) bool {
		select {
		case t.frames <- v:
			return true
		case <-ctx.Done():
			return false
		}
	}
	in, e := t.stream.decodeInput(ctx)
	if e != nil {
		emit(pcmFrame{err: fail("无法读取音频")})
		return
	}
	defer in.Close()
	args := []string{"-hide_banner", "-loglevel", "error", "-nostdin", "-protocol_whitelist", "pipe", "-format_whitelist", "mp3,flac,wav,aac,ogg,mov,matroska,webm,asf", "-i", "pipe:0"}
	if t.stream.offset > 0 {
		args = append(args, "-ss", fmt.Sprintf("%.3f", float64(t.stream.offset)/1000))
	}
	args = append(args, "-vn", "-ar", "48000", "-ac", "2", "-f", "s16le", "pipe:1")
	cmd := exec.CommandContext(ctx, "ffmpeg", args...)
	cmd.Stdin = in
	stdout, e := cmd.StdoutPipe()
	if e != nil || cmd.Start() != nil {
		emit(pcmFrame{err: fail("无法启动 FFmpeg 解码")})
		return
	}
	var size int64
	for {
		b := make([]byte, frameSize)
		n, err := io.ReadFull(stdout, b)
		if n > 0 {
			size += int64(n)
			if !emit(pcmFrame{data: b[:n]}) {
				break
			}
		}
		if err != nil {
			break
		}
	}
	err := cmd.Wait()
	seconds := int(size / (48000 * 4))
	if ctx.Err() == nil && (err != nil || size == 0 || shortAudio(seconds+int(t.stream.offset/1000), t.stream.t.Duration)) {
		emit(pcmFrame{err: fail("解码失败或音频被截断，请检查来源")})
	}
}

func (o *outputSession) serve(w *audioWriter, r *http.Request) {
	w.Header().Set("Content-Type", "audio/mpeg")
	w.Header().Set("Accept-Ranges", "none")
	w.Header().Set("Cache-Control", "no-store")
	if r.Method == "HEAD" {
		w.WriteHeader(200)
		return
	}
	if !o.listener.CompareAndSwap(false, true) {
		w.WriteHeader(204)
		return
	}
	w.WriteHeader(200)
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
	close(o.attached)
	log.Printf("radio device=%q event=connected", o.p.dev.Name)
	stop := context.AfterFunc(r.Context(), func() { o.fail("连续流连接已断开，请重新播放") })
	defer stop()
	buf := make([]byte, 8192)
	for {
		n, e := o.reader.Read(buf)
		if n > 0 {
			rc := http.NewResponseController(w.ResponseWriter)
			_ = rc.SetWriteDeadline(time.Now().Add(6 * time.Second))
			if _, err := w.Write(buf[:n]); err != nil {
				o.fail("连续流写入失败，请重新播放")
				return
			}
			_ = rc.Flush()
			o.confirmAudio()
		}
		if e != nil {
			return
		}
	}
}

// Silence while looking up a song must not complete voice startup.
func (o *outputSession) confirmAudio() {
	p := o.p
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.session == o {
		p.misses = 0
	}
	if p.session == o && p.startup != nil && o.song != nil && o.song.first && p.started(time.Now()) {
		p.status = "播放中"
		p.preloadNext(o.song.stream)
	}
}
func (o *outputSession) fail(message string) {
	p := o.p
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.session != o || o.ctx.Err() != nil {
		return
	}
	if o.transport != nil {
		if !o.listener.Load() && p.startup == nil {
			p.diagnoseMissing(o.transport)
		}
		log.Printf("radio device=%q event=disconnect attached=%t has_song=%t reason=%q", p.dev.Name, o.listener.Load(), o.song != nil, message)
	}
	if v := p.startup; v != nil && v.reused && o.transport != nil && o.song != nil && v.ctx.Err() == nil {
		// A wake-up can close the previous HTTP request just after selection.
		// Reconnect only the lost transport, once, under the original deadline.
		v.reused = false
		s := o.song.stream
		o.song.cancel()
		p.closeOutput()
		p.elapsed = 0
		p.log(v.label, "旧连续流在切歌时断开 · 重新连接一次", v.start)
		if e := p.startOutput(s, "重新连接"); e != nil && p.startup == v {
			p.failed(v.label, e.Error(), v.start)
		}
		return
	}
	if p.startup != nil && o.song == nil {
		p.startup.reused = false
		// The previous connection can disappear while selecting a replacement.
		p.closeOutput()
		p.log(p.pendingLabel, "连续流断开 · 保留本次选曲，音频就绪后重连", p.startup.start)
		return
	}
	p.failed(p.pendingLabel, message, time.Now())
}
func (o *outputSession) run(timeout <-chan time.Time) {
	select {
	case <-o.ctx.Done():
		return
	case <-o.attached:
	case <-timeout:
		o.fail("连续流未连接，请检查音箱或改用兼容模式")
		return
	}
	var cmd *exec.Cmd
	if o.sink != "" {
		cmd = exec.CommandContext(o.ctx, "pacat", "--playback", "--raw", "--device="+o.sink, "--format=s16le", "--rate=48000", "--channels=2", "--latency-msec=100")
	} else {
		cmd = exec.CommandContext(o.ctx, "ffmpeg", "-loglevel", "error", "-nostdin", "-probesize", "32", "-analyzeduration", "0", "-f", "s16le", "-ar", "48000", "-ac", "2", "-i", "pipe:0", "-codec:a", "libmp3lame", "-b:a", "192k", "-write_xing", "0", "-id3v2_version", "0", "-flush_packets", "1", "-f", "mp3", "pipe:1")
		cmd.Stdout = o.writer
	}
	in, e := cmd.StdinPipe()
	if e != nil || cmd.Start() != nil {
		o.fail("无法启动音频输出，请检查端点配置")
		return
	}
	finished := make(chan error, 1)
	go func() { finished <- cmd.Wait() }()
	defer in.Close()
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	silent := make([]byte, frameSize)
	watchdog := time.AfterFunc(10*time.Second, func() { o.fail("音频输出超时，请检查端点") })
	defer watchdog.Stop()
	for {
		select {
		case <-o.ctx.Done():
			return
		case <-finished:
			o.fail("音频输出已断开，请检查端点后重播")
			return
		case <-tick.C:
		}
		data, song, end := o.nextFrame()
		if end {
			in.Close()
			select {
			case err := <-finished:
				if err != nil {
					o.fail("音频输出异常结束")
					return
				}
			case <-o.ctx.Done():
				return
			}
			o.finish(song)
			return
		}
		if data == nil {
			data = silent
		}
		if _, e := in.Write(data); e != nil {
			o.fail("音频输出中断，请检查端点")
			return
		}
		watchdog.Reset(10 * time.Second)
		if song != nil {
			o.advance(song, len(data))
		}
	}
}

func (o *outputSession) nextFrame() ([]byte, *songFrames, bool) {
	p := o.p
	p.mu.Lock()
	defer p.mu.Unlock()
	song := o.song
	if p.session != o || song == nil || o.paused {
		return nil, nil, false
	}
	s := song.stream
	select {
	case frame, ok := <-song.frames:
		if frame.err != nil {
			o.recoverSong(s, frame.err.Error())
			return nil, nil, false
		}
		if !ok {
			if n := p.successor(); p.startup == nil && s.t.ID != "@test" && n < len(p.queue) {
				p.pos = n
				p.persist()
				p.log(s.label, "自动续播 · "+p.queue[n].Artist+" / "+p.queue[n].Title, s.start)
				p.begin(p.queue[n], "", false)
				return nil, nil, false
			}
			return nil, song, true
		}
		song.last = time.Now()
		for i := 0; i+1 < len(frame.data); i += 2 {
			sample := int16(binary.LittleEndian.Uint16(frame.data[i:]))
			binary.LittleEndian.PutUint16(frame.data[i:], uint16(int(sample)*p.volume/100))
		}
		return frame.data, song, false
	default:
		if song.last.IsZero() {
			song.last = time.Now()
		}
		if p.startup == nil && time.Since(song.last) > 10*time.Second {
			o.recoverSong(s, "解码或上游超时")
		}
		return nil, nil, false
	}
}
func (o *outputSession) advance(song *songFrames, n int) {
	p := o.p
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.session != o || o.song != song || o.paused {
		return
	}
	p.elapsed += int64(n) / 192
	if o.sink != "" {
		p.started(time.Now())
	}
	if p.startup == nil {
		p.status = "播放中"
	}
	if song.first {
		return
	}
	song.first = true
	s := song.stream
	if p.startup == nil {
		p.preloadNext(s)
	}
	if s.sourceID != "" {
		p.a.db.Exec("insert into pulls(id,n) values(?,1) on conflict(id) do update set n=n+1", s.sourceID)
	}
	log.Printf("output mode=%s pcm_first_ms=%d", p.output, time.Since(s.start).Milliseconds())
	p.log(s.label, fmt.Sprintf("容器开始输出 · %s / %s", s.t.Artist, s.t.Title), s.start)
}
func (o *outputSession) finish(song *songFrames) {
	p := o.p
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.session != o {
		return
	}
	if o.transport != nil {
		o.transport.completeUntil.Store(time.Now().Add(30 * time.Second).UnixMilli())
	}
	if o.song != song { // A new request arrived while draining the final frame.
		o.close()
		p.session = nil
		p.path = ""
		if o.song != nil {
			if e := p.startOutput(o.song.stream, "重新连接"); e != nil {
				if p.serial == o.song.stream.gen {
					p.failed(o.song.stream.label, e.Error(), o.song.stream.start)
				}
			}
		}
		return
	}
	p.status = "播放结束"
	if song.stream.t.ID == "@test" {
		p.status = "测试结束，请确认是否出声"
	}
	p.log(song.stream.label, p.status, song.stream.start)
	p.invalidate()
}
