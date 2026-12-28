package main

import (
	"context"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"
)

func TestQingTianMetadata(t *testing.T) {
	if os.Getenv("CHECK_METADATA") == "" {
		t.Skip("manual metadata test")
	}
	a := testPlayer(t).a
	for _, q := range []string{"晴天", "周杰伦的晴天", "天使的翅膀"} {
		start := time.Now()
		tracks := a.voiceSearch(context.Background(), q)
		want := "周杰伦"
		if q == "天使的翅膀" {
			want = "安琥"
		}
		for i, v := range tracks {
			if i < 3 || v.Artist == want && v.Title == "晴天" {
				t.Log(q, i+1, v.Platform, v.SearchRank, v.Title, v.Artist, v.ID, time.Since(start))
			}
		}
		if len(tracks) == 0 || tracks[0].Artist != want || want == "周杰伦" && tracks[0].Title != "晴天" {
			t.Error(q, "wrong first result")
		}
	}
}
func TestRecallStudio(t *testing.T) {
	a := testPlayer(t).a
	old := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = old })
	http.DefaultTransport = fakeTransport(func(r *http.Request) (*http.Response, error) {
		var body string
		switch r.URL.Host {
		case "music.163.com":
			body = `{"result":{"songs":[{"id":1,"name":"晴天 (原唱 周杰伦)","artists":[{"name":"示例"}]},{"id":2,"name":"晴天","artists":[{"name":"Lucky小爱"}],"album":{"name":"晴天"}}]}}`
		case "songsearch.kugou.com":
			body = `{"data":{"lists":[{"FileHash":"1","SongName":"晴天 (Live)","SingerName":"周杰伦"}]}}`
		case "c.y.qq.com":
			if r.URL.Query().Get("key") == "周杰伦 晴天" {
				body = `{"data":{"song":{"itemlist":[{"mid":"txid","name":"晴天","singer":"周杰伦"},{"mid":"txid","name":"晴天","singer":"周杰伦"}]}}}`
			}
		}
		return response("application/json", body), nil
	})
	for _, q := range []string{"晴天", "周杰伦的晴天"} {
		rows := a.voiceSearch(context.Background(), q)
		n := 0
		for _, v := range rows {
			if v.ID == "txid" {
				n++
			}
		}
		if n != 1 || rows[0].ID != "txid" {
			t.Error(q, rows)
		}
	}
}
func TestRecallNoSubstituteVariant(t *testing.T) {
	p := testPlayer(t, "周杰伦 - 晴天 (Live)", "周杰伦 - 晴天 (KTV版伴奏)", "周杰伦 - 晴天 (DJ 阿Bo版)", "另一位 - 晴天")
	q := "周杰伦的晴天"
	if s, _, e := p.selectVoice(p.ctx, q, q, p.a.local()[1:], time.Now()); e == nil || !strings.Contains(e.Error(), "周杰伦") {
		t.Fatal(s, e)
	}
	q = "周杰伦的晴天 (Live)"
	if s, _, e := p.selectVoice(p.ctx, q, q, p.a.search(p.ctx, q), time.Now()); e != nil || s.t.Title != "晴天 (Live)" {
		t.Fatal(s, e)
	}
}
func TestRecallRank(t *testing.T) {
	rows := []Track{{Title: "晴天", Artist: "Lucky小爱", Album: "晴天", Platform: "wy", SearchRank: 2}, {Title: "晴天", Artist: "周杰伦", Platform: "tx", SearchRank: 1}}
	if ranked("晴天", rows)[0].track.Artist != "周杰伦" {
		t.Fatal("album bonus outweighs #1")
	}
	rows = append(rows, Track{Title: "晴天 (原唱 周杰伦)", Artist: "其他", Platform: "wy"})
	rows[1].SearchRank = 18
	if ranked("晴天", rows)[0].track.Artist != "周杰伦" || ranked("Lucky小爱的晴天", rows)[0].track.Artist != "Lucky小爱" {
		t.Fatal("incorrect preferred artist")
	}
}
func TestRecallFastFail(t *testing.T) {
	p := testPlayer(t)
	p.a.set("timeout", "2")
	old := client
	t.Cleanup(func() { client = old })
	client = &http.Client{Transport: fakeTransport(func(r *http.Request) (*http.Response, error) {
		<-r.Context().Done()
		return nil, r.Context().Err()
	})}
	if e := p.a.changeSource(Request{Name: "fixture", Value: "https://example.com"}); e != nil {
		t.Fatal(e)
	}
	rows := []Track{{Title: "晴天", Artist: "周杰伦", Platform: "tx", ID: "a"}, {Title: "晴天", Artist: "周杰伦", Platform: "kw", ID: "b"}}
	ctx, cancel := context.WithTimeout(p.ctx, 6500*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, _, e := p.selectVoice(ctx, "周杰伦的晴天", "test", rows, start)
	t.Log("all sources stalled", time.Since(start))
	if e == nil || !strings.Contains(e.Error(), "周杰伦") || time.Since(start) > 2900*time.Millisecond {
		t.Fatal(e)
	}
}
func TestRecallSameRecordingRace(t *testing.T) {
	p := testPlayer(t)
	old := client
	t.Cleanup(func() { client = old })
	client = &http.Client{Transport: fakeTransport(func(r *http.Request) (*http.Response, error) {
		if strings.Contains(r.URL.Path, "/slow/") {
			<-r.Context().Done()
			return nil, r.Context().Err()
		}
		if r.URL.Path == "/audio" {
			return response("audio/mpeg", "test"), nil
		}
		return response("application/json", `{"url":"https://example.com/audio"}`), nil
	})}
	if e := p.a.changeSource(Request{Name: "fixture", Value: "https://example.com"}); e != nil {
		t.Fatal(e)
	}
	rows := []Track{{Title: "晴天", Artist: "周杰伦", Platform: "tx", ID: "slow"}, {Title: "晴天", Artist: "周杰伦", Platform: "kw", ID: "fast"}}
	ctx, cancel := context.WithTimeout(p.ctx, 1400*time.Millisecond)
	defer cancel()
	s, _, e := p.selectVoice(ctx, "周杰伦的晴天", "test", rows, time.Now())
	if e != nil || s.t.ID != "fast" || s.ctx.Err() != nil {
		t.Fatal(e)
	}
}
func TestRecallReplacement(t *testing.T) {
	p := testPlayer(t, "本地 - 测试替代")
	old := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = old })
	wait := make(chan struct{}, 10)
	finished := make(chan struct{}, 10)
	http.DefaultTransport = fakeTransport(func(r *http.Request) (*http.Response, error) {
		wait <- struct{}{}
		<-r.Context().Done()
		finished <- struct{}{}
		return nil, r.Context().Err()
	})
	p.command(Request{Action: "mode", Value: "take"})
	p.voice("我想听第一首")
	waitFor(t, func() bool { return len(wait) == len(platforms) })
	p.voice("我想听测试替代")
	for range platforms {
		select {
		case <-finished:
		case <-time.After(time.Second):
			t.Fatal("pending old query")
		}
	}
	waitFor(t, func() bool { return p.view()["path"] != "" })
	var n int
	p.a.db.QueryRow("select count(*) from events where detail like '%取消%'").Scan(&n)
	if n == 0 || len(p.view()["queue"].([]Track)) != 1 {
		t.Fatal("missing cancellation or stale queue")
	}
}
func TestRecallCoverNotice(t *testing.T) {
	p := testPlayer(t, "张三 - 晴天")
	rows := []Track{p.a.local()[1], {Title: "晴天 (原唱 周杰伦)", Artist: "李四", ID: "demo", Platform: "wy"}}
	s, _, e := p.selectVoice(p.ctx, "晴天", "晴天", rows, time.Now())
	var n int
	p.a.db.QueryRow("select count(*) from events where detail like '%原唱%' and detail like '%张三%'").Scan(&n)
	if e != nil || s.t.Artist != "张三" || n == 0 {
		t.Fatal(e, n)
	}
}

func TestRecallEmptyArtistResults(t *testing.T) {
	p := testPlayer(t, "另一位 - 不相关的曲目")
	q := "周杰伦的晴天"
	if s, _, e := p.selectVoice(p.ctx, q, q, nil, time.Now()); e == nil {
		t.Fatal("empty search escaped explicit singer", s.t)
	}
}

func TestRecallUnmarkedSuffix(t *testing.T) {
	p := testPlayer(t, "周杰伦 - 晴天 (女声版)", "周杰伦 - 晴天 (钢琴曲)")
	q := "周杰伦的晴天"
	if s, _, e := p.selectVoice(p.ctx, q, q, p.a.local()[1:], time.Now()); e == nil {
		t.Fatal("untagged variant offered", s.t)
	}
}
