package main

import (
	"context"
	"crypto/sha1"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"github.com/skip2/go-qrcode"
	"log"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strconv"
	"strings"
	"time"
)

type Mi struct{ User, Token string }
type Device struct {
	ID    string `json:"deviceID"`
	Name  string `json:"name"`
	Model string `json:"hardware"`
}
type record struct {
	Time  int64  `json:"time"`
	Query string `json:"query"`
	ID    string `json:"deviceId"`
}

func miURL(s string) bool {
	u, e := url.Parse(s)
	return e == nil && u.Scheme == "https" && (strings.HasSuffix(u.Hostname(), ".xiaomi.com") || strings.HasSuffix(u.Hostname(), ".mi.com"))
}
func qrLogin(ctx context.Context, show func(string)) (*Mi, error) {
	jar, _ := cookiejar.New(nil)
	c := http.Client{Jar: jar, CheckRedirect: func(r *http.Request, via []*http.Request) error {
		if len(via) > 6 || !miURL(r.URL.String()) {
			return http.ErrUseLastResponse
		}
		return nil
	}}
	get := func(s string) (M, error) {
		if !miURL(s) {
			return nil, fail("扫码地址无效")
		}
		req, _ := http.NewRequestWithContext(ctx, "GET", s, nil)
		res, e := c.Do(req)
		if e != nil {
			return nil, e
		}
		defer res.Body.Close()
		raw, e := limited(res.Body, 1<<20)
		if e != nil {
			return nil, e
		}
		var m M
		dec := json.NewDecoder(strings.NewReader(string(raw)))
		dec.UseNumber()
		e = dec.Decode(&m)
		return m, e
	}
	s, e := get("https://account.xiaomi.com/pass/serviceLogin?sid=micoapi&_json=true")
	if e != nil {
		return nil, e
	}
	q := url.Values{"sid": {"micoapi"}, "_json": {"true"}, "_qrsize": {"240"}, "_hasLogo": {"false"}}
	for _, k := range []string{"_sign", "qs", "callback"} {
		q.Set(k, fmt.Sprint(s[k]))
	}
	x, e := get("https://account.xiaomi.com/longPolling/loginUrl?" + q.Encode())
	if e != nil {
		return nil, e
	}
	if !miURL(str(x["loginUrl"])) || !miURL(str(x["lp"])) {
		return nil, fail("扫码暂不可用")
	}
	img, e := qrcode.Encode(str(x["loginUrl"]), qrcode.Medium, 260)
	if e != nil {
		return nil, e
	}
	show("data:image/png;base64," + base64.StdEncoding.EncodeToString(img))
	m, e := get(str(x["lp"]))
	if e != nil {
		return nil, e
	}
	loc := str(m["location"])
	if !miURL(loc) || str(m["userId"]) == "" {
		return nil, fail("授权未完成")
	}
	if m["nonce"] != nil && m["ssecurity"] != nil {
		sign := sha1.Sum([]byte("nonce=" + str(m["nonce"]) + "&" + str(m["ssecurity"])))
		loc += "&clientSign=" + url.QueryEscape(base64.StdEncoding.EncodeToString(sign[:]))
	}
	req, _ := http.NewRequestWithContext(ctx, "GET", loc, nil)
	res, e := c.Do(req)
	if e != nil {
		return nil, e
	}
	res.Body.Close()
	for _, ck := range append(jar.Cookies(req.URL), res.Cookies()...) {
		if ck.Name == "serviceToken" && ck.Value != "" {
			return &Mi{str(m["userId"]), ck.Value}, nil
		}
	}
	return nil, fail("需要重新扫码")
}
func (m *Mi) call(ctx context.Context, path string, q url.Values, d Device, out any) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	q.Set("requestId", "app_ios_"+id())
	uri := "https://api2.mina.mi.com" + path
	var r *http.Request
	if path == "/remote/ubus" {
		r, _ = http.NewRequestWithContext(ctx, "POST", uri, strings.NewReader(q.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	} else {
		if path == "dialogue" {
			uri = "https://userprofile.mina.mi.com/device_profile/v2/conversation"
		}
		r, _ = http.NewRequestWithContext(ctx, "GET", uri+"?"+q.Encode(), nil)
	}
	r.Header.Set("User-Agent", "MICO/AndroidApp/2.4.40")
	if path == "dialogue" {
		r.Header.Set("Referer", "https://userprofile.mina.mi.com/dialogue-note/index.html")
		r.Header.Set("User-Agent", "Mozilla/5.0 XiaoMi/HybridView micoSoundboxApp/i appVersion/A_2.4.40")
	}
	for k, v := range map[string]string{"userId": m.User, "serviceToken": m.Token, "deviceId": d.ID, "hardware": d.Model} {
		if v != "" {
			r.AddCookie(&http.Cookie{Name: k, Value: v})
		}
	}
	res, e := (&http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}).Do(r)
	if e != nil {
		return fail("小米云连接失败")
	}
	defer res.Body.Close()
	var reply struct {
		Code int
		Data json.RawMessage
	}
	decodeErr := json.NewDecoder(res.Body).Decode(&reply)
	if path == "/remote/ubus" && q.Get("method") != "player_get_play_status" {
		log.Printf("miot device=%q method=%s http=%d code=%d decoded=%t", d.Name, q.Get("method"), res.StatusCode, reply.Code, decodeErr == nil)
	}
	if res.StatusCode != 200 || decodeErr != nil || reply.Code != 0 {
		return fail("小米云请求失败，请检查授权")
	}
	data := reply.Data
	if len(data) > 0 && data[0] == '"' {
		var s string
		json.Unmarshal(data, &s)
		data = []byte(s)
	}
	if json.Unmarshal(data, out) != nil {
		return fail("设备响应异常")
	}
	return nil
}
func (a *App) account(action string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.qrCancel != nil {
		a.qrCancel()
	}
	a.qr = ""
	if action == "disconnect" {
		for k, p := range a.players {
			if k != "local" {
				p.close()
				delete(a.players, k)
				a.set("mode"+k, "")
			}
		}
		a.mi = nil
		a.set("mi", "")
		a.set("devices", "")
		a.loginState = ""
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	a.qrCancel = cancel
	a.loginState = "正在连接"
	current := a.mi
	go func() {
		defer cancel()
		var err error
		m := current
		if action == "qr" {
			m, err = qrLogin(ctx, func(code string) {
				a.mu.Lock()
				defer a.mu.Unlock()
				if ctx.Err() == nil {
					a.qr = code
					a.loginState = "用小米账号扫码确认"
				}
			})
		}
		var devices []Device
		if err == nil && m != nil {
			err = m.call(ctx, "/admin/v2/device_list", url.Values{"master": {"0"}}, Device{}, &devices)
		}
		a.mu.Lock()
		defer a.mu.Unlock()
		if ctx.Err() == context.Canceled {
			return
		}
		a.qr = ""
		if err != nil || m == nil || ctx.Err() != nil {
			a.loginState = "连接失败或授权过期，请重新扫码"
			return
		}
		for k, p := range a.players {
			if k != "local" {
				p.close()
				delete(a.players, k)
			}
		}
		a.mi = m
		a.set("mi", a.seal(enc(m)))
		a.set("devices", enc(devices))
		a.loginState = "已连接"
		for _, d := range devices {
			a.add(d)
		}
	}()
	return nil
}
func (p *Player) send(cmd, arg string) (M, error) {
	return p.sendContext(p.ctx, cmd, arg)
}
func (p *Player) sendContext(ctx context.Context, cmd, arg string) (M, error) {
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if p.mi == nil {
		return nil, nil
	}
	method, path := "player_play_operation", "mediaplayer"
	if cmd == "pause" || cmd == "stop" || cmd == "play" {
		log.Printf("control device=%q action=%s reason=%s", p.dev.Name, cmd, envDefault(arg, "playback_control"))
	}
	msg := M{"action": cmd, "media": "app_ios"}
	switch cmd {
	case "tts":
		method, path = "text_to_speech", "mibrain"
		msg = M{"text": arg}
	case "status":
		method = "player_get_play_status"
		msg = M{"media": "app_ios"}
	case "volume":
		n, _ := strconv.Atoi(arg)
		method = "player_set_volume"
		msg = M{"volume": n, "media": "app_ios"}
	case "url", "alternate":
		method = playbackMethod(p.dev.Model, cmd == "alternate")
		msg = M{"url": arg, "type": 2, "media": "app_ios"}
		if method == "player_play_music" {
			aid := fmt.Sprint(time.Now().UnixMilli())
			item := M{"item_id": M{"audio_id": aid, "cp": M{"album_id": "-1", "episode_index": 0, "id": aid, "name": "xiaowei"}}, "stream": M{"url": arg}}
			msg = M{"startaudioid": aid, "music": enc(M{"payload": M{"audio_type": "", "audio_items": []M{item}, "list_params": M{"listId": "-1", "loadmore_offset": 0, "origin": "xiaowei", "type": "MUSIC"}}, "play_behavior": "REPLACE_ALL"})}
		}
	}
	var data struct {
		Code int
		Info string
	}
	e := p.mi.call(ctx, "/remote/ubus", url.Values{"method": {method}, "deviceId": {p.dev.ID}, "path": {path}, "message": {enc(msg)}}, p.dev, &data)
	if e != nil {
		return nil, e
	}
	if method != "player_get_play_status" {
		log.Printf("miot device=%q method=%s device_code=%d", p.dev.Name, method, data.Code)
	}
	if data.Code != 0 {
		return nil, fail("音箱拒绝操作")
	}
	var info M
	json.Unmarshal([]byte(data.Info), &info)
	if method != "player_get_play_status" {
		if code, ok := info["code"].(float64); ok && code != 0 {
			log.Printf("miot method=%s info_code=%g", method, code)
			return nil, fail("音箱未接受播放请求")
		}
	}
	return info, nil
}
func (p *Player) poll() {
	var last int64
	var active time.Time
	delay := time.Second
	for {
		select {
		case <-p.ctx.Done():
			return
		case <-time.After(delay):
		}
		p.mu.Lock()
		mode := p.mode
		p.mu.Unlock()
		if mode == "off" {
			last = 0
			delay = time.Second
			continue
		}
		var data struct{ Records []record }
		e := p.mi.call(p.ctx, "dialogue", url.Values{"limit": {"6"}, "timestamp": {fmt.Sprint(time.Now().UnixMilli())}, "hardware": {p.dev.Model}, "source": {"dialogu"}}, p.dev, &data)
		p.mu.Lock()
		if e != nil {
			p.warning = e.Error()
			delay = min(60*time.Second, delay*2)
			p.mu.Unlock()
			continue
		}
		p.warning = ""
		p.mu.Unlock()
		now := time.Now().UnixMilli()
		if last == 0 {
			last = now
		}
		for i := len(data.Records) - 1; i >= 0; i-- {
			r := data.Records[i]
			if r.Time < 1e12 {
				r.Time *= 1000
			}
			if r.Time <= last || now-r.Time > 15000 || r.Time > now+5000 || r.ID != "" && r.ID != p.dev.ID {
				continue
			}
			last = r.Time
			active = time.Now()
			log.Printf("dialogue device=%q utterance_at=%d detected_at=%d detection_ms=%d poll_delay_ms=%d", p.dev.Name, r.Time, now, now-r.Time, delay.Milliseconds())
			p.voice(r.Query)
		}
		delay = time.Second
		if time.Since(active) < 12*time.Second {
			delay = 500 * time.Millisecond
		}
	}
}
