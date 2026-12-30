package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

// All device calls stay inside the fake transport. Only synthetic local audio is served.
func voiceDevice(t *testing.T, status string) (*Player, chan speakerRequest, chan string) {
	t.Helper()
	p, sent := simulatedOH2(t)
	p.a.set("timeout", "1")
	p.a.set("fail_action", "native")
	cloud := http.DefaultTransport
	actions := make(chan string, 20)
	http.DefaultTransport = fakeTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host != "api2.mina.mi.com" {
			return response("application/json", "{}"), nil
		}
		r.ParseForm()
		var m M
		json.Unmarshal([]byte(r.Form.Get("message")), &m)
		if v, ok := m["action"].(string); ok {
			actions <- v
		}
		if r.Form.Get("method") == "text_to_speech" {
			actions <- "tts:" + str(m["text"])
		}
		if r.Form.Get("method") == "player_get_play_status" {
			return response("application/json", enc(M{"code": 0, "data": M{"code": 0, "info": status}})), nil
		}
		return cloud.RoundTrip(r)
	})
	return p, sent, actions
}
func checkAction(t *testing.T, actions chan string, want string) {
	t.Helper()
	select {
	case got := <-actions:
		if got != want {
			t.Fatalf("got %s, want %s", got, want)
		}
	case <-time.After(1600 * time.Millisecond):
		t.Fatalf("missing %s", want)
	}
}
func installTone(t *testing.T, p *Player) {
	t.Helper()
	tone, _ := embedded.ReadFile("assets/test.mp3")
	if err := os.WriteFile(p.a.dir+"/music/合成 - 测试曲.mp3", tone, 0600); err != nil {
		t.Fatal(err)
	}
}
func TestVoiceTimeoutEmptyPool(t *testing.T) {
	p, _, actions := voiceDevice(t, `{"status":2}`)
	start := time.Now()
	p.voice("我要听歌")
	checkAction(t, actions, "pause")
	checkAction(t, actions, "play")
	if elapsed := time.Since(start); elapsed < time.Second || elapsed > 1400*time.Millisecond {
		t.Fatal(elapsed)
	}
	waitFor(t, func() bool { return strings.Contains(p.view()["status"].(string), "已请求音箱恢复") })
	if len(actions) > 0 || p.view()["path"] != "" {
		t.Fatal(p.view())
	}
}
func TestVoiceTimeoutSharedBudget(t *testing.T) {
	p, sent, actions := voiceDevice(t, `{"status":2}`)
	installTone(t, p)
	if err := p.command(Request{Action: "output", Value: "radio"}); err != nil {
		t.Fatal(err)
	}
	prev := http.DefaultTransport
	http.DefaultTransport = fakeTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host != "api2.mina.mi.com" {
			time.Sleep(410 * time.Millisecond)
		}
		return prev.RoundTrip(r)
	})
	start := time.Now()
	p.voice("我想听未知曲目")
	checkAction(t, actions, "pause")
	var addr string
	select {
	case req := <-sent:
		addr = req.addr
	case <-time.After(time.Second):
		t.Fatal("not dispatched", p.view())
	}
	req := httptest.NewRequest("HEAD", addr, nil)
	req.RemoteAddr = "192.168.1.44:1111"
	p.a.handler().ServeHTTP(httptest.NewRecorder(), req)
	checkAction(t, actions, "play")
	if elapsed := time.Since(start); elapsed < time.Second || elapsed > 1320*time.Millisecond {
		t.Fatal(elapsed)
	}
	v := p.view()
	if v["path"] != "" || len(v["queue"].([]Track)) != 0 {
		t.Fatal(v)
	}
	rec := httptest.NewRecorder()
	req.Method = "GET"
	p.a.handler().ServeHTTP(rec, req)
	if rec.Code < 400 {
		t.Fatal("stale url", rec.Code)
	}
}
func TestVoiceTimeoutCancelledAndSuccess(t *testing.T) {
	p, sent, actions := voiceDevice(t, `{"status":2}`)
	p.voice("我想听歌")
	checkAction(t, actions, "pause")
	p.voice("停止")
	installTone(t, p)
	p.voice("随便听听")
	var addr string
	select {
	case req := <-sent:
		addr = req.addr
	case <-time.After(time.Second):
		t.Fatal("no dispatch", p.view())
	}
	req := httptest.NewRequest("GET", addr, nil)
	req.RemoteAddr = "192.168.1.44:1111"
	p.a.handler().ServeHTTP(httptest.NewRecorder(), req)
	time.Sleep(1100 * time.Millisecond)
	v := p.view()
	if v["path"] == "" || len(v["queue"].([]Track)) != 1 || v["status"] != "已拉流" {
		t.Fatal(v)
	}
	for len(actions) > 0 {
		if <-actions == "play" {
			t.Fatal("stale resume")
		}
	}
}
func TestUntargetedRequests(t *testing.T) {
	for _, q := range []string{"放首好听的", "来一首好听的", "随便来点", "我想听听音乐", "我要听", "随便放点歌听听", "给我推荐一首好听的歌曲", "来几首好听的歌吧", "随机来一首歌"} {
		if c, term := intent(q, false); c != "random" || term != "" {
			t.Error(q, c, term)
		}
	}
}

