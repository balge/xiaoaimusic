package main

import (
	"fmt"
	"log"
	"net"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"time"
)

func logAccess(r *http.Request, code int, n int64, start time.Time) {
	ip, _, _ := net.SplitHostPort(r.RemoteAddr)
	// Never log the signed path, upstream URL, cookies or arbitrary query.
	redact := func(x string) string {
		token := strings.TrimSuffix(filepath.Base(r.URL.Path), filepath.Ext(r.URL.Path))
		if token != "" {
			x = strings.ReplaceAll(x, token, "***")
		}
		if len(x) > 140 {
			x = x[:140]
		}
		return x
	}
	if code == 0 {
		log.Printf("stream begin ip=%q method=%q path=/stream/*** ua=%q range=%q", ip, r.Method, redact(r.UserAgent()), redact(r.Header.Get("Range")))
		return
	}
	log.Printf("stream end ip=%q method=%q range=%q status=%d bytes=%d ms=%d", ip, r.Method, redact(r.Header.Get("Range")), code, n, time.Since(start).Milliseconds())
}
func musicAPI(model string) bool {
	switch model {
	case "OH2", "LX04", "LX05", "L05B", "L05C", "L06", "L06A", "X08A", "X10A", "X08C", "X08E", "X8F":
		return true
	}
	return false
}
func playbackMethod(model string, alternate bool) string {
	if musicAPI(model) != alternate {
		return "player_play_music"
	}
	return "player_play_url"
}

// Called with the device lock held. Voice dispatch releases it during
// cloud I/O so a replacement, stop or deadline can cancel a pending call.
func (p *Player) dispatch(s *Stream, alternate bool) error {
	if p.mi == nil {
		return nil
	}
	base := p.a.get("base")
	host, e := url.Parse(base)
	if e != nil || host.Host == "" {
		return fail("请设置 NAS 局域网地址")
	}
	method := playbackMethod(p.dev.Model, alternate)
	log.Printf("dispatch device=%q model=%q method=%s url=%s/stream/***%s", p.dev.Name, p.dev.Model, method, host.Host, s.suffix())
	cmd := "url"
	if alternate {
		cmd = "alternate"
	}
	addr := base + p.path
	if v := p.startup; v != nil {
		gen := p.serial
		p.mu.Unlock()
		_, e = p.sendContext(v.ctx, cmd, addr)
		p.mu.Lock()
		if gen != p.serial {
			return fail("播放任务已取消")
		}
		if s.delivered.Load() {
			return nil
		}
	} else {
		_, e = p.send(cmd, addr)
	}
	if e != nil {
		p.log(envDefault(s.label, s.t.Title), method+" · "+e.Error(), s.start)
	}
	return e
}
func (s *Stream) missing() string {
	if !s.gotRequest.Load() {
		return "未收到音箱请求，请检查音箱与 NAS 网络、端口及隔离设置"
	}
	if !s.gotGET.Load() {
		return "仅收到探测请求，未收到音频 GET"
	}
	return "已收到 GET，未发送音频首包，请查看网关日志"
}
func (p *Player) waitFirst(s *Stream, alternate bool) bool {
	delay := 4 * time.Second
	if p.mi == nil {
		delay = 25 * time.Second
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	for {
		select {
		case <-s.ctx.Done():
			return false
		case <-s.first:
			p.mu.Lock()
			defer p.mu.Unlock()
			if p.serial != s.gen || s.ctx.Err() != nil {
				return false
			}
			p.misses = 0
			if !p.started(s.firstAt) {
				return false
			}
			if alternate {
				p.log(envDefault(s.label, s.t.Title), fmt.Sprintf("切换 %s → %s 后已收到取流请求", playbackMethod(p.dev.Model, false), playbackMethod(p.dev.Model, true)), s.start)
			}
			if p.status == "等待拉流" {
				if p.mi == nil {
					p.status = "播放中"
				} else {
					p.status = "已拉流"
				}
			}
			return true
		case <-timer.C:
			p.mu.Lock()
			if s.gen != p.serial || s.ctx.Err() != nil {
				p.mu.Unlock()
				return false
			}
			if s.delivered.Load() {
				p.mu.Unlock()
				continue
			}
			if p.status == "已暂停" {
				p.mu.Unlock()
				timer.Reset(delay)
				continue
			}
			reason := s.missing()
			if p.mi != nil && !alternate {
				alternate = true
				p.log(envDefault(s.label, s.t.Title), fmt.Sprintf("%s 未发出首包，切换 %s", playbackMethod(p.dev.Model, false), playbackMethod(p.dev.Model, true)), s.start)
				err := p.dispatch(s, true)
				if s.gen != p.serial {
					p.mu.Unlock()
					return false
				}
				if err == nil || s.delivered.Load() {
					p.mu.Unlock()
					timer.Reset(delay)
					continue
				}
				reason = err.Error()
			}
			if p.startup != nil {
				// The shared deadline handles a missing GET even after a retry.
				p.mu.Unlock()
				continue
			}
			p.diagnoseMissing(s)
			p.failed(envDefault(s.label, s.t.Title), "取流超时 · "+reason, s.start)
			log.Printf("stream device=%q timeout=%q", p.dev.Name, reason)
			p.mu.Unlock()
			return false
		}
	}
}
