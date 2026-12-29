package main

import (
	"bytes"
	"context"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestFieldShortAudio(t *testing.T) {
	p := testPlayer(t)
	old := client
	t.Cleanup(func() { client = old })
	tone, _ := embedded.ReadFile("assets/test.mp3")
	track := Track{Platform: "tx", ID: "short", Duration: 240}
	dst := cacheName(p.a.dir, track, "oh2-320k")
	for _, size := range []int64{148 << 10, -1, 1 << 20} {
		res := response("audio/mpeg", string(tone))
		res.ContentLength = size
		if size > 0 {
			res.Body = io.NopCloser(bytes.NewReader(bytes.Repeat(tone, int(size)/len(tone)+1)[:size]))
		}
		client = &http.Client{Transport: fakeTransport(func(*http.Request) (*http.Response, error) { return res, nil })}
		s := &Stream{t: track, ctx: p.ctx}
		_, err := p.a.prepareMP3(p.ctx, s, "https://example.org/fixture", "", "320k")
		if s.growing != nil {
			waitFor(t, func() bool { s.growing.mu.Lock(); defer s.growing.mu.Unlock(); return s.growing.done })
		} else if err == nil {
			t.Error("short audio accepted", size)
		}
		if _, err := os.Stat(dst); !os.IsNotExist(err) {
			t.Fatal("short audio cached", size)
		}
	}
	if err := os.WriteFile(dst, tone, 0600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := p.a.resolveModel(p.ctx, p.ctx, track, true); err == nil {
		t.Fatal("reused stale short cache")
	}
}

func TestFieldSourceHTTP(t *testing.T) {
	prev := client
	defer func() { client = prev }()
	var logs bytes.Buffer
	old := log.Writer()
	log.SetOutput(&logs)
	defer log.SetOutput(old)
	var reads atomic.Int32
	client = &http.Client{Transport: fakeTransport(func(r *http.Request) (*http.Response, error) {
		res := response("text/plain", "")
		res.Body = unreadError{&reads}
		res.StatusCode = 403
		return res, nil
	})}
	src := Source{Name: "mock", body: "https://example.org/secret"}
	_, e := src.parse(context.Background(), Track{Platform: "kw", ID: "song"}, "320k")
	if e == nil || reads.Load() != 0 || !strings.Contains(logs.String(), `source="mock"`) || !strings.Contains(logs.String(), "platform=kw") || !strings.Contains(logs.String(), "403") || strings.Contains(logs.String(), "secret") {
		t.Fatal(e, reads.Load(), logs.String())
	}
}

type unreadError struct{ reads *atomic.Int32 }

func (u unreadError) Read([]byte) (int, error) { u.reads.Add(1); return 0, io.EOF }
func (u unreadError) Close() error             { return nil }

func TestFieldVoiceParallel(t *testing.T) {
	p, sent := simulatedOH2(t)
	p.output = "radio"
	old := http.DefaultTransport
	lookup := make(chan bool, 8)
	pause := make(chan struct{})
	release := make(chan struct{})
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()
	http.DefaultTransport = fakeTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host != "api2.mina.mi.com" {
			lookup <- true
			return response("application/json", "{}"), nil
		}
		r.ParseForm()
		if strings.Contains(r.Form.Get("message"), "pause") {
			close(pause)
			select {
			case <-release:
			case <-r.Context().Done():
				return nil, r.Context().Err()
			}
		}
		return old.RoundTrip(r)
	})
	installTone(t, p)
	p.voice("我想听未命中")
	select {
	case <-pause:
	case <-time.After(time.Second):
		t.Fatal("no interrupt")
	}
	select {
	case <-lookup:
	case <-time.After(450 * time.Millisecond):
		t.Fatal("search waited for pause")
	}
	close(release)
	select {
	case <-sent:
	case <-time.After(time.Second):
		t.Fatal("no dispatch")
	}
	p.voice("停止")
}