func TestVoiceNoBlindResume(t *testing.T) {
	for _, tc := range []struct{ info, want string }{
		{`{"status":1}`, "设备报告播放中"},
		{`{"status":2,"url":"http://example.test/stream/own.mp3"}`, "仍指向容器"},
		{`{"status":0}`, "无可恢复"},
		{`{}`, "未确认"},
	} {
		t.Run(tc.want, func(t *testing.T) {
			p, _, actions := voiceDevice(t, tc.info)
			p.voice("我要听歌")
			checkAction(t, actions, "pause")
			waitFor(t, func() bool { return strings.Contains(p.view()["status"].(string), tc.want) })
			if len(actions) > 0 {
				t.Fatal("unexpected resume")
			}
		})
	}
}
func TestVoiceHungDispatchCanStop(t *testing.T) {
	p, _, actions := voiceDevice(t, `{"status":2}`)
	installTone(t, p)
	prev := http.DefaultTransport
	blocked, done := make(chan struct{}), make(chan struct{})
	http.DefaultTransport = fakeTransport(func(r *http.Request) (*http.Response, error) {
		r.ParseForm()
		if r.Form.Get("method") == "player_play_music" {
			close(blocked)
			<-r.Context().Done()
			close(done)
			return nil, r.Context().Err()
		}
		return prev.RoundTrip(r)
	})
	p.voice("来首歌")
	select {
	case <-blocked:
	case <-time.After(time.Second):
		t.Fatal("dispatch did not start")
	}
	p.voice("停止")
	select {
	case <-done:
	case <-time.After(400 * time.Millisecond):
		t.Fatal("dispatch still running")
	}
	checkAction(t, actions, "pause")
	checkAction(t, actions, "stop")
	time.Sleep(time.Second)
	if len(actions) > 0 || p.view()["status"] != "已停止" {
		t.Fatal(p.view())
	}
}

func TestVoiceSlowLookupTimeout(t *testing.T) {
	p, sent, actions := voiceDevice(t, `{"status":2}`)
	prev := http.DefaultTransport
	done := make(chan struct{}, len(platforms))
	http.DefaultTransport = fakeTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host != "api2.mina.mi.com" {
			<-r.Context().Done()
			done <- struct{}{}
			return nil, r.Context().Err()
		}
		return prev.RoundTrip(r)
	})
	p.voice("我想听示例曲目")
	checkAction(t, actions, "pause")
	checkAction(t, actions, "play")
	waitFor(t, func() bool {
		return len(done) == len(platforms) && strings.Contains(p.view()["status"].(string), "已请求音箱恢复")
	})
	if len(sent) > 0 || len(actions) > 0 {
		t.Fatal("late dispatch")
	}
}

