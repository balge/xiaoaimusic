package main

import (
	"context"
	"encoding/json"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

func TestOH2FirstMethod(t *testing.T) {
	if playbackMethod("OH2", false) != "player_play_music" || playbackMethod("OH2", true) != "player_play_url" {
		t.Fatal("wrong OH2 command order")
	}
}
func TestReportMetadata(t *testing.T) {
	if os.Getenv("CHECK_METADATA") == "" {
		t.Skip("manual metadata check")
	}
	a := testPlayer(t).a
	for _, q := range []string{"天使的翅膀", "安琥的天使的翅膀"} {
		start := time.Now()
		rows := a.search(context.Background(), q)
		for i, r := range rows[:min(9, len(rows))] {
			t.Log(q, i, r.Platform, r.ID, r.Artist, r.Title, r.Album, r.Duration, score(r, q))
		}
		t.Log("metadata elapsed", time.Since(start))
		if len(rows) == 0 || rows[0].Artist != "安琥" {
			t.Error("incorrect top artist")
		}
	}
}

func TestStableOrderAndExplicitArtist(t *testing.T) {
	a := testPlayer(t, "徐霞 - 天使的翅膀", "另一位 - 另一首").a
	rows := []Track{{Title: "天使的翅膀", Artist: "徐霞", Platform: "kw", ID: "72011620", Duration: 250, Album: "天使的翅膀", SearchRank: 1},
		{Title: "天使的翅膀", Artist: "安琥", Platform: "wy", ID: "60102", Duration: 220, Album: "天使的翅膀", SearchRank: 1},
		{Title: "天使的翅膀 (Cover 安琥)", Artist: "徐霞", Platform: "kg", ID: "3", Duration: 250, SearchRank: 1},
		{Title: "天使的翅膀", Artist: "安琥", Platform: "tx", ID: "4", SearchRank: 1}}
	for range 100 {
		rand.Shuffle(len(rows), func(i, j int) { rows[i], rows[j] = rows[j], rows[i] })
		for _, q := range []string{"天使的翅膀", "安琥的天使的翅膀"} {
			r := ranked(q, rows)
			if r[0].track.ID != "60102" {
				t.Fatal(q, r)
			}
		}
		if ranked("徐霞的天使的翅膀", rows)[0].track.Artist != "徐霞" {
			t.Fatal("explicit version ignored")
		}
	}
	for c := range a.choices(context.Background(), "安琥的天使的翅膀", rows, nil, Track{}) {
		t.Fatal("requested singer unavailable, wrong artist offered", c)
	}
}
func TestWYRepair(t *testing.T) {
	old := http.DefaultTransport
	defer func() { http.DefaultTransport = old }()
	http.DefaultTransport = fakeTransport(func(*http.Request) (*http.Response, error) {
		return response("application/json", `{"result":{"songs":[{"id":60106,"copyrightId":7002,"name":"另一首歌","artists":[{"name":"安琥"}]},{"id":60102,"copyrightId":7002,"name":"天使的翅膀","duration":220080,"artists":[{"name":"安琥"}]}]}}`), nil
	})
	p := testPlayer(t)
	legacy := Track{Title: "天使的翅膀", Artist: "安琥", Platform: "wy", ID: "7002", Duration: 220}
	p.a.set("queue:old", enc(M{"Tracks": []Track{legacy}, "Pos": 0}))
	p.a.add(Device{ID: "old"})
	oldP := p.a.players["old"]
	defer oldP.close()
	if !oldP.queue[0].LegacyWY {
		t.Fatal("unmarked old queue")
	}
	fixed, e := repairWY(context.Background(), oldP.queue[0])
	if e != nil || fixed.ID != "60102" || fixed.LegacyWY {
		t.Fatal(fixed, e)
	}
	legacy.Duration = 150
	legacy.LegacyWY = true
	if _, e = repairWY(context.Background(), legacy); e == nil {
		t.Fatal("duration mismatch accepted")
	}
}
func TestOH2SingleProbeAndLateRequests(t *testing.T) {
	p, sent := simulatedOH2(t)
	transport := http.DefaultTransport
	stops := make(chan bool, 5)
	http.DefaultTransport = fakeTransport(func(r *http.Request) (*http.Response, error) {
		res, e := transport.RoundTrip(r)
		if strings.Contains(r.Form.Get("message"), "stop") {
			stops <- true
		}
		return res, e
	})
	if e := p.command(Request{Action: "probe"}); e != nil {
		t.Fatal(e)
	}
	addr := (<-sent).addr
	get := func() int {
		req := httptest.NewRequest("GET", addr, nil)
		req.RemoteAddr = "192.168.1.33:1234"
		req.Header.Set("Range", "bytes=0-")
		rec := httptest.NewRecorder()
		p.a.handler().ServeHTTP(rec, req)
		return rec.Code
	}
	if get() != 206 || get() != 204 {
		t.Fatal("test sound served more than once")
	}
	select {
	case <-stops:
	case <-time.After(3 * time.Second):
		t.Fatal("probe didn't stop")
	}
	waitFor(t, func() bool { return p.view()["path"] == "" })
	for range 13 {
		if get() != 204 {
			t.Fatal("late audio request was not retired")
		}
	}
	p.a.streamMu.RLock()
	defer p.a.streamMu.RUnlock()
	for _, s := range p.a.streams {
		s.accessMu.Lock()
		n := s.suppressed
		s.accessMu.Unlock()
		if n < 12 {
			t.Fatal("duplicate requests not suppressed", n)
		}
	}
	if len(stops) > 0 {
		t.Fatal("duplicate stops")
	}
}
func TestOH2FirstPullAndInterrupt(t *testing.T) {
	p, sent := simulatedOH2(t)
	p.a.set("wide", "1")
	cloud := http.DefaultTransport
	events := make(chan string, 20)
	http.DefaultTransport = fakeTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host == "api2.mina.mi.com" {
			res, e := cloud.RoundTrip(r)
			var m M
			json.Unmarshal([]byte(r.Form.Get("message")), &m)
			if m["action"] != nil {
				events <- str(m["action"])
			}
			return res, e
		}
		events <- "search"
		if r.URL.Host == "music.163.com" {
			return response("application/json", `{"result":{"songs":[{"id":60102,"copyrightId":7002,"name":"天使的翅膀","artists":[{"name":"安琥"}]}]}}`), nil
		}
		return response("application/json", "{}"), nil
	})
	orig := client
	t.Cleanup(func() { client = orig })
	tone, _ := embedded.ReadFile("assets/test.mp3")
	client = &http.Client{Transport: fakeTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == "/fixture" {
			return response("audio/mpeg", string(tone)), nil
		}
		if r.URL.Path != "/url/wy/60102/320k" {
			t.Error("unexpected metadata", r.URL.Path)
		}
		return response("application/json", `{"url":"https://example.com/fixture"}`), nil
	})}
	if e := p.a.changeSource(Request{Name: "synthetic", Value: "https://example.com"}); e != nil {
		t.Fatal(e)
	}
	start := time.Now()
	p.voice("播放天使的翅膀")
	select {
	case first := <-sent:
		if first.method != "player_play_music" || <-events != "pause" {
			t.Fatal("wrong initial command")
		}
		req := httptest.NewRequest("GET", first.addr, nil)
		req.RemoteAddr = "192.168.1.33:1234"
		req.Header.Set("Range", "bytes=0-")
		rec := httptest.NewRecorder()
		p.a.handler().ServeHTTP(rec, req)
		if rec.Code != 206 || rec.Body.Len() != len(tone) || time.Since(start) >= 3*time.Second {
			t.Fatal("first request failed", rec.Code)
		}
		t.Log("synthetic first pull", time.Since(start))
	case <-time.After(3 * time.Second):
		t.Fatal("dispatch delayed")
	}
}
