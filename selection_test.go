package main

import (
	"context"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"
)

func testPlayer(t *testing.T, files ...string) *Player {
	t.Helper()
	dir := t.TempDir()
	a := newApp(dir, dir+"/keys")
	p := a.players["local"]
	t.Cleanup(func() { p.close(); a.db.Close() })
	tone, _ := embedded.ReadFile("assets/test.mp3")
	for _, file := range files {
		if err := os.WriteFile(dir+"/music/"+file+".mp3", tone, 0600); err != nil {
			t.Fatal(err)
		}
	}
	return p
}
func TestGenericMusic(t *testing.T) {
	for _, s := range []string{"我想听歌", "我想听点音乐", "小爱同学，随机播放音乐！", "来一首歌", "播放歌曲", "放首歌听听", "随便放一首", "听歌", "我想听一首好听的歌", "请给我放点音乐", "随机播放"} {
		if c, q := intent(s, false); c != "random" || q != "" {
			t.Fatal(s, c, q)
		}
	}
	for _, s := range []string{"我想听歌声与微笑", "我想听某歌手的歌", "我想听你的背包"} {
		if c, q := intent(s, false); c != "song" || q == "" {
			t.Fatal(s, c, q)
		}
	}
	for _, s := range []string{"我想听新闻", "播放天气预报", "我想听一个故事", "开灯", "我想听播客"} {
		if c, _ := intent(s, true); c != "" {
			t.Fatal(s, c)
		}
	}
}
func TestRandomAndObservation(t *testing.T) {
	p := testPlayer(t, "甲 - 海浪", "乙 - 山间")
	p.voice("我想听歌")
	waitFor(t, func() bool {
		var s string
		p.a.db.QueryRow("select detail from events order by id desc limit 1").Scan(&s)
		return strings.Contains(s, "观察") && strings.Contains(s, "随机播放")
	})
	if p.view()["path"] != "" || len(p.view()["queue"].([]Track)) > 0 {
		t.Fatal("observation changed playback")
	}
	p.command(Request{Action: "mode", Value: "take"})
	last := ""
	for i := 1; i <= 8; i++ {
		p.voice("我想听歌")
		waitFor(t, func() bool { return p.view()["path"] != "" && len(p.view()["queue"].([]Track)) == 2 })
		q := p.view()["queue"].([]Track)
		pos := p.view()["index"].(int)
		if q[pos].ID == "@test" || q[pos].ID == last {
			t.Fatal(q)
		}
		last = q[pos].ID
	}
}
func waitFor(t *testing.T, ok func() bool) {
	t.Helper()
	for range 300 {
		if ok() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("timeout")
}
func TestFallback(t *testing.T) {
	p := testPlayer(t, "第一位 - 海边", "第二位 - 山间")
	for _, tc := range []struct {
		query string
		found []Track
		why   string
	}{
		{"第一位的未知歌曲", nil, "同歌手"},
		{"海边", nil, "同名歌曲"},
		{"完全不存在", nil, "随机回退"},
		{"失效条目", []Track{{Platform: "local", ID: "deleted.mp3", Artist: "第一位", Title: "失效条目"}}, "同歌手"},
	} {
		s, _, e := p.selectVoice(p.ctx, tc.query, tc.query, tc.found, time.Now())
		if e != nil || s.t.ID == "@test" || tc.why != "随机回退" && s.t.Title != "海边" {
			t.Fatal(tc, e, s)
		}
		var log string
		p.a.db.QueryRow("select detail from events order by id desc limit 1").Scan(&log)
		if !strings.Contains(log, tc.why) {
			t.Fatal(tc, log)
		}
	}
}
func TestNoTestToneFallback(t *testing.T) {
	p := testPlayer(t)
	p.queue = p.a.local()
	if s, _, e := p.selectVoice(p.ctx, "", "随机", nil, time.Now()); e == nil || s != nil {
		t.Fatal("empty library should stay silent")
	}
}
func TestOnlineRandomAndStop(t *testing.T) {
	p := testPlayer(t)
	p.command(Request{Action: "mode", Value: "take"})
	old := http.DefaultTransport
	oldClient := client
	t.Cleanup(func() { http.DefaultTransport = old; client = oldClient })
	http.DefaultTransport = fakeTransport(func(r *http.Request) (*http.Response, error) {
		return response("application/json", `{"result":{"songs":[{"name":"合成例曲","id":1234,"artists":[{"name":"演示"}]}]}}`), nil
	})
	if e := p.a.changeSource(Request{Name: "mock", Value: "https://example.com"}); e != nil {
		t.Fatal(e)
	}
	tone, _ := embedded.ReadFile("assets/test.mp3")
	waiting := make(chan struct{}, 1)
	done := make(chan struct{}, 1)
	client = &http.Client{Transport: fakeTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == "/audio" {
			return response("audio/mpeg", string(tone)), nil
		}
		if strings.Contains(r.URL.Path, "/1234/") {
			return response("application/json", `{"url":"https://example.com/audio"}`), nil
		}
		waiting <- struct{}{}
		<-r.Context().Done()
		done <- struct{}{}
		return nil, r.Context().Err()
	})}
	p.voice("我想听歌")
	waitFor(t, func() bool { return p.view()["path"] != "" })
	if q := p.view()["queue"].([]Track); len(q) != 1 || q[0].ID != "1234" {
		t.Fatal(q)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		p.selectVoice(ctx, "故障曲目", "故障曲目", []Track{{Title: "故障曲目", ID: "1245", Platform: "wy"}}, time.Now())
	}()
	select {
	case <-waiting:
	case <-time.After(2 * time.Second):
		t.Fatal("not resolving")
	}
	cancel()
	<-done
	<-finished
	if len(p.view()["queue"].([]Track)) != 1 {
		t.Fatal("late result")
	}
}

func TestVoiceStopDuringFallback(t *testing.T) {
	p := testPlayer(t, "本地 - 保底音频")
	old := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = old })
	started := make(chan struct{}, 5)
	finished := make(chan struct{}, 5)
	http.DefaultTransport = fakeTransport(func(r *http.Request) (*http.Response, error) {
		started <- struct{}{}
		<-r.Context().Done()
		finished <- struct{}{}
		return nil, r.Context().Err()
	})
	p.command(Request{Action: "mode", Value: "take"})
	p.voice("我想听完全找不到的歌曲")
	for range platforms {
		select {
		case <-started:
		case <-time.After(time.Second):
			t.Fatal("no lookup")
		}
	}
	if err := p.command(Request{Action: "stop"}); err != nil {
		t.Fatal(err)
	}
	for range platforms {
		select {
		case <-finished:
		case <-time.After(time.Second):
			t.Fatal("search not stopped")
		}
	}
	time.Sleep(40 * time.Millisecond)
	view := p.view()
	if view["status"] != "已停止" || view["path"] != "" || len(view["queue"].([]Track)) != 0 {
		t.Fatal(view)
	}
}
