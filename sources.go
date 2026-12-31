package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

type Source struct {
	ID, Name, Kind  string
	Enabled, Auto   bool
	OK, Bad, Pulled int
	body            string
}

func (a *App) hasSource() bool {
	var exists bool
	return a.db.QueryRow("select exists(select 1 from sources where enabled=1)").Scan(&exists) == nil && exists
}
func (a *App) sources(active bool) []Source {
	list := []Source{}
	rows, e := a.db.Query("select id,name,body,enabled,ok,bad,auto,coalesce((select n from pulls where pulls.id=sources.id),0) from sources order by ok-bad desc")
	if e != nil {
		return list
	}
	defer rows.Close()
	for rows.Next() {
		var s Source
		var body string
		rows.Scan(&s.ID, &s.Name, &body, &s.Enabled, &s.OK, &s.Bad, &s.Auto, &s.Pulled)
		s.Kind = "JS"
		s.body = a.open(body)
		if strings.HasPrefix(s.body, "http") {
			s.Kind = "HTTP"
		}
		if !active || s.Enabled {
			list = append(list, s)
		}
	}
	return list
}
func (a *App) changeSource(v Request) error {
	defer a.preheat()
	switch v.Action {
	case "toggle":
		_, e := a.db.Exec("update sources set enabled=? where id=?", v.Enabled, v.ID)
		return e
	case "delete":
		_, e := a.db.Exec("delete from sources where id=?", v.ID)
		return e
	}
	s := strings.TrimSpace(v.Value)
	if len(v.Name) > 100 || v.Name == "" || s == "" || len(s) > 2<<20 || len(a.sources(false)) >= 10 {
		return fail("请填写名称与来源，最多 10 个，单个上限 2 MB")
	}
	if strings.HasPrefix(s, "http") {
		if !validURL(s) {
			return fail("请检查来源地址")
		}
		if v.Enabled {
			res, e := external(context.Background(), s, "GET", nil, nil)
			if e != nil {
				return fail("下载脚本失败")
			}
			defer res.Body.Close()
			b, e := limited(res.Body, 2<<20)
			if e != nil || res.StatusCode != 200 {
				return fail("下载脚本失败")
			}
			s = string(b)
		}
	}
	if !strings.HasPrefix(s, "http") {
		if _, e := runJS(context.Background(), s, nil); e != nil {
			return fail("脚本未完成 LX 初始化，请检查兼容性")
		}
	}
	_, e := a.db.Exec("insert into sources(id,name,body,enabled) values(?,?,?,1)", id(), v.Name, a.seal(s))
	return e
}
func public(ip net.IP) bool {
	if ip.To4() == nil || !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast() {
		return false
	}
	b := ip.To4()
	return b[0] != 0 && b[0] < 224 && !(b[0] == 100 && b[1] >= 64 && b[1] <= 127) && !(b[0] == 198 && (b[1] == 18 || b[1] == 19))
}
func validURL(s string) bool {
	u, e := url.Parse(s)
	return e == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Hostname() != "" && u.User == nil && (u.Port() == "" || u.Port() == "80" || u.Port() == "443")
}

var client = &http.Client{Timeout: 4 * time.Minute, CheckRedirect: func(r *http.Request, via []*http.Request) error {
	if len(via) > 4 || !validURL(r.URL.String()) {
		return fail("重定向被拒绝")
	}
	return nil
}, Transport: &http.Transport{ResponseHeaderTimeout: 120 * time.Second, DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
	host, port, _ := net.SplitHostPort(addr)
	ips, e := net.DefaultResolver.LookupIP(ctx, "ip4", host)
	if e != nil {
		return nil, e
	}
	for _, ip := range ips {
		if !public(ip) {
			return nil, fail("禁止访问保留地址")
		}
	}
	for _, ip := range ips {
		c, e := (&net.Dialer{Timeout: 120 * time.Second}).DialContext(ctx, "tcp4", net.JoinHostPort(ip.String(), port))
		if e == nil {
			return c, nil
		}
	}
	return nil, fail("无法连接")
}}}

func external(ctx context.Context, s, method string, h map[string]string, body io.Reader) (*http.Response, error) {
	if !validURL(s) || method != "GET" && method != "POST" && method != "HEAD" {
		return nil, fail("请求无效")
	}
	req, e := http.NewRequestWithContext(ctx, method, s, body)
	if e != nil {
		return nil, e
	}
	for k, v := range h {
		switch strings.ToLower(k) {
		case "user-agent", "accept", "content-type", "referer", "range", "origin":
			req.Header.Set(k, v)
		}
	}
	if req.Header.Get("User-Agent") == "" {
		req.Header.Set("User-Agent", "XiaoaiMusic/0.1.13 (Linux; audio client)")
	}
	return client.Do(req)
}

