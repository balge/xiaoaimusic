package main

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestIntents(t *testing.T) {
	for s, expected := range map[string]string{"播放新闻": "", "请打开客厅灯": "", "继续播放": "play", "播放歌曲陈奕迅的你的背包": "song", "我想听音箱测试音": "song", "暂停": "pause", "播放夜曲": ""} {
		if cmd, _ := intent(s, false); cmd != expected {
			t.Fatal(s, cmd)
		}
	}
	if c, _ := intent("播放夜曲", true); c != "song" {
		t.Fatal(c)
	}
	a := Track{Title: "你的背包", Artist: "陈奕迅"}
	b := a
	b.Title += " Live"
	if score(a, "陈奕迅的你的背包") <= score(b, "陈奕迅的你的背包") || score(b, b.Title) <= score(a, b.Title) {
		t.Fatal("version")
	}
}
func TestOffline(t *testing.T) {
	for _, s := range []string{"192.168.0.4", "10.0.1.2", "127.0.0.1", "169.254.169.254", "::1", "100.115.2.2", "0.0.0.0"} {
		if public(net.ParseIP(s)) {
			t.Fatal(s)
		}
	}
	for p, s := range map[string]string{"mg": `{"musics":[{"songName":"x","copyrightId":"y"}]}`, "kg": `{"data":{"lists":[{"SongName":"x","FileHash":"y"}]}}`, "kw": `{'abslist':[{'NAME':'x','MUSICRID':'MUSIC_y'}]}`, "tx": `{"data":{"song":{"itemlist":[{"mid":"y","name":"x"}]}}}`, "wy": `{"result":{"songs":[{"id":"y","name":"x"}]}}`} {
		r := parseResults(p, s)
		if len(r) != 1 || r[0].ID != "y" || r[0].Title != "x" {
			t.Fatal(p, r)
		}
	}
}
func TestLocal(t *testing.T) {
	t.Setenv("SETUP_CODE", "setup-test")
	dir := t.TempDir()
	a := newApp(dir, dir+"/key")
	defer a.db.Close()
	server := httptest.NewServer(a.handler())
	defer server.Close()
	jar, _ := cookiejar.New(nil)
	c := &http.Client{Jar: jar}
	call := func(v Request, want int) M {
		t.Helper()
		res, e := c.Post(server.URL+"/api", "application/json", strings.NewReader(enc(v)))
		if e != nil {
			t.Fatal(e)
		}
		defer res.Body.Close()
		var m M
		json.NewDecoder(res.Body).Decode(&m)
		if res.StatusCode != want {
			t.Fatal(v.Action, res.StatusCode, m)
		}
		return m
	}
	call(Request{Action: "state"}, 400)
	call(Request{Action: "login", Code: "setup-test", Password: "valid-test-password"}, 200)
	call(Request{Action: "settings", Value: "http://127.0.0.1:3600", Quality: "320k"}, 400)
	call(Request{Action: "settings", Value: "http://192.168.2.4:18765", Quality: "320k"}, 200)
	p := a.players["local"]
	call(Request{Action: "voice", Device: "local", Query: "我想听音箱测试音"}, 200)
	time.Sleep(60 * time.Millisecond)
	if p.view()["path"] != "" {
		t.Fatal("observe must never play")
	}
	call(Request{Action: "mode", Value: "take", Device: "local"}, 200)
	call(Request{Action: "voice", Device: "local", Query: "我想听音箱测试音"}, 200)
	getPath := func() string {
		for i := 0; i < 100; i++ {
			if path := p.view()["path"].(string); path != "" {
				return path
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatal("no stream")
		return ""
	}
	path := getPath()
	req, _ := http.NewRequest("GET", server.URL+path, nil)
	req.Header.Set("Range", "bytes=1-50")
	res, e := c.Do(req)
	if e != nil {
		t.Fatal(e)
	}
	b, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != 206 || len(b) != 50 {
		t.Fatal("range")
	}
	for _, cmd := range []string{"pause", "play", "stop"} {
		call(Request{Action: cmd, Device: "local"}, 200)
	}
	res, e = c.Get(server.URL + path)
	if e != nil || res.StatusCode != 404 {
		t.Fatal("stream leaked")
	}
	res.Body.Close()
	for i := 0; i < 6; i++ {
		p.command(Request{Action: "start", Track: a.local()[0]})
	}
	p.command(Request{Action: "stop"})
	time.Sleep(100 * time.Millisecond)
	if p.view()["path"] != "" || p.view()["status"] != "已停止" {
		t.Fatal("stale playback")
	}
	call(Request{Action: "logout"}, 200)
	call(Request{Action: "state"}, 400)
}
func TestScript(t *testing.T) {
	script := "lx.on('request',async ({info})=>'https://example.com/'+info.type); lx.send('inited',{status:true})"
	s, e := runJS(context.Background(), script, M{"info": M{"type": "320k"}})
	if e != nil || s != "https://example.com/320k" {
		t.Fatal(s, e)
	}
}
func TestSnapshots(t *testing.T) {
	dir := os.Getenv("SNAPSHOTS")
	if dir == "" {
		t.Skip("offline snapshots optional")
	}
	files, _ := filepath.Glob(filepath.Join(dir, "lx-musix-*.js"))
	for _, f := range files {
		b, e := os.ReadFile(f)
		if e != nil {
			t.Fatal(e)
		}
		start := time.Now()
		_, e = runJS(context.Background(), string(b), nil)
		t.Log(filepath.Base(f), time.Since(start), e)
		if e != nil {
			t.Fail()
		}
	}
}
func TestLiveMetadata(t *testing.T) {
	if os.Getenv("ONLINE") == "" {
		t.Skip("manual metadata smoke test")
	}
	for _, p := range platforms {
		t.Run(p, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
			defer cancel()
			tracks := online(ctx, p, "陈奕迅")
			t.Log(p, len(tracks))
			if len(tracks) == 0 {
				t.Error("no metadata")
			}
		})
	}
}
func TestQR(t *testing.T) {
	if os.Getenv("ONLINE") == "" {
		t.Skip("manual login QR check")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	ok := false
	qrLogin(ctx, func(q string) { ok = strings.HasPrefix(q, "data:image/png;base64,"); cancel() })
	if !ok {
		t.Fatal("missing QR")
	}
}

type fakeTransport func(*http.Request) (*http.Response, error)

func (f fakeTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func response(media, body string) *http.Response {
	return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {media}}, Body: io.NopCloser(strings.NewReader(body)), ContentLength: int64(len(body))}
}
func TestWarmSourceCacheAndDowngrade(t *testing.T) {
	dir := t.TempDir()
	a := newApp(dir, dir+"/key")
	defer a.db.Close()
	old := client
	defer func() { client = old }()
	tone, _ := embedded.ReadFile("assets/test.mp3")
	client = &http.Client{Transport: fakeTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path != "/128k" {
			return response("text/html", "bad"), nil
		}
		return response("audio/mpeg", string(tone)), nil
	})}
	e := a.changeSource(Request{Name: "synthetic", Value: "lx.on('request',async ({info})=>'https://example.com/'+info.type);lx.send('inited',{status:true})"})
	if e != nil {
		t.Fatal(e)
	}
	src := a.sources(true)[0]
	defer a.changeSource(Request{Action: "delete", ID: src.ID})
	track := Track{Platform: "kg", Title: "tone", ID: "sample"}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	stream, source, e := a.resolve(ctx, track)
	if e != nil || !strings.Contains(source, "128k") {
		t.Fatal(source, e)
	}
	stream.p = a.players["local"]
	stream.exp = time.Now().Add(time.Minute)
	stream.start = time.Now()
	a.streams["/stream/example"] = stream
	rec := httptest.NewRecorder()
	a.stream(rec, httptest.NewRequest("GET", "/stream/example", nil))
	if rec.Body.String() != string(tone) {
		t.Fatal("proxy")
	}
	_, name, e := a.resolve(ctx, track)
	if e != nil || !strings.Contains(name, "缓存") {
		t.Fatal(name, e)
	}
}
func TestFakeSpeaker(t *testing.T) {
	dir := t.TempDir()
	a := newApp(dir, dir+"/key")
	defer a.db.Close()
	old := http.DefaultTransport
	defer func() { http.DefaultTransport = old }()
	sent := make(chan string, 6)
	http.DefaultTransport = fakeTransport(func(r *http.Request) (*http.Response, error) {
		r.ParseForm()
		var m M
		json.Unmarshal([]byte(r.Form.Get("message")), &m)
		if m["action"] != nil {
			sent <- str(m["action"])
		} else {
			sent <- str(m["url"])
		}
		return response("application/json", `{"code":0,"data":{"code":0,"info":"{}"}}`), nil
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	p := &Player{dev: Device{ID: "fake", Model: "test"}, mi: &Mi{}, a: a, mode: "take", ctx: ctx, pos: -1}
	a.set("base", "http://192.168.1.99:18765")
	p.voice("我想听音箱测试音")
	for _, prefix := range []string{"pause", "stop", "http://192.168.1.99:18765/stream/"} {
		select {
		case x := <-sent:
			if !strings.HasPrefix(x, prefix) {
				t.Fatal(x)
			}
		case <-time.After(time.Second):
			t.Fatal("timeout")
		}
	}
	if p.view()["status"] != "等待拉流" {
		t.Fatal(p.view())
	}
}
