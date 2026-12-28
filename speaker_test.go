package main

import (
	"bytes"
	"context"
	"encoding/json"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

type speakerRequest struct{ method, addr string }

func simulatedOH2(t *testing.T) (*Player, chan speakerRequest) {
	p := testPlayer(t)
	p.dev = Device{ID: "fake", Name: "测试设备", Model: "OH2"}
	p.mi = &Mi{}
	p.mode = "take"
	p.a.set("base", "http://192.168.1.10:18765")
	old := http.DefaultTransport
	t.Cleanup(func() { p.close(); http.DefaultTransport = old })
	sent := make(chan speakerRequest, 10)
	http.DefaultTransport = fakeTransport(func(r *http.Request) (*http.Response, error) {
		r.ParseForm()
		var m M
		json.Unmarshal([]byte(r.Form.Get("message")), &m)
		method := r.Form.Get("method")
		addr := str(m["url"])
		if method == "player_play_music" {
			var music M
			json.Unmarshal([]byte(str(m["music"])), &music)
			addr = str(field(music, "payload", "audio_items", "0", "stream", "url"))
		}
		if method == "player_play_music" || method == "player_play_url" {
			sent <- speakerRequest{method, addr}
		}
		return response("application/json", `{"code":0,"data":{"code":0,"info":"{}"}}`), nil
	})
	return p, sent
}
func TestOH2NoPull(t *testing.T) {
	p, sent := simulatedOH2(t)
	p.command(Request{Action: "start", Track: p.a.local()[0]})
	var first speakerRequest
	select {
	case first = <-sent:
	case <-time.After(time.Second):
		t.Fatal("not dispatched")
	}
	select {
	case second := <-sent:
		if second.method == first.method || !strings.HasSuffix(second.addr, ".mp3") {
			t.Fatal("retry method or URL", second)
		}
		r := httptest.NewRequest("GET", second.addr, nil)
		r.RemoteAddr = "192.168.1.88:4321"
		r.Header.Set("Range", "bytes=0-127")
		rec := httptest.NewRecorder()
		p.a.handler().ServeHTTP(rec, r)
		if rec.Code != 206 || rec.Body.Len() != 128 || rec.Header().Get("Content-Type") != "audio/mpeg" {
			t.Fatal(rec.Code, rec.Body.Len(), rec.Header())
		}
		waitFor(t, func() bool { return p.view()["status"] == "已拉流" })
	case <-time.After(6 * time.Second):
		t.Fatal("小米接口确认成功后，音箱没有发起 GET，未切换备用播放接口")
	}
}
func TestOH2Prefetch(t *testing.T) {
	p, sent := simulatedOH2(t)
	p.a.set("quality", "flac")
	old := client
	t.Cleanup(func() { client = old })
	tone, _ := embedded.ReadFile("assets/test.mp3")
	calls := make(chan string, 15)
	client = &http.Client{Transport: fakeTransport(func(r *http.Request) (*http.Response, error) {
		calls <- r.URL.Path
		if r.URL.Path == "/audio" {
			return response("audio/mpeg", string(tone)), nil
		}
		return response("application/json", `{"url":"https://example.com/audio"}`), nil
	})}
	if err := p.a.changeSource(Request{Name: "合成源", Value: "https://example.com"}); err != nil {
		t.Fatal(err)
	}
	p.command(Request{Action: "start", Track: Track{Platform: "wy", ID: "sample", Title: "音频"}})
	select {
	case <-sent:
	case <-time.After(2 * time.Second):
		t.Fatal("not dispatched")
	}
	if first := <-calls; !strings.HasSuffix(first, "/320k") {
		t.Fatal(first)
	}
	path := p.view()["path"].(string)
	files, _ := os.ReadDir(p.a.dir + "/cache")
	if len(files) != 1 || !strings.HasSuffix(path, ".mp3") {
		t.Fatal(path, files)
	}
	if stats := p.a.sources(false)[0]; stats.Pulled != 0 || stats.OK != 1 {
		t.Fatal(stats)
	}
	var logs bytes.Buffer
	out := log.Writer()
	log.SetOutput(&logs)
	defer log.SetOutput(out)
	get := func(method, byteRange string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, nil)
		r.RemoteAddr = "192.168.9.40:1031"
		r.Header.Set("User-Agent", "Speaker/OH2")
		if byteRange != "" {
			r.Header.Set("Range", byteRange)
		}
		w := httptest.NewRecorder()
		p.a.handler().ServeHTTP(w, r)
		return w
	}
	h := get("HEAD", "")
	if h.Code != 200 || h.Body.Len() != 0 || h.Header().Get("Content-Length") != strconv.Itoa(len(tone)) || h.Header().Get("Accept-Ranges") != "bytes" {
		t.Fatal(h.Result())
	}
	if p.a.sources(false)[0].Pulled != 0 || p.view()["status"] != "等待拉流" {
		t.Fatal("HEAD counted as audio")
	}
	invalid := get("GET", "bytes=90000-")
	if invalid.Code != 416 || p.a.sources(false)[0].Pulled != 0 {
		t.Fatal("error counted as audio")
	}
	r := get("GET", "bytes=3-60")
	if r.Code != 206 || !bytes.Equal(r.Body.Bytes(), tone[3:61]) || r.Header().Get("Content-Type") != "audio/mpeg" {
		t.Fatal(r.Result())
	}
	get("GET", "bytes=10-27")
	if p.a.sources(false)[0].Pulled != 1 {
		t.Fatal("duplicate first packet")
	}
	if strings.Contains(logs.String(), filepath.Base(path)) || !strings.Contains(logs.String(), "192.168.9.40") || !strings.Contains(logs.String(), "status=206") {
		t.Fatal("logging mismatch")
	}
	if len(calls) != 1 {
		t.Fatal("unnecessary network calls")
	}
	p.command(Request{Action: "stop"})
	if get("GET", "").Code != 404 {
		t.Fatal("stale stream")
	}
}