// Briefly stagger only this failing platform/source pair. Never blacklist it.
func (a *App) penalize(id, platform string) {
	a.cooldown.Store(failedChannel{platform, id}, time.Now().Add(2*time.Minute))
}
func (a *App) cooling(id, platform string) bool {
	key := failedChannel{platform, id}
	until, ok := a.cooldown.Load(key)
	if !ok {
		return false
	}
	if time.Now().Before(until.(time.Time)) {
		return true
	}
	a.cooldown.CompareAndDelete(key, until)
	return false
}

type sourceLogKey struct{}
type sourceLog struct{ name, platform, quality string }

func (s Source) logName() string {
	if strings.ContainsAny(s.Name, "/?=&") {
		return "来源-" + s.ID[:min(6, len(s.ID))]
	}
	return s.Name
}
func logHTTP(ctx context.Context, status int) {
	info, _ := ctx.Value(sourceLogKey{}).(sourceLog)
	log.Printf("source_http status=%d platform=%s source=%q quality=%s", status, info.platform, info.name, info.quality)
}
func lxRequest(ctx context.Context, args []any) any {
	if len(args) != 3 {
		return nil
	}
	opt, _ := args[2].(M)
	method := strings.ToUpper(envDefault(str(opt["method"]), "GET"))
	headers := map[string]string{}
	hs, _ := opt["headers"].(M)
	for k, v := range hs {
		headers[k] = str(v)
	}
	body := str(opt["body"])
	if _, ok := opt["body"].(M); ok {
		body = enc(opt["body"])
		headers["Content-Type"] = "application/json"
	}
	if f, ok := opt["form"].(M); ok {
		q := url.Values{}
		for k, v := range f {
			q.Set(k, str(v))
		}
		body = q.Encode()
		headers["Content-Type"] = "application/x-www-form-urlencoded"
	}
	res, e := external(ctx, str(args[1]), method, headers, strings.NewReader(body))
	if e != nil {
		return nil
	}
	defer res.Body.Close()
	if res.StatusCode >= 400 {
		logHTTP(ctx, res.StatusCode)
	}
	if res.StatusCode == 403 || res.StatusCode == 404 {
		return M{"statusCode": res.StatusCode, "statusMessage": res.Status, "body": "", "headers": M{}}
	}
	b, e := limited(res.Body, 2<<20)
	if e != nil {
		return nil
	}
	var val any
	if json.Unmarshal(b, &val) != nil {
		val = string(b)
	}

	return M{"body": val, "statusCode": res.StatusCode, "statusMessage": res.Status, "headers": M{"content-type": res.Header.Get("Content-Type")}}
}

// Each preheated VM serves at most one song. This keeps per-request state isolated.
type ticket struct {
	ctx   context.Context
	song  M
	reply chan string
}
type worker struct {
	jobs   chan ticket
	cancel context.CancelFunc
}

var slots = make(chan bool, 4)
var pool = struct {
	sync.Mutex
	list map[string]*worker
}{list: make(map[string]*worker)}

