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
	"testing"
	"time"
)

func TestFeedbackArtist(t *testing.T) {
	p := testPlayer(t, "歌手甲 - 正常单曲", "歌手甲 - 曲目(Live)", "歌手甲 - 海风DJ版", "歌手甲 - 歌曲串烧", "歌手甲 - 夏天(演唱会)", "歌手甲 - 夏天(伴奏)", "歌手甲 - 另一首", "歌手甲 - 合集+组合", "歌手甲 - 雨(3D环绕版)")
	old := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = old })
	http.DefaultTransport = fakeTransport(func(r *http.Request) (*http.Response, error) { return response("application/json", "{}"), nil })
	p.command(Request{Action: "mode", Value: "take"})
	p.voice("我想听歌手甲的歌")
	waitFor(t, func() bool { return p.view()["path"] != "" })
	queue := p.view()["queue"].([]Track)
	if len(queue) != 2 {
		t.Fatal(queue)
	}
	for _, v := range queue {
		if v.Title != "正常单曲" && v.Title != "另一首" {
			t.Fatal(queue)
		}
	}
}
func TestFeedbackQueue(t *testing.T) {
	p := testPlayer(t, "甲 - 甲曲", "乙 - 乙曲")
	a, b := p.a.local()[1], p.a.local()[2]
	for _, v := range []Track{a, a, b, a} {
		p.command(Request{Action: "add", Track: v})
	}
	if len(p.view()["queue"].([]Track)) != 2 {
		t.Fatal("duplicate add")
	}
	p.command(Request{Action: "start", Track: a})
	waitFor(t, func() bool { return p.view()["path"] != "" })
	if len(p.view()["queue"].([]Track)) != 2 {
		t.Fatal("duplicate play")
	}
	p.mu.Lock()
	p.queue = []Track{a, a, b}
	p.pos = 0
	path := p.path
	p.mu.Unlock()
	p.command(Request{Action: "ended", Value: path})
	if p.view()["index"] != 2 {
		t.Fatal("replayed the same track")
	}
	var n int
	p.a.db.QueryRow("select count(*) from events where detail like '%自动续播%'").Scan(&n)
	if n == 0 {
		t.Fatal("no advance event")
	}
}
func TestFeedbackSource(t *testing.T) {
	p := testPlayer(t)
	prev := client
	t.Cleanup(func() { client = prev })
	var logs bytes.Buffer
	old := log.Writer()
	log.SetOutput(&logs)
	defer log.SetOutput(old)
	client = &http.Client{Transport: fakeTransport(func(r *http.Request) (*http.Response, error) {
		if r.UserAgent() == "" {
			t.Error("missing UA")
		}
		if strings.Contains(r.URL.Path, "stalled") {
			<-r.Context().Done()
			return nil, r.Context().Err()
		}
		res := response("text/plain", "sensitive-marker")
		res.StatusCode = 403
		return res, nil
	})}
	for _, name := range []string{"stalled", "denied"} {
		if e := p.a.changeSource(Request{Value: "https://example.com/" + name + "/private-key", Name: name}); e != nil {
			t.Fatal(e)
		}
	}
	ctx, cancel := context.WithTimeout(p.ctx, 200*time.Millisecond)
	defer cancel()
	_, _, _ = p.a.resolve(ctx, Track{ID: "example", Platform: "wy"})
	for _, s := range p.a.sources(true) {
		if s.Bad == 0 {
			t.Error("missing failure count", s.Name)
		}
	}
	out := logs.String()
	if strings.Contains(out, "sensitive-marker") || strings.Contains(out, "private-key") || !strings.Contains(out, "403") || !strings.Contains(out, "platform=wy") || !strings.Contains(out, "stalled") || !strings.Contains(out, "ms=") {
		t.Error(out)
	}
}
func TestFeedbackSlowSecondPlatform(t *testing.T) {
	p := testPlayer(t)
	prev := client
	t.Cleanup(func() { client = prev })
	client = &http.Client{Transport: fakeTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == "/fixture" {
			return response("audio/mpeg", "sample"), nil
		}
		if strings.Contains(r.URL.Path, "/wy/") {
			select {
			case <-time.After(3050 * time.Millisecond):
				return response("application/json", `{"url":"https://example.com/fixture"}`), nil
			case <-r.Context().Done():
				return nil, r.Context().Err()
			}
		}
		<-r.Context().Done()
		return nil, r.Context().Err()
	})}
	if e := p.a.changeSource(Request{Value: "https://example.com", Name: "slow"}); e != nil {
		t.Fatal(e)
	}
	rows := []Track{{Title: "告白气球", Artist: "周杰伦", Platform: "tx", ID: "a"}, {Title: "告白气球", Artist: "周杰伦", Platform: "wy", ID: "b"}}
	start := time.Now()
	s, _, e := p.selectVoice(p.ctx, "周杰伦的告白气球", "test", rows, start)
	if e != nil || s.t.Platform != "wy" {
		t.Fatal(e)
	}
	t.Log("secondary won", time.Since(start))
}
func TestFeedbackContinuous(t *testing.T) {
	p, sent := simulatedOH2(t)
	files := []string{"演示 - 第一首.mp3", "演示 - 第二首.mp3"}
	tone, _ := embedded.ReadFile("assets/test.mp3")
	for _, file := range files {
		if err := os.WriteFile(p.a.dir+"/music/"+file, tone, 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := p.command(Request{Action: "output", Value: "radio"}); err != nil {
		t.Fatal(err)
	}
	a, b := p.a.local()[1], p.a.local()[2]
	p.command(Request{Action: "start", Track: a})
	p.command(Request{Action: "add", Track: b})
	var addr string
	select {
	case r := <-sent:
		addr = r.addr
	case <-time.After(2 * time.Second):
		t.Fatal("no continuous URL")
	}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", addr, nil)
	req.RemoteAddr = "192.168.1.11:1280"
	req.Header.Set("Range", "bytes=0-")
	done := make(chan struct{})
	go func() { p.a.handler().ServeHTTP(rec, req); close(done) }()
	waitFor(t, func() bool { return p.view()["status"] == "播放中" })
	p.command(Request{Action: "pause"})
	where := p.view()["elapsedMs"]
	time.Sleep(220 * time.Millisecond)
	if where == nil || where != p.view()["elapsedMs"] {
		t.Fatal("pause advanced")
	}
	p.command(Request{Action: "volume", Value: "63"})
	p.command(Request{Action: "play"})
	select {
	case <-done:
	case <-time.After(8 * time.Second):
		t.Fatal("no EOF", p.view())
	}
	if p.view()["index"] != 1 || p.view()["status"] != "播放结束" || len(sent) != 0 || p.view()["volume"] != 63 {
		t.Fatal(p.view(), len(sent))
	}
	if rec.Code != 200 || rec.Body.Len() < 40000 {
		t.Fatal(rec.Code, rec.Body.Len())
	}
	cmd := exec.Command("ffmpeg", "-v", "error", "-i", "pipe:0", "-f", "s16le", "pipe:1")
	cmd.Stdin = bytes.NewReader(rec.Body.Bytes())
	raw, e := cmd.Output()
	if e != nil || len(raw) < 700000 {
		t.Fatal("MP3 undecodable or short", len(raw), e)
	}
	t.Log("one GET, two songs", rec.Body.Len(), "bytes", len(raw), "PCM bytes")
}
func TestFeedbackPulse(t *testing.T) {
	sink := os.Getenv("TEST_PULSE_SINK")
	if sink == "" {
		t.Skip("requires isolated test sink")
	}
	p, sent := simulatedOH2(t)
	if e := p.command(Request{Action: "output", Value: "pulse", Name: sink}); e != nil {
		t.Fatal(e)
	}
	monitor := exec.Command("parec", "--device="+sink+".monitor", "--raw", "--format=s16le", "--channels=2", "--rate=48000", "--latency-msec=30")
	rd, _ := monitor.StdoutPipe()
	if err := monitor.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { monitor.Process.Kill(); monitor.Wait() }()
	audio := make(chan bool, 1)
	go func() {
		buf := make([]byte, 8192)
		for {
			_, e := io.ReadFull(rd, buf)
			if e != nil {
				return
			}
			if !bytes.Equal(buf, make([]byte, len(buf))) {
				select {
				case audio <- true:
				default:
				}
			}
		}
	}()
	p.a.set("base", "")
	p.voice("我想听音箱测试音")
	select {
	case <-audio:
	case <-time.After(4 * time.Second):
		t.Fatal("no audio at sink", p.view())
	}
	if len(sent) > 0 {
		t.Fatal("used URL playback")
	}
	p.command(Request{Action: "pause"})
	if p.view()["status"] != "已暂停" {
		t.Fatal(p.view())
	}
	p.command(Request{Action: "play"})
	p.command(Request{Action: "stop"})
	if p.view()["status"] != "已停止" {
		t.Fatal(p.view())
	}
}
func TestFeedbackPlaylistRequests(t *testing.T) {
	for _, q := range []string{"我要听歌", "放一首歌", "放一首好听的歌", "我想听歌", "请放一首音乐", "放一首周杰伦的歌", "放一首安琥的歌"} {
		t.Run(q, func(t *testing.T) {
			p := testPlayer(t, "周杰伦 - 甲", "周杰伦 - 乙", "周杰伦 - 丙", "周杰伦 - 丁", "周杰伦 - 戊", "周杰伦 - 己", "周杰伦 - 歌曲串烧", "安琥 - 其一", "安琥 - 其二")
			old := http.DefaultTransport
			t.Cleanup(func() { http.DefaultTransport = old })
			http.DefaultTransport = fakeTransport(func(r *http.Request) (*http.Response, error) { return response("application/json", "{}"), nil })
			p.command(Request{Action: "mode", Value: "take"})
			p.voice(q)
			waitFor(t, func() bool { return p.view()["path"] != "" })
			v := p.view()
			rows := v["queue"].([]Track)
			want := 5
			if strings.Contains(q, "安琥") {
				want = 2
			}
			if len(rows) != want || v["index"] != 0 {
				t.Fatal(v)
			}
			seen := map[string]bool{}
			for _, row := range rows {
				if row.ID == "@test" || seen[row.Title] || strings.Contains(row.Title, "串烧") || (strings.Contains(q, "周杰伦") && row.Artist != "周杰伦") || (strings.Contains(q, "安琥") && row.Artist != "安琥") {
					t.Fatal(row)
				}
				seen[row.Title] = true
			}
		})
	}
}
func TestFeedbackWaitForMetadata(t *testing.T) {
	p := testPlayer(t)
	a := p.a
	if v := a.state()["timeout"]; v != 10 {
		t.Errorf("default timeout %v", v)
	}
	old := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = old })
	http.DefaultTransport = fakeTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host == "c.y.qq.com" {
			select {
			case <-time.After(1700 * time.Millisecond):
				return response("application/json", `{"data":{"song":{"itemlist":[{"name":"慢歌","mid":"m","singer":"示例歌手"}]}}}`), nil
			case <-r.Context().Done():
				return nil, r.Context().Err()
			}
		}
		return response("application/json", "{}"), nil
	})
	if rows := a.search(p.ctx, "慢歌"); len(rows) != 1 {
		t.Error("late metadata discarded")
	}
	a.set("timeout", "1")
	start := time.Now()
	if rows := a.search(p.ctx, "慢歌"); len(rows) != 0 || time.Since(start) > 1400*time.Millisecond {
		t.Error("custom limit ignored", time.Since(start))
	}
}
func TestFeedbackMetadata(t *testing.T) {
	if os.Getenv("CHECK_METADATA") == "" {
		t.Skip("manual metadata test")
	}
	p := testPlayer(t)
	for _, q := range []string{"周杰伦的歌", "周杰伦的告白气球", "天空"} {
		rows := p.voicePool(p.ctx, q)
		seen := map[string]bool{}
		for _, v := range rows {
			if !seen[v.Title] && len(seen) < 6 {
				t.Log(q, v.Platform, v.Artist, v.Title)
			}
			seen[v.Title] = true
			if q == "周杰伦的歌" && (!studioTrack(v) || v.Artist != "周杰伦") {
				t.Error(v)
			}
		}
		if len(rows) == 0 || (q == "周杰伦的歌" && len(seen) < 5) || (q == "周杰伦的告白气球" && (rows[0].Title != "告白气球" || rows[0].Artist != "周杰伦")) {
			t.Error("wrong artist/title or insufficient tracks", q, len(seen))
		}
	}
}
func TestFeedbackRadioDisconnect(t *testing.T) {
	p, sent := simulatedOH2(t)
	if err := p.command(Request{Action: "output", Value: "radio"}); err != nil {
		t.Fatal(err)
	}
	if err := p.command(Request{Action: "probe"}); err != nil {
		t.Fatal(err)
	}
	var addr string
	select {
	case r := <-sent:
		addr = r.addr
	case <-time.After(time.Second):
		t.Fatal("no stream")
	}
	ctx, cancel := context.WithCancel(p.ctx)
	defer cancel()
	req := httptest.NewRequestWithContext(ctx, "GET", addr, nil)
	req.RemoteAddr = "192.168.1.20:8555"
	done := make(chan struct{})
	go func() { defer close(done); p.a.handler().ServeHTTP(httptest.NewRecorder(), req) }()
	waitFor(t, func() bool { return p.view()["status"] == "播放中" })
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("orphan HTTP stream")
	}
	if v := p.view(); !strings.Contains(v["status"].(string), "断开") || v["path"] != "" {
		t.Fatal(v)
	}
}
func TestFeedbackPulsePlaylist(t *testing.T) {
	sink := os.Getenv("TEST_PULSE_SINK")
	if sink == "" {
		t.Skip("requires isolated test sink")
	}
	p, sent := simulatedOH2(t)
	if e := p.command(Request{Action: "output", Value: "pulse", Name: sink}); e != nil {
		t.Fatal(e)
	}
	tone, _ := embedded.ReadFile("assets/test.mp3")
	for _, name := range []string{"甲", "乙", "丙", "丁", "戊", "己"} {
		if e := os.WriteFile(p.a.dir+"/music/合成 - "+name+".mp3", tone, 0600); e != nil {
			t.Fatal(e)
		}
	}
	p.voice("放一首好听的歌")
	waitFor(t, func() bool { return p.view()["status"] == "播放中" })
	v := p.view()
	if len(v["queue"].([]Track)) != 5 || v["index"] != 0 {
		t.Fatal(v)
	}
	path := v["path"]
	p.voice("下一首")
	waitFor(t, func() bool { return p.view()["index"] == 1 && p.view()["status"] == "播放中" })
	p.voice("大声一点")
	if p.view()["volume"] != 45 {
		t.Fatal("volume")
	}
	deadline := time.Now().Add(5 * time.Second)
	for p.view()["index"] == 1 && time.Now().Before(deadline) {
		time.Sleep(25 * time.Millisecond)
	}
	if p.view()["index"] != 2 || len(sent) > 0 || p.view()["path"] != path {
		t.Fatal("no continuous auto advance", p.view())
	}
	p.voice("停止")
	if p.view()["path"] != "" || p.view()["status"] != "已停止" {
		t.Fatal(p.view())
	}
}
func TestFeedbackReadyAudioWins(t *testing.T) {
	p := testPlayer(t)
	p.dev.Model = "OH2"
	p.mi = &Mi{}
	prev := client
	t.Cleanup(func() { client = prev })
	inFlight := make(chan struct{})
	tone, _ := embedded.ReadFile("assets/test.mp3")
	client = &http.Client{Transport: fakeTransport(func(r *http.Request) (*http.Response, error) {
		switch r.URL.Path {
		case "/slowdata":
			close(inFlight)
			<-r.Context().Done()
			return nil, r.Context().Err()
		case "/readydata":
			return response("audio/mpeg", string(tone)), nil
		}
		if strings.HasPrefix(r.URL.Path, "/first/") {
			return response("application/json", `{"url":"https://example.com/slowdata"}`), nil
		}
		select {
		case <-inFlight:
		case <-r.Context().Done():
			return nil, r.Context().Err()
		}
		return response("application/json", `{"url":"https://example.com/readydata"}`), nil
	})}
	for _, name := range []string{"first", "second"} {
		if e := p.a.changeSource(Request{Value: "https://example.com/" + name, Name: name}); e != nil {
			t.Fatal(e)
		}
	}
	ctx, cancel := context.WithTimeout(p.ctx, 1300*time.Millisecond)
	defer cancel()
	s, source, e := p.resolveTrack(ctx, Track{Title: "测试", ID: "fixture", Platform: "tx"})
	if e != nil || s == nil || !strings.Contains(source, "second") {
		t.Fatal("blocked by first link", source, e)
	}
}
func TestFeedbackTestToneStops(t *testing.T) {
	p := testPlayer(t, "演示 - 其他曲目")
	test := p.a.local()[0]
	p.command(Request{Action: "add", Track: test})
	p.command(Request{Action: "add", Track: p.a.local()[1]})
	p.command(Request{Action: "start", Track: test})
	waitFor(t, func() bool { return p.view()["path"] != "" })
	p.command(Request{Action: "ended", Value: p.view()["path"].(string)})
	if p.view()["status"] != "播放结束" || p.view()["path"] != "" {
		t.Fatal("unexpected advance", p.view())
	}
}