func TestOH2LocalFlac(t *testing.T) {
	if _, e := exec.LookPath("ffmpeg"); e != nil {
		t.Skip("ffmpeg not installed")
	}
	p, _ := simulatedOH2(t)
	cmd := exec.Command("ffmpeg", "-v", "error", "-i", "assets/test.mp3", p.a.dir+"/music/sample.flac")
	if e := cmd.Run(); e != nil {
		t.Fatal(e)
	}
	s, _, e := p.resolveTrack(context.Background(), p.a.local()[1])
	if e != nil {
		t.Fatal(e)
	}
	b, e := os.ReadFile(s.file)
	if e != nil || len(b) < 1024 || string(b[:3]) != "ID3" || !s.mp3 {
		t.Fatal("conversion failed", e)
	}
}
func TestOH2StopAndMode(t *testing.T) {
	p, sent := simulatedOH2(t)
	if err := p.command(Request{Action: "mode", Value: "observe"}); err != nil || p.a.get("modefake") != "observe" {
		t.Fatal(err)
	}
	if p.command(Request{Action: "probe"}) == nil {
		t.Fatal("observation sent a probe")
	}
	p.command(Request{Action: "mode", Value: "take"})
	if err := p.command(Request{Action: "probe"}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-sent:
	case <-time.After(time.Second):
		t.Fatal("no probe")
	}
	if len(p.view()["queue"].([]Track)) != 0 {
		t.Fatal("probe polluted queue")
	}
	p.command(Request{Action: "stop"})
	select {
	case <-sent:
		t.Fatal("retried cancelled stream")
	case <-time.After(4200 * time.Millisecond):
	}
}
func TestOH2RequestDuringDispatch(t *testing.T) {
	p, _ := simulatedOH2(t)
	http.DefaultTransport = fakeTransport(func(r *http.Request) (*http.Response, error) {
		r.ParseForm()
		if r.Form.Get("method") == "player_play_music" {
			var msg, music M
			json.Unmarshal([]byte(r.Form.Get("message")), &msg)
			json.Unmarshal([]byte(str(msg["music"])), &music)
			req := httptest.NewRequest("GET", str(field(music, "payload", "audio_items", "0", "stream", "url")), nil)
			req.RemoteAddr = "192.168.1.5:9999"
			w := httptest.NewRecorder()
			p.a.handler().ServeHTTP(w, req)
			if w.Code != 200 || w.Body.Len() == 0 {
				t.Error("fetch during dispatch failed")
			}
		}
		return response("application/json", `{"code":0,"data":{"code":0,"info":"{}"}}`), nil
	})
	p.command(Request{Action: "probe"})
	done := make(chan struct{})
	go func() {
		for p.view()["status"] != "已拉流" {
			time.Sleep(10 * time.Millisecond)
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("stream handler waited for command acknowledgement")
	}
}
func TestOH2TimeoutReason(t *testing.T) {
	s := Stream{}
	if !strings.Contains(s.missing(), "未收到音箱请求") {
		t.Fatal(s.missing())
	}
	s.gotRequest.Store(true)
	if !strings.Contains(s.missing(), "仅收到探测") {
		t.Fatal(s.missing())
	}
	s.gotGET.Store(true)
	if !strings.Contains(s.missing(), "已收到 GET") {
		t.Fatal(s.missing())
	}
}
func TestArtistQueue(t *testing.T) {
	p := testPlayer(t, "目标歌手 - 第一首", "目标歌手 - 第二首", "其他人 - 第三首")
	old := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = old })
	http.DefaultTransport = fakeTransport(func(r *http.Request) (*http.Response, error) {
		for _, key := range []string{"keyword", "key", "s", "all"} {
			if q := r.URL.Query().Get(key); q != "" && q != "目标歌手" {
				t.Errorf("bad artist query %q", q)
			}
		}
		return response("application/json", "{}"), nil
	})
	p.command(Request{Action: "mode", Value: "take"})
	p.voice("我想听目标歌手的歌")
	waitFor(t, func() bool { return len(p.view()["queue"].([]Track)) == 2 })
	for _, v := range p.view()["queue"].([]Track) {
		if v.Artist != "目标歌手" {
			t.Fatal(v)
		}
	}
}