func (a *App) preheat() {
	pool.Lock()
	defer pool.Unlock()
	wanted := map[string]Source{}
	for _, s := range a.sources(true) {
		if s.Kind == "JS" && len(wanted) < 3 {
			wanted[s.ID] = s
		}
	}
	for id, w := range pool.list {
		if _, ok := wanted[id]; !ok {
			w.cancel()
			delete(pool.list, id)
		}
	}
	for k, s := range wanted {
		if pool.list[k] != nil {
			continue
		}
		ctx, cancel := context.WithCancel(context.Background())
		w := &worker{make(chan ticket), cancel}
		pool.list[k] = w
		go func() {
			for ctx.Err() == nil {
				_, e := launchJS(ctx, s.body, nil, w.jobs)
				if ctx.Err() != nil {
					return
				}
				delay := time.Millisecond * 150
				if e != nil {
					delay = 10 * time.Second
				}
				select {
				case <-time.After(delay):
				case <-ctx.Done():
					return
				}
			}
		}()
	}
}
func runJS(ctx context.Context, script string, song M) (string, error) {
	return launchJS(ctx, script, song, nil)
}
func launchJS(parent context.Context, script string, song M, jobs chan ticket) (string, error) {
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	timeout := 30 * time.Second
	if song != nil {
		timeout = 125 * time.Second
	}
	timer := time.AfterFunc(timeout, cancel)
	defer timer.Stop()
	select {
	case slots <- true:
		defer func() { <-slots }()
	case <-ctx.Done():
		return "", ctx.Err()
	}
	dir, _ := filepath.Abs(".")
	cmd := exec.CommandContext(ctx, "node", "--stack-size=4096", "--permission", "--allow-fs-read="+dir+"/runner.js", "--allow-fs-read="+dir+"/node_modules", "--allow-fs-read="+dir+"/package.json", "--max-old-space-size=80", "runner.js")
	cmd.Env = []string{"LANG=C.UTF-8"}
	input, _ := cmd.StdinPipe()
	output, _ := cmd.StdoutPipe()
	if e := cmd.Start(); e != nil {
		return "", e
	}
	defer func() { cancel(); input.Close(); cmd.Wait() }()
	writer := json.NewEncoder(input)
	if writer.Encode(M{"script": script}) != nil {
		return "", fail("脚本加载失败")
	}
	scanner := bufio.NewScanner(output)
	scanner.Buffer(make([]byte, 8192), 2<<20)
	var reply chan string
	var lastHTTP int
	requestCtx := ctx
	var denied *time.Timer
	defer func() {
		if denied != nil {
			denied.Stop()
		}
	}()
	sent := false
	for count := 0; count < 30 && scanner.Scan(); count++ {
		var m struct {
			Ready, Result, Request []any
			Error                  any
		}
		if json.Unmarshal(scanner.Bytes(), &m) != nil || m.Error != nil {
			break
		}
		if len(m.Ready) > 0 && !sent {
			if m.Ready[0] != true {
				break
			}
			if jobs != nil {
				timer.Stop()
				var t ticket
				select {
				case t = <-jobs:
				case <-ctx.Done():
					return "", ctx.Err()
				}
				song = t.song
				requestCtx = context.WithValue(ctx, sourceLogKey{}, t.ctx.Value(sourceLogKey{}))
				timer.Reset(125 * time.Second)
				stop := context.AfterFunc(t.ctx, cancel)
				defer stop()
				defer close(t.reply)
				// The response is delivered only to the job which claimed this process.
				reply = t.reply
			} else if song == nil {
				return "ready", nil
			}
			sent = true
			writer.Encode(M{"song": song})
		} else if len(m.Result) > 0 && sent && validURL(str(m.Result[0])) {
			if reply != nil {
				reply <- str(m.Result[0])
			}
			return str(m.Result[0]), nil
		} else if len(m.Request) > 0 {
			var response any
			if sent && song != nil {
				if denied != nil {
					denied.Stop()
					denied = nil
				}
				response = lxRequest(requestCtx, m.Request)
				if res, ok := response.(M); ok {
					lastHTTP, _ = res["statusCode"].(int)
					if lastHTTP == 403 || lastHTTP == 404 {
						// Let composite sources handle the status and request a backup.
						// A script that never settles must not consume the full budget.
						denied = time.AfterFunc(400*time.Millisecond, cancel)
					}
				}
			}
			writer.Encode(M{"response": []any{m.Request[0], response == nil, response}})
		}
	}
	if lastHTTP >= 400 {
		if reply != nil {
			reply <- fmt.Sprintf("HTTP %d", lastHTTP)
		}
		return "", fmt.Errorf("脚本 HTTP %d", lastHTTP)
	}
	return "", fail("脚本加载或解析失败")
}
func (s Source) parse(ctx context.Context, t Track, quality string) (string, error) {
	ctx = context.WithValue(ctx, sourceLogKey{}, sourceLog{s.logName(), t.Platform, quality})
	if s.Kind == "JS" {
		info := M{"songmid": t.ID, "id": t.ID, "hash": t.Hash, "copyrightId": t.ID, "name": t.Title, "singer": t.Artist, "albumName": t.Album, "interval": fmt.Sprintf("%02d:%02d", t.Duration/60, t.Duration%60), "source": t.Platform, "_types": M{}}
		song := M{"source": t.Platform, "action": "musicUrl", "info": M{"type": quality, "musicInfo": info}}
		pool.Lock()
		w := pool.list[s.ID]
		pool.Unlock()
		if w != nil {
			r := make(chan string, 1)
			select {
			case <-time.After(100 * time.Millisecond):
				return runJS(ctx, s.body, song)
			case w.jobs <- ticket{ctx, song, r}:
				select {
				case v := <-r:
					if strings.HasPrefix(v, "HTTP ") {
						return "", fail("脚本 " + v)
					}
					if v != "" {
						return v, nil
					}
					return "", fail("脚本解析失败")
				case <-ctx.Done():
					return "", ctx.Err()
				}
			case <-ctx.Done():
				return "", ctx.Err()
			}
		}
		return runJS(ctx, s.body, song)
	}
	u := strings.TrimRight(s.body, "/") + "/url/" + url.PathEscape(t.Platform) + "/" + url.PathEscape(t.ID) + "/" + quality
	res, e := external(ctx, u, "GET", nil, nil)
	if e != nil {
		return "", e
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		logHTTP(ctx, res.StatusCode)
		return "", fmt.Errorf("来源 HTTP %d", res.StatusCode)
	}
	b, e := limited(res.Body, 65536)
	if e != nil {
		return "", fail("来源响应读取失败")
	}
	out := string(bytes.TrimSpace(b))
	var obj M
	if json.Unmarshal(b, &obj) == nil {
		out = str(obj["url"])
		if out == "" {
			out = str(field(obj, "data", "url"))
		}
	}
	if !validURL(out) {
		return "", fail("来源无效")
	}
	return out, nil
}
