package main

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"database/sql"
	"embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"golang.org/x/crypto/bcrypt"
	"io"
	"io/fs"
	"log"
	_ "modernc.org/sqlite"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
	_ "time/tzdata"
)

//go:embed web/dist assets/test.mp3
var embedded embed.FS

type M = map[string]any

func enc(x any) string { v, _ := json.Marshal(x); return string(v) }
func id() string       { b := make([]byte, 24); rand.Read(b); return base64.RawURLEncoding.EncodeToString(b) }
func env(k, d string) string {
	if s := os.Getenv(k); s != "" {
		return s
	}
	return d
}
func fail(s string) error { return errors.New(s) }

type App struct {
	db         *sql.DB
	key        cipher.AEAD
	mu         sync.Mutex
	sessions   map[string]time.Time
	setup      string
	attempts   []time.Time
	players    map[string]*Player
	cooldown   sync.Map
	streamMu   sync.RWMutex
	streams    map[string]*Stream
	mi         *Mi
	qr         string
	qrCancel   context.CancelFunc
	loginState string
	dir        string
}

func (a *App) get(k string) string {
	var v string
	a.db.QueryRow("select value from kv where key=?", k).Scan(&v)
	return v
}
func (a *App) set(k, v string) {
	if _, e := a.db.Exec("insert or replace into kv values(?,?)", k, v); e != nil {
		log.Print("无法写入设置 ", k)
	}
}
func (a *App) seal(s string) string {
	nonce := make([]byte, a.key.NonceSize())
	rand.Read(nonce)
	return base64.StdEncoding.EncodeToString(a.key.Seal(nonce, nonce, []byte(s), nil))
}
func (a *App) open(s string) string {
	b, _ := base64.StdEncoding.DecodeString(s)
	n := a.key.NonceSize()
	if len(b) < n {
		return ""
	}
	raw, _ := a.key.Open(nil, b[:n], b[n:], nil)
	return string(raw)
}
func newApp(dir, keys string) *App {
	for _, d := range []string{dir, keys, dir + "/music", dir + "/cache"} {
		if e := os.MkdirAll(d, 0700); e != nil {
			panic(e)
		}
	}
	path := filepath.Join(keys, "device.key")
	b, e := os.ReadFile(path)
	if os.IsNotExist(e) {
		b = make([]byte, 32)
		rand.Read(b)
		e = os.WriteFile(path, b, 0600)
	}
	if e != nil {
		panic(e)
	}
	block, e := aes.NewCipher(b)
	if e != nil {
		panic(e)
	}
	k, _ := cipher.NewGCM(block)
	db, e := sql.Open("sqlite", filepath.Join(dir, "library.db"))
	if e != nil {
		panic(e)
	}
	db.SetMaxOpenConns(1)
	_, e = db.Exec("pragma journal_mode=WAL; create table if not exists kv(key text primary key,value text); create table if not exists events(id integer primary key, at integer, device text, query text, detail text, ms integer); create table if not exists pulls(id text primary key,n integer default 0); create table if not exists sources(id text primary key, name text, body text, enabled integer, ok integer default 0, bad integer default 0, auto integer default 0);")
	if e != nil {
		panic(e)
	}
	db.Exec("alter table sources add column auto integer default 0")
	a := &App{dir: dir, db: db, key: k, sessions: map[string]time.Time{}, players: map[string]*Player{}, streams: map[string]*Stream{}}
	if a.get("password") == "" {
		a.setup = env("SETUP_CODE", id()[:12])
		log.Print("首次设置码 ", a.setup)
	}
	a.add(Device{ID: "local", Name: "本机试听", Model: "Web"})
	mi := Mi{}
	if json.Unmarshal([]byte(a.open(a.get("mi"))), &mi) == nil && mi.Token != "" {
		a.mi = &mi
		a.loginState = "已连接"
		var devs []Device
		json.Unmarshal([]byte(a.get("devices")), &devs)
		for _, d := range devs {
			a.add(d)
		}
	}
	return a
}
func (a *App) trace(d, q, detail string, start time.Time) {
	a.db.Exec("insert into events(at,device,query,detail,ms) values(?,?,?,?,?)", time.Now().UnixMilli(), d, q, detail, time.Since(start).Milliseconds())
	a.db.Exec("delete from events where id <= (select max(id)-500 from events)")
}
func (a *App) platformTimeout() time.Duration {
	n, e := strconv.Atoi(a.get("timeout"))
	if e != nil || n < 1 || n > 120 {
		n = 10
	}
	return time.Duration(n) * time.Second
}
func (a *App) state() M {
	a.mu.Lock()
	defer a.mu.Unlock()
	ds := []any{a.players["local"].view()}
	for k, p := range a.players {
		if k != "local" {
			ds = append(ds, p.view())
		}
	}
	rows, _ := a.db.Query("select at,device,query,detail,ms from events order by id desc limit 60")
	logs := []M{}
	for rows.Next() {
		var t, ms int64
		var d, q, s string
		rows.Scan(&t, &d, &q, &s, &ms)
		logs = append(logs, M{"time": t, "device": d, "query": q, "detail": s, "ms": ms})
	}
	rows.Close()
	return M{"timeout": int(a.platformTimeout() / time.Second), "devices": ds, "logs": logs, "base": a.get("base"), "sources": a.sources(false), "qr": a.qr, "login": a.loginState, "connected": a.mi != nil, "wide": a.get("wide") == "1", "quality": envDefault(a.get("quality"), "320k"), "rotation": a.rotation(), "failAction": a.failAction()}
}
func envDefault(s, d string) string {
	if s != "" {
		return s
	}
	return d
}