func TestFieldRadioRecovery(t *testing.T) {
	p, sent := simulatedOH2(t)
	p.output = "radio"
	old := client
	t.Cleanup(func() { client = old })
	tone, _ := embedded.ReadFile("assets/test.mp3")
	var bad, good atomic.Int32
	for _, name := range []string{"broken", "backup"} {
		if e := p.a.changeSource(Request{Name: name, Value: "https://example.org/" + name}); e != nil {
			t.Fatal(e)
		}
	}
	client = &http.Client{Transport: fakeTransport(func(r *http.Request) (*http.Response, error) {
		switch r.URL.Path {
		case "/broken.mp3":
			bad.Add(1)
			return response("audio/mpeg", string(append([]byte("ID3"), make([]byte, 10000)...))), nil
		case "/ok.mp3":
			good.Add(1)
			return response("audio/mpeg", string(tone)), nil
		}
		if strings.Contains(r.URL.Path, "/broken/") {
			return response("text/plain", "https://example.org/broken.mp3"), nil
		}
		select {
		case <-time.After(120 * time.Millisecond):
		case <-r.Context().Done():
			return nil, r.Context().Err()
		}
		return response("text/plain", "https://example.org/ok.mp3"), nil
	})}
	track := Track{Title: "验证", Artist: "合成", ID: "test1", Platform: "tx"}
	if err := p.command(Request{Action: "start", Track: track}); err != nil {
		t.Fatal(err)
	}
	var addr string
	select {
	case r := <-sent:
		addr = r.addr
	case <-time.After(2 * time.Second):
		t.Fatal("not dispatched")
	}
	req := httptest.NewRequest("GET", addr, nil)
	req.RemoteAddr = "192.168.1.44:1111"
	done := make(chan struct{})
	go func() { defer close(done); p.a.handler().ServeHTTP(httptest.NewRecorder(), req) }()
	select {
	case <-done:
	case <-time.After(6 * time.Second):
		t.Fatal("stuck", p.view())
	}
	data, _ := os.ReadFile(cacheName(p.a.dir, track, "oh2-320k"))
	if !bytes.Equal(data, tone) || p.view()["status"] != "播放结束" || len(sent) != 0 || bad.Load() != 1 || good.Load() != 1 {
		t.Fatal(p.view(), bad.Load(), good.Load())
	}
}

func TestFieldPreconnectAndReuse(t *testing.T) {
	p, sent := simulatedOH2(t)
	p.output = "radio"
	installTone(t, p)
	if e := p.a.changeSource(Request{Name: "fixture", Value: "https://example.org"}); e != nil {
		t.Fatal(e)
	}
	prev := http.DefaultTransport
	gate := make(chan struct{})
	http.DefaultTransport = fakeTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host == "api2.mina.mi.com" {
			return prev.RoundTrip(r)
		}
		select {
		case <-gate:
		case <-r.Context().Done():
			return nil, r.Context().Err()
		}
		return response("application/json", "{}"), nil
	})
	p.voice("我想听未命中")
	var addr string
	select {
	case r := <-sent:
		addr = r.addr
	case <-time.After(1200 * time.Millisecond):
		t.Fatal("no preconnection before lookup")
	}
	req := httptest.NewRequest("GET", addr, nil)
	req.RemoteAddr = "192.168.1.44:1111"
	done := make(chan struct{})
	go func() { defer close(done); p.a.handler().ServeHTTP(httptest.NewRecorder(), req) }()
	waitFor(t, func() bool {
		p.mu.Lock()
		defer p.mu.Unlock()
		return p.session != nil && p.session.transport.delivered.Load()
	})
	if v := p.view(); v["status"] == "播放中" || len(v["queue"].([]Track)) != 0 {
		t.Fatal("silence counted as music", v)
	}
	close(gate)
	waitFor(t, func() bool { return p.view()["status"] == "播放中" })
	path := p.view()["path"]
	p.voice("给我放首歌")
	waitFor(t, func() bool { return p.view()["status"] == "播放中" })
	if len(sent) != 0 || p.view()["path"] != path {
		t.Fatal("changed live connection")
	}
	p.voice("停止")
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("open connection")
	}
}

func TestFieldWarmPlaylist(t *testing.T) {
	p, _ := simulatedOH2(t)
	old := client
	t.Cleanup(func() { client = old })
	if e := p.a.changeSource(Request{Name: "fixture", Value: "https://example.org"}); e != nil {
		t.Fatal(e)
	}
	var lookups, bodies atomic.Int32
	tone, _ := embedded.ReadFile("assets/test.mp3")
	client = &http.Client{Transport: fakeTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == "/fixture" {
			bodies.Add(1)
			return response("audio/mpeg", string(tone)), nil
		}
		lookups.Add(1)
		return response("text/plain", "https://example.org/fixture"), nil
	})}
	first := Track{Platform: "tx", Artist: "示例", ID: "1", Title: "一"}
	second := Track{Platform: "tx", Artist: "示例", ID: "2", Title: "二"}
	p.queue = []Track{first, second}
	p.pos = 0
	p.preloadNext(&Stream{ctx: p.ctx, t: first, start: time.Now(), gen: p.serial})
	waitFor(t, func() bool { p.mu.Lock(); defer p.mu.Unlock(); return p.ready.matches(second) })
	if bodies.Load() != 0 {
		t.Fatal("prefetch downloaded audio")
	}
	rows := []Track{first, second}
	p.prioritizeReady(rows)
	if rows[0] != second {
		t.Fatal("artist list didn't use warm track")
	}
	if _, _, e := p.resolveTrack(p.ctx, second); e != nil {
		t.Fatal(e)
	}
	if lookups.Load() != 1 || bodies.Load() != 1 {
		t.Fatal("duplicate lookup", lookups.Load(), bodies.Load())
	}
}

