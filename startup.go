package main

import (
	"context"
	"strings"
	"time"
)

// Only a taken-over speaker request can hand back to native playback.
// Protected by Player.mu. The startup deadline must never own the decoder
// or the progressive download once the first audio has been delivered.
type voiceStartup struct {
	ctx             context.Context
	cancel          context.CancelFunc
	start, deadline time.Time
	label           string
	paused          bool
	reused          bool
	legacy          *Stream
	selected        Track
	commit          func(Track)
	reason          string
	prompted        bool
}

// What to do when a taken-over voice request cannot start: prompt the
// user to pick another song (default), or hand back to native playback.
func (a *App) failAction() string {
	if a.get("fail_action") == "native" {
		return "native"
	}
	return "prompt"
}

func (p *Player) starting() bool {
	return p.status == "正在查找" || p.startup != nil || p.status == handingBack
}

func (p *Player) armStartup(start time.Time, label string) *voiceStartup {
	deadline := start.Add(p.a.platformTimeout())
	ctx, cancel := context.WithDeadline(p.ctx, deadline)
	v := &voiceStartup{ctx: ctx, cancel: cancel, start: start, deadline: deadline, label: label, reused: p.session != nil}
	p.startup = v
	context.AfterFunc(ctx, func() {
		if ctx.Err() == context.DeadlineExceeded {
			p.expireStartup(v)
		}
	})
	return v
}
func (p *Player) cancelStartup() {
	if v := p.startup; v != nil {
		p.startup = nil
		v.cancel()
	}
}
func (p *Player) started(at time.Time) bool {
	if v := p.startup; v != nil {
		if !at.Before(v.deadline) || v.reason != "" {
			return false
		}
		p.cancelStartup()
		if v.commit != nil {
			v.commit(v.selected)
		}
	}
	return true
}

// Keep the original deadline on early failure. Close all container resources
// immediately, so a late GET or decoder cannot claim this request.
func (p *Player) failed(label, msg string, start time.Time) {
	if v := p.startup; v != nil {
		if v.reason != "" {
			return
		}
		v.reason = msg
		p.closeOutput()
		if p.cancel != nil {
			p.cancel()
		}
		if p.a.failAction() == "prompt" {
			p.status = "播放失败"
			p.log(v.label, msg+" · 提示换一首", v.start)
			go p.promptFailure(v)
			return
		}
		p.status = "等待音箱回退"
		p.log(v.label, msg+" · "+p.status, v.start)
		return
	}
	p.invalidate()
	p.status = msg
	p.log(label, msg, start)
}

const handingBack = "正在回退音箱"

func (p *Player) expireStartup(v *voiceStartup) {
	p.mu.Lock()
	if p.startup != v || p.ctx.Err() != nil || p.mode != "take" {
		p.mu.Unlock()
		return
	}
	// A GET can complete before the cloud acknowledges the dispatch.
	if s := v.legacy; s != nil && s.delivered.Load() && p.started(s.firstAt) {
		p.mu.Unlock()
		return
	}
	reason := v.reason
	if reason == "" {
		reason = p.status
		if v.legacy != nil {
			reason = v.legacy.missing()
		}
	}
	missing := v.legacy
	if p.session != nil && p.session.transport != nil && !p.session.listener.Load() {
		missing = p.session.transport
	}
	count := 0
	if missing != nil && !missing.delivered.Load() {
		p.misses++
		count = p.misses
		reason = missing.missing()
	}
	if p.a.failAction() == "prompt" {
		if v.reason == "" {
			v.reason = reason
		}
		p.log(v.label, "容器起播超时 · "+reason+" · 提示换一首", v.start)
		p.mu.Unlock()
		p.promptFailure(v)
		return
	}
	p.invalidate()
	gen := p.serial
	ctx, cancel := context.WithTimeout(p.ctx, 5*time.Second)
	defer cancel()
	p.cancel = cancel
	p.status = handingBack
	p.log(v.label, "容器起播超时 · "+reason+" · "+handingBack, v.start)
	p.mu.Unlock()

	// Never blindly send play: the device could already be playing, have
	// stopped, or still point at our cancelled HTTP stream.
	info, err := p.sendContext(ctx, "status", "")
	if count > 0 {
		p.logMissing(v.label, v.start, count, info, err)
	}
	result := "音箱回退失败 · 未确认原生暂停状态"
	switch {
	case err != nil:
		result = "音箱回退失败 · " + err.Error()
	case strings.Contains(enc(info), "/stream/"):
		result = "音箱回退失败 · 音箱仍指向容器地址"
	case str(info["status"]) == "1":
		result = "已交还音箱 · 设备报告播放中"
	case str(info["status"]) == "2" && v.paused:
		if _, e := p.sendContext(ctx, "play", "voice_timeout"); e != nil {
			result = "音箱回退失败 · " + e.Error()
		} else {
			result = "已请求音箱恢复原生播放"
		}
	case str(info["status"]) == "0" || str(info["status"]) == "3":
		result = "音箱已停止 · 无可恢复的原生播放"
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.serial == gen && p.ctx.Err() == nil {
		p.status = result
		p.log(v.label, result, v.start)
	}
}

// Stop container output and ask the speaker to prompt for another song
// instead of resuming native playback. Runs without Player.mu held.
func (p *Player) promptFailure(v *voiceStartup) {
	p.mu.Lock()
	if v.prompted || p.startup != v || p.ctx.Err() != nil {
		p.mu.Unlock()
		return
	}
	v.prompted = true
	p.invalidate()
	gen := p.serial
	ctx, cancel := context.WithTimeout(p.ctx, 5*time.Second)
	p.cancel = cancel
	p.status = "播放失败 · 提示换一首"
	p.mu.Unlock()
	defer cancel()
	_, err := p.sendContext(ctx, "tts", "这首歌播放不了，换一首吧")
	result := "已提示换一首"
	if err != nil {
		result = "提示换一首失败 · " + err.Error()
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.serial == gen && p.ctx.Err() == nil {
		p.status = result
		p.log(v.label, result, v.start)
	}
}