type Request struct {
	Timeout, Count, Hours, Health                                               *int
	Action, Code, Password, Device, Value, Name, ID, Query, Quality, FailAction string
	Enabled                                                                     bool
	Track                                                                       Track
}

func (a *App) auth(w http.ResponseWriter, r *http.Request, v Request) (any, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	cookie, _ := r.Cookie("session")
	var sid string
	if cookie != nil {
		sid = cookie.Value
	}
	now := time.Now()
	for k, t := range a.sessions {
		if t.Before(now) {
			delete(a.sessions, k)
		}
	}
	_, valid := a.sessions[sid]
	if v.Action == "logout" {
		delete(a.sessions, sid)
		return M{}, nil
	}
	if v.Action == "login" {
		for len(a.attempts) > 0 && now.Sub(a.attempts[0]) > time.Minute {
			a.attempts = a.attempts[1:]
		}
		if len(a.attempts) >= 8 {
			return nil, fail("请稍后再试")
		}
		a.attempts = append(a.attempts, now)
		if a.setup != "" {
			if v.Code != a.setup || len(v.Password) < 8 || len(v.Password) > 72 {
				return nil, fail("请核对初始化码，密码须为 8 至 72 字节")
			}
			hash, e := bcrypt.GenerateFromPassword([]byte(v.Password), bcrypt.DefaultCost)
			if e != nil {
				return nil, e
			}
			a.set("password", string(hash))
			a.setup = ""
		} else if bcrypt.CompareHashAndPassword([]byte(a.get("password")), []byte(v.Password)) != nil {
			return nil, fail("密码错误")
		}
		a.attempts = nil
		sid = id()
		a.sessions[sid] = now.Add(24 * time.Hour)
		http.SetCookie(w, &http.Cookie{Name: "session", Value: sid, HttpOnly: true, SameSite: http.SameSiteStrictMode, Path: "/", Secure: r.TLS != nil})
		valid = true
	}
	if v.Action == "auth" || v.Action == "login" {
		return M{"setup": a.setup != "", "valid": valid}, nil
	}
	if !valid {
		return nil, fail("请登录")
	}
	return nil, nil
}
func (a *App) api(w http.ResponseWriter, r *http.Request, v Request) (any, error) {
	if x, e := a.auth(w, r, v); x != nil || e != nil {
		return x, e
	}
	switch v.Action {
	case "sinks":
		return audioSinks(r.Context())
	case "state":
		return a.state(), nil
	case "settings":
		u, e := url.Parse(v.Value)
		if v.Value != "" && (e != nil || u.Scheme != "http" || !net.ParseIP(u.Hostname()).IsPrivate() || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "") {
			return nil, fail("请填写 http://局域网IP:端口，不带尾部斜杠")
		}
		if v.Quality != "128k" && v.Quality != "320k" && v.Quality != "flac" {
			return nil, fail("请选择音质")
		}
		if v.Timeout != nil {
			if *v.Timeout < 1 || *v.Timeout > 120 {
				return nil, fail("起播超时须为 1 到 120 秒")
			}
			a.set("timeout", strconv.Itoa(*v.Timeout))
		}
		if v.FailAction != "" {
			if v.FailAction != "prompt" && v.FailAction != "native" {
				return nil, fail("请选择起播失败处理方式")
			}
			a.set("fail_action", v.FailAction)
		}
		a.set("base", v.Value)
		a.set("wide", map[bool]string{true: "1"}[v.Enabled])
		a.set("quality", v.Quality)
	case "source", "delete", "toggle":
		return M{}, a.changeSource(v)
	case "rotation":
		return M{}, a.saveRotation(v)
	case "rotate":
		go a.rotateSources(context.Background())
		return M{}, nil
	case "qr", "refresh", "disconnect":
		return M{}, a.account(v.Action)
	case "search":
		return a.search(r.Context(), v.Query), nil
	default:
		a.mu.Lock()
		p := a.players[v.Device]
		a.mu.Unlock()
		if p == nil {
			return nil, fail("请选择设备")
		}
		return M{}, p.command(v)
	}
	return M{}, nil
}
func (a *App) handler() http.Handler {
	web, _ := fs.Sub(embedded, "web/dist")
	static := http.FileServer(http.FS(web))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host, _, _ := net.SplitHostPort(r.RemoteAddr)
		ip := net.ParseIP(host)
		if !ip.IsPrivate() && !ip.IsLoopback() {
			if strings.HasPrefix(r.URL.Path, "/stream/") {
				logAccess(r, 403, 0, time.Now())
			}
			http.Error(w, "LAN only", 403)
			return
		}
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "no-referrer")
		switch {
		case r.URL.Path == "/health":
			fmt.Fprint(w, "ok")
		case strings.HasPrefix(r.URL.Path, "/stream/"):
			a.stream(w, r)
		case r.URL.Path == "/api":
			w.Header().Set("Cache-Control", "no-store")
			if r.Method != "POST" || r.Header.Get("Content-Type") != "application/json" || (r.Header.Get("Origin") != "" && r.Header.Get("Origin") != "http://"+r.Host && r.Header.Get("Origin") != "https://"+r.Host) {
				http.Error(w, "invalid", 403)
				return
			}
			var v Request
			if json.NewDecoder(http.MaxBytesReader(w, r.Body, 3<<20)).Decode(&v) != nil {
				http.Error(w, "invalid", 400)
				return
			}
			data, e := a.api(w, r, v)
			w.Header().Set("Content-Type", "application/json")
			if e != nil {
				w.WriteHeader(400)
				data = M{"error": e.Error()}
			}
			json.NewEncoder(w).Encode(data)
		default:
			w.Header().Set("Content-Security-Policy", "default-src 'self'; img-src 'self' data:; style-src 'self' 'unsafe-inline'; frame-ancestors 'none'")
			static.ServeHTTP(w, r)
		}
	})
}
func main() {
	if len(os.Args) > 1 && os.Args[1] == "health" {
		res, e := http.Get("http://127.0.0.1:" + env("PORT", "18765") + "/health")
		if e != nil || res.StatusCode != 200 {
			os.Exit(1)
		}
		return
	}
	a := newApp(env("DATA", "data"), env("KEYS", "keys"))
	a.preheat()
	go a.rotationLoop()
	s := http.Server{Addr: ":" + env("PORT", "18765"), Handler: a.handler(), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 20 * time.Second, IdleTimeout: 60 * time.Second}
	log.Print("小爱播放 ", s.Addr)
	log.Fatal(s.ListenAndServe())
}
func limited(r io.Reader, n int64) ([]byte, error) {
	b, e := io.ReadAll(io.LimitReader(r, n+1))
	if int64(len(b)) > n {
		return nil, fail("内容过大")
	}
	return bytes.TrimPrefix(b, []byte("&&&START&&&")), e
}