func TestFieldDiagnostics(t *testing.T) {
	msg := playbackSummary(M{"status": 2.0, "volume": 0.0, "url": "http://example.org/stream/secret"}, nil, 2)
	for _, part := range []string{"暂停", "音量 0", "容器流", "重启音箱"} {
		if !strings.Contains(msg, part) {
			t.Fatal(msg)
		}
	}
	if strings.Contains(msg, "secret") {
		t.Fatal(msg)
	}
}

func TestFieldResumeAtOffset(t *testing.T) {
	p, _ := simulatedOH2(t)
	old := client
	t.Cleanup(func() { client = old })
	if err := p.a.changeSource(Request{Name: "fixture", Value: "https://example.org"}); err != nil {
		t.Fatal(err)
	}
	tone, _ := embedded.ReadFile("assets/test.mp3")
	client = &http.Client{Transport: fakeTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == "/tone" {
			return response("audio/mpeg", string(tone)), nil
		}
		if r.URL.Path != "/url/wy/other/320k" {
			t.Error("used wrong recording", r.URL.Path)
		}
		return response("text/plain", "https://example.org/tone"), nil
	})}
	track := Track{Title: "测试", Artist: "示例", ID: "first", Platform: "tx"}
	other := track
	other.Platform, other.ID = "wy", "other"
	unrelated := other
	unrelated.ID, unrelated.Artist = "unrelated", "翻唱"
	p.queue = []Track{track}
	p.pos = 0
	p.elapsed = 1800
	p.output = "radio"
	ctx, cancel := context.WithCancel(p.ctx)
	p.cancel = cancel
	s := &Stream{ctx: ctx, start: time.Now(), t: track, sourceID: p.a.sources(true)[0].ID, gen: p.serial, variants: []Track{unrelated, other}}
	o := &outputSession{p: p, ctx: ctx, close: cancel, song: &songFrames{cancel: func() {}, stream: s}}
	p.session = o
	p.mu.Lock()
	o.recoverSong(s, "截断")
	p.mu.Unlock()
	waitFor(t, func() bool { return p.view()["queue"].([]Track)[0].Platform == "wy" })
	p.mu.Lock()
	replacement := o.song
	p.mu.Unlock()
	if replacement == nil || replacement.stream.offset != 800 || !replacement.stream.retried {
		t.Fatal("offset not preserved")
	}
	n := 0
	for frame := range replacement.frames {
		if frame.err != nil {
			t.Fatal(frame.err)
		}
		n += len(frame.data)
	}
	if n < 192000 || n > 290000 {
		t.Fatal("seek did not shorten fixture", n)
	}
	p.command(Request{Action: "stop"})
}

func TestFieldJSFallback(t *testing.T) {
	old := client
	defer func() { client = old }()
	client = &http.Client{Transport: fakeTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == "/first" {
			res := response("text/plain", "")
			res.StatusCode = 404
			return res, nil
		}
		return response("text/plain", "https://example.org/fixture"), nil
	})}
	s := Source{Kind: "JS", Name: "synthetic", body: `
 lx.on("request",()=>new Promise(resolve=>{
  lx.request("https://example.org/first",{},(err,res)=>{
   if(res.statusCode===404)lx.request("https://example.org/other",{},(e,r)=>resolve(r.body))
  })
 }))
 lx.send("inited",{status:true})`}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if u, e := s.parse(ctx, Track{Platform: "tx", ID: "test"}, "320k"); e != nil || u != "https://example.org/fixture" {
		t.Fatal("blocked script fallback", e)
	}
}

func TestFieldCompleteAudio(t *testing.T) {
	path := t.TempDir() + "/tone.mp3"
	if e := exec.Command("ffmpeg", "-v", "error", "-f", "lavfi", "-i", "sine=frequency=400:duration=36", "-b:a", "128k", path).Run(); e != nil {
		t.Fatal(e)
	}
	if !completeAudio(context.Background(), Track{Platform: "tx", Duration: 36}, path) {
		t.Fatal("rejected complete audio")
	}
	if completeAudio(context.Background(), Track{Platform: "tx", Duration: 80}, path) {
		t.Fatal("accepted short audio despite plausible byte count")
	}
}