func TestVoiceDefaultRadioBeyondDeadline(t *testing.T) {
	p, sent, actions := voiceDevice(t, `{"status":2}`)
	p.a.set("timeout", "")
	installTone(t, p)
	if err := p.command(Request{Action: "output", Value: "radio"}); err != nil {
		t.Fatal(err)
	}
	prev := http.DefaultTransport
	http.DefaultTransport = fakeTransport(func(r *http.Request) (*http.Response, error) {
		res, e := prev.RoundTrip(r)
		if r.Form.Get("method") == "player_play_music" {
			select {
			case <-r.Context().Done():
				return nil, r.Context().Err()
			case <-time.After(3 * time.Second):
			}
		}
		return res, e
	})
	start := time.Now()
	p.voice("放首好听的")
	checkAction(t, actions, "pause")
	var addr string
	select {
	case req := <-sent:
		addr = req.addr
	case <-time.After(2 * time.Second):
		t.Fatal("no dispatch")
	}
	req := httptest.NewRequest("GET", addr, nil)
	req.RemoteAddr = "192.168.1.44:1111"
	done := make(chan struct{})
	go func() { defer close(done); p.a.handler().ServeHTTP(httptest.NewRecorder(), req) }()
	waitFor(t, func() bool { return p.view()["status"] == "播放中" })
	if err := p.command(Request{Action: "pause"}); err != nil {
		t.Fatal(err)
	}
	before := p.view()["elapsedMs"].(int64)
	time.Sleep(time.Until(start.Add(10200 * time.Millisecond)))
	if len(actions) != 0 || p.view()["status"] != "已暂停" || len(p.view()["queue"].([]Track)) != 1 {
		t.Fatal(p.view())
	}
	p.command(Request{Action: "play"})
	waitFor(t, func() bool { return p.view()["elapsedMs"].(int64) > before })
	p.voice("停止")
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("stream still running")
	}
}

func TestVoiceRandomLocalSurvivesSlowSource(t *testing.T) {
	p, sent, actions := voiceDevice(t, `{"status":2}`)
	installTone(t, p)
	if err := p.a.changeSource(Request{Name: "synthetic", Value: "https://example.com"}); err != nil {
		t.Fatal(err)
	}
	prev := http.DefaultTransport
	http.DefaultTransport = fakeTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host != "api2.mina.mi.com" {
			<-r.Context().Done()
			return nil, r.Context().Err()
		}
		return prev.RoundTrip(r)
	})
	p.voice("播放一首好听的")
	select {
	case <-sent:
	case <-time.After(900 * time.Millisecond):
		t.Fatal("local audio blocked by online search")
	}
	checkAction(t, actions, "pause")
	if err := p.command(Request{Action: "mode", Value: "observe"}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(1100 * time.Millisecond)
	if v := p.view(); len(actions) > 0 || v["status"] != "空闲" || v["path"] != "" || len(v["queue"].([]Track)) != 0 {
		t.Fatal(v)
	}
}

func TestVoiceReplacementDuringHandoff(t *testing.T) {
	p, sent, actions := voiceDevice(t, `{"status":2}`)
	prev := http.DefaultTransport
	blocked, done := make(chan struct{}), make(chan struct{})
	http.DefaultTransport = fakeTransport(func(r *http.Request) (*http.Response, error) {
		r.ParseForm()
		if r.Form.Get("method") == "player_get_play_status" {
			close(blocked)
			<-r.Context().Done()
			close(done)
			return response("application/json", enc(M{"code": 0, "data": M{"code": 0, "info": `{"status":2}`}})), nil
		}
		return prev.RoundTrip(r)
	})
	p.voice("我想听歌")
	checkAction(t, actions, "pause")
	select {
	case <-blocked:
	case <-time.After(1600 * time.Millisecond):
		t.Fatal("no handoff")
	}
	installTone(t, p)
	p.voice("我要听歌")
	checkAction(t, actions, "pause")
	select {
	case <-done:
	case <-time.After(300 * time.Millisecond):
		t.Fatal("old handoff still running")
	}
	select {
	case <-sent:
	case <-time.After(time.Second):
		t.Fatal("replacement not dispatched")
	}
	waitFor(t, func() bool { return p.view()["status"] == "等待拉流" })
	if len(actions) > 0 {
		t.Fatal(p.view())
	}
	p.voice("停止")
}

func TestVoiceTimeoutPrompt(t *testing.T) {
	p, _, actions := voiceDevice(t, `{"status":2}`)
	p.a.set("fail_action", "prompt")
	p.voice("我要听歌")
	checkAction(t, actions, "pause")
	checkAction(t, actions, "tts:这首歌播放不了，换一首吧")
	waitFor(t, func() bool { return strings.Contains(p.view()["status"].(string), "已提示换一首") })
	if len(actions) > 0 {
		t.Fatal("unexpected native resume")
	}
}
