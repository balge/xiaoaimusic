package main

import (
	"context"
	"encoding/json"
	"log"
	"strconv"
	"sync"
	"time"
)

type Player struct {
	a                           *App
	mu                          sync.Mutex
	dev                         Device
	mi                          *Mi
	ctx                         context.Context
	close                       context.CancelFunc
	cancel                      context.CancelFunc
	serial                      uint64
	mode, status, warning, path string
	pendingLabel                string
	startup                     *voiceStartup
	ready                       *readyLink
	misses                      int
	output, sink                string
	session                     *outputSession
	elapsed                     int64
	queue                       []Track
	pos, volume                 int
}

func (a *App) add(d Device) {
	if d.ID == "" || a.players[d.ID] != nil {
		return
	}
	ctx, close := context.WithCancel(context.Background())
	p := &Player{a: a, dev: d, ctx: ctx, close: close, status: "空闲", volume: 40, pos: -1, mode: envDefault(a.get("mode"+d.ID), "off")}
	p.output = envDefault(a.get("output:"+d.ID), "legacy")
	if d.Model == "OH2" && a.get("output:"+d.ID) == "" {
		p.output = "radio"
	}
	p.sink = a.get("sink:" + d.ID)
	var saved savedQueue
	if json.Unmarshal([]byte(a.get("queue:"+d.ID)), &saved) == nil && saved.Pos >= -1 && saved.Pos < len(saved.Tracks) {
		for i, t := range saved.Tracks {
			p.enqueue(t, i == saved.Pos)
		}
		if saved.Version == 0 {
			for i, t := range p.queue {
				if t.Platform == "wy" {
					p.queue[i].LegacyWY = true
				}
			}
		}
	}
	a.players[d.ID] = p
	if d.ID != "local" {
		p.mi = a.mi
		go p.poll()
	} else {
		p.mode = envDefault(a.get("mode"+d.ID), "observe")
	}
}

type savedQueue struct {
	Version int
	Tracks  []Track
	Pos     int
}

func (p *Player) persist() {
	if len(p.queue) > 300 {
		n := len(p.queue) - 300
		p.queue = p.queue[n:]
		p.pos = max(-1, p.pos-n)
	}
	p.a.set("queue:"+p.dev.ID, enc(savedQueue{Version: 1, Tracks: p.queue, Pos: p.pos}))
}
func (p *Player) view() M {
	p.mu.Lock()
	defer p.mu.Unlock()
	return M{"output": envDefault(p.output, "legacy"), "sink": p.sink, "elapsedMs": p.elapsed, "id": p.dev.ID, "name": p.dev.Name, "model": p.dev.Model, "mode": p.mode, "status": p.status, "warning": p.warning, "queue": append([]Track{}, p.queue...), "index": p.pos, "volume": p.volume, "path": p.path}
}
func (p *Player) log(q, msg string, start time.Time) { p.a.trace(p.dev.Name, q, msg, start) }
func (p *Player) voice(q string) {
	cmd, term := intent(q, p.a.get("wide") == "1")
	start := time.Now()
	p.mu.Lock()
	mode := p.mode
	own := p.path != "" || p.starting()
	p.mu.Unlock()
	if mode == "off" {
		return
	}
	if cmd == "" {
		p.log("未命中音乐口令", "已忽略，小爱将自行回答或播放", start)
		return
	}
	if mode == "observe" {
		if cmd != "song" && cmd != "random" {
			p.log(q, "观察 · 不下发控制", start)
			return
		}
		go func() {
			var tracks []Track
			tracks = p.voicePool(p.ctx, term)
			if len(tracks) > 1 {
				p.traceCandidates(q, term, tracks, start)
			}
			detail := "观察 · 没有候选歌曲"
			for c := range p.candidates(p.ctx, term, tracks) {
				detail = "观察 · " + c.track.Artist + " / " + c.track.Title + " · " + c.reason
				break
			}
			p.log(q, detail, start)
		}()
		return
	}
	if cmd == "song" || cmd == "random" {
		p.mu.Lock()
		defer p.mu.Unlock()
		if p.mode == "take" {
			p.beginRequest(Track{}, term, true, q)
		}
		return
	}
	if own {
		if e := p.command(Request{Action: cmd, Code: "voice"}); e != nil {
			p.log(q, e.Error(), start)
		}
	} else {
		p.log(q, "未接管当前播放", start)
	}
}
func (p *Player) closeOutput() {
	if p.session != nil {
		p.session.close()
		p.session = nil
	}
	p.path = ""
}
func (p *Player) invalidate() {
	p.closeOutput()
	p.resetTrack()
}
func (p *Player) resetTrack() {
	p.cancelStartup()
	p.elapsed = 0
	p.serial++
	if p.cancel != nil {
		p.cancel()
	}
}
func (p *Player) command(v Request) error {
	if v.Action == "voice" {
		p.voice(v.Query)
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if v.Action == "output" {
		return p.setOutput(v)
	}
	if v.Action == "mode" {
		if v.Value != "off" && v.Value != "observe" && v.Value != "take" {
			return fail("模式错误")
		}
		if v.Value == "take" && p.mi != nil && p.output != "pulse" && p.a.get("base") == "" {
			return fail("请先设置 NAS 局域网地址")
		}
		if p.mode != v.Value {
			key := "mode" + p.dev.ID
			p.a.set(key, v.Value)
			if p.a.get(key) != v.Value {
				return fail("模式保存失败，请重试")
			}
			p.invalidate()
			p.status = "空闲"
			p.mode = v.Value
			p.log("模式已保存", map[string]string{"off": "未启用", "observe": "观察", "take": "接管"}[v.Value], time.Now())
		}
		return nil
	}
	if v.Code == "voice" && p.mode != "take" {
		return nil
	}
	if p.mi != nil && p.mode != "take" {
		return fail("观察或未启用的音箱不能下发控制，请先开启接管")
	}
	now := time.Now()
	switch v.Action {
	case "start", "add", "next", "prev", "ended", "select", "clear":
		defer p.persist()
	}
	switch v.Action {
	case "probe":
		if p.mi == nil {
			return fail("请选择实体音箱")
		}
		p.begin(p.a.local()[0], "", false)
		return nil
	case "add", "start":
		if v.Track.Title == "" || v.Track.ID == "" || len(enc(v.Track)) > 4096 {
			return fail("曲目信息不完整")
		}
		if v.Action == "add" {
			p.enqueue(v.Track, false)
			return nil
		}
		p.enqueue(v.Track, true)
		p.begin(v.Track, "", false)
		return nil
	case "next", "prev", "ended", "select":
		if v.Action == "ended" && (v.Value != p.path || p.path == "") {
			return nil
		}
		next := p.successor()
		if v.Action == "ended" && p.pos >= 0 && p.pos < len(p.queue) && p.queue[p.pos].ID == "@test" {
			next = len(p.queue)
		}
		if v.Action == "prev" {
			next = p.pos - 1
		}
		if v.Action == "select" {
			var e error
			next, e = strconv.Atoi(v.Value)
			if e != nil {
				return e
			}
		}
		if next < 0 || next >= len(p.queue) {
			if v.Action == "ended" {
				p.invalidate()
				p.status = "播放结束"
				return nil
			}
			return fail("没有更多歌曲")
		}
		if v.Action == "ended" {
			p.log("播放队列", "自动续播 · "+p.queue[next].Title, now)
		}
		p.pos = next
		p.begin(p.queue[next], "", false)
		return nil
	case "pause", "play", "stop":
		if (p.startup != nil || p.status == handingBack) && v.Action != "stop" {
			if v.Action == "pause" {
				p.invalidate()
				p.status = "已暂停"
				p.log("播放控制", "已取消起播与回退", now)
			}
			return nil
		}
		if v.Action != "stop" && p.path == "" {
			if v.Action == "play" && p.pos >= 0 {
				p.begin(p.queue[p.pos], "", false)
				return nil
			}
			return fail("没有正在播放的歌曲")
		}
		if p.managed() {
			if v.Action == "stop" {
				p.invalidate()
			} else if p.session != nil {
				p.session.paused = v.Action == "pause"
			}
			p.status = map[string]string{"pause": "已暂停", "play": "播放中", "stop": "已停止"}[v.Action]
			break
		}
		if v.Action == "stop" {
			p.invalidate()
		}
		if _, e := p.send(v.Action, ""); e != nil {
			p.status = "控制失败"
			return e
		}
		p.status = map[string]string{"pause": "已暂停", "play": "播放中", "stop": "已停止"}[v.Action]
	case "volume", "quieter", "louder":
		n, _ := strconv.Atoi(v.Value)
		if v.Action == "louder" {
			n = p.volume + 5
		}
		if v.Action == "quieter" {
			n = p.volume - 5
		}
		n = min(100, max(0, n))
		if p.managed() {
			p.volume = n
			break
		}
		if _, e := p.send("volume", strconv.Itoa(n)); e != nil {
			return e
		}
		p.volume = n
	case "clear":
		if p.path != "" {
			return fail("请先停止播放")
		}
		p.invalidate()
		p.queue = nil
		p.pos = -1
		p.status = "空闲"
	default:
		return fail("未知操作")
	}
	p.log("播放控制", v.Action, now)
	return nil
}
func (p *Player) begin(t Track, q string, voice bool) {
	p.beginRequest(t, q, voice, "")
}
func (p *Player) beginRequest(t Track, q string, voice bool, request string) {
	start := time.Now()
	previous := p.pendingLabel
	replacing := p.starting()
	if p.session != nil && (p.session.transport == nil || p.session.listener.Load()) {
		p.resetTrack()
		p.session.song = nil
		if p.session.transport != nil {
			log.Printf("radio device=%q event=reuse", p.dev.Name)
		}
		p.session.paused = false
	} else {
		p.invalidate()
	}
	if replacing {
		p.log(previous, "已取消上次查找 · 收到新的播放请求", time.Now())
	}
	gen := p.serial
	ctx, cancel := context.WithCancel(p.ctx)
	p.cancel = cancel
	p.status = "正在查找"
	label := envDefault(q, t.Title)
	if voice && q == "" {
		label = "随机点歌"
	}
	label = envDefault(request, label)
	p.pendingLabel = label
	attempt := ctx
	var startup *voiceStartup
	interrupt := voice && p.mi != nil && (p.session == nil || p.output == "pulse" && !testToneRequest(q))
	if voice && p.mi != nil && !testToneRequest(q) {
		startup = p.armStartup(start, label)
		attempt = startup.ctx
	}
	wait := time.AfterFunc(2*time.Second, func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		if p.serial == gen && p.status == "正在查找" {
			p.log(label, "等待平台响应中", start)
		}
	})
	go func() {
		defer wait.Stop()
		problem := func(msg string) {
			p.mu.Lock()
			defer p.mu.Unlock()
			if gen == p.serial {
				p.failed(label, msg, start)
			}
		}
		var found []Track
		var stream *Stream
		var source string
		var err error
		if voice {
			var paused chan struct{}
			if interrupt && startup != nil {
				paused = make(chan struct{})
				go func() {
					defer close(paused)
					called := time.Now()
					log.Printf("voice device=%q interrupt_at=%d since_detection_ms=%d", p.dev.Name, called.UnixMilli(), called.Sub(start).Milliseconds())
					_, e := p.sendContext(attempt, "pause", "voice_interrupt")
					p.mu.Lock()
					defer p.mu.Unlock()
					if p.startup != startup || attempt.Err() != nil {
						return
					}
					startup.paused = e == nil
					log.Printf("voice device=%q pause_ack=%t pause_ms=%d", p.dev.Name, e == nil, time.Since(called).Milliseconds())
					if e != nil {
						p.log(label, "暂停未确认 · 继续尝试容器播放", start)
					}
					p.primeRadio(startup)
				}()
				// Give pause a head start, never serialize cloud latency with lookup.
				select {
				case <-paused:
				case <-time.After(10 * time.Millisecond):
				case <-attempt.Done():
					return
				}
			} else if interrupt {
				_, e := p.sendContext(attempt, "pause", "voice_interrupt")
				if _, e2 := p.sendContext(attempt, "stop", "voice_interrupt"); e != nil && e2 != nil {
					problem("无法打断原生播放")
					return
				}
			}
			found = p.voicePool(attempt, q)
			if attempt.Err() != nil {
				return
			}
			if len(found) > 1 {
				p.traceCandidates(label, q, found, start)
			}
			stream, source, err = p.selectVoiceFor(attempt, ctx, q, label, found, start)
			if paused != nil {
				select {
				case <-paused:
				case <-attempt.Done():
					return
				}
			}
		} else {
			p.log(label, "选中 · "+t.Platform+" · "+t.Artist+" / "+t.Title, start)
			stream, source, err = p.resolveTrack(ctx, t)
		}
		if err != nil {
			problem(err.Error())
			return
		}
		t = stream.t
		stream.variants = alternatives(t, found)
		stream.label = label
		stream.p = p
		stream.gen = gen
		stream.start = start
		stream.exp = time.Now().Add(2 * time.Hour)
		stream.first = make(chan struct{})
		p.mu.Lock()
		defer p.mu.Unlock()
		if gen != p.serial || ctx.Err() != nil || attempt.Err() != nil {
			return
		}
		if startup != nil {
			startup.selected = t
			startup.commit = func(selected Track) { p.enqueueVoice(selected, q, label, found, start) }
		}
		if p.managed() {
			if err := p.startOutput(stream, source); err != nil {
				if p.serial == gen {
					p.failed(label, err.Error(), start)
				}
				return
			}
			if voice && startup == nil && t.ID != "@test" {
				p.enqueueVoice(t, q, label, found, start)
			}
			if !voice && p.pos >= 0 && p.queue[p.pos].LegacyWY && t.Platform == "wy" {
				p.queue[p.pos] = t
				p.persist()
			}
			return
		}
		if startup != nil {
			startup.legacy = stream
		}
		path := p.a.register(stream)
		p.path = path
		alternate := false
		e := p.dispatch(stream, false)
		if gen != p.serial {
			return
		}
		if e != nil && p.mi != nil && !stream.delivered.Load() && attempt.Err() == nil {
			alternate = true
			e = p.dispatch(stream, true)
		}
		if gen != p.serial {
			return
		}
		if e != nil && !stream.delivered.Load() {
			p.failed(label, e.Error(), start)
			return
		}
		if !voice && p.pos >= 0 && p.queue[p.pos].LegacyWY && t.Platform == "wy" {
			p.queue[p.pos] = t
			p.persist()
		}
		if voice && startup == nil && t.ID != "@test" {
			p.enqueueVoice(t, q, label, found, start)
		}
		p.status = "等待拉流"
		detail := "已下发 · " + source
		if p.mi != nil {
			detail += " · " + playbackMethod(p.dev.Model, alternate)
		}
		if stream.growing != nil {
			detail += " · MP3 边下边播"
		} else if stream.mp3 && stream.file != "@test" {
			detail += " · 已准备 MP3"
		}
		p.log(label, detail, start)
		go func() {
			if p.waitFirst(stream, alternate) && p.mi != nil {
				if stream.t.ID == "@test" {
					p.finishProbe(stream)
				} else {
					p.watch(stream)
				}
			}
		}()
	}()
}
func (p *Player) watch(s *Stream) {
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	seen := false
	playbackStart := time.Now()
	for {
		select {
		case <-s.ctx.Done():
			return
		case <-ticker.C:
		}
		p.mu.Lock()
		if p.serial != s.gen {
			p.mu.Unlock()
			return
		}
		p.mu.Unlock()
		info, e := p.send("status", "")
		if e != nil || info == nil {
			continue
		}
		p.mu.Lock()
		if p.serial != s.gen {
			p.mu.Unlock()
			return
		}
		if vol, ok := info["volume"].(float64); ok {
			p.volume = int(vol)
		}
		switch str(info["status"]) {
		case "1":
			if p.status != "等待拉流" {
				if !seen {
					p.log(envDefault(s.label, s.t.Title), "设备报告播放", s.start)
				}
				seen = true
				p.status = "播放中"
			}
		case "2":
			if seen {
				p.status = "已暂停"
			}
		case "0", "3":
			if seen {
				path := p.path
				complete := s.t.Duration > 0 && time.Since(playbackStart) >= time.Duration(max(1, s.t.Duration-2))*time.Second
				if !complete {
					p.status = "外部中断"
					p.invalidate()
				}
				p.mu.Unlock()
				if complete {
					s.completeUntil.Store(time.Now().Add(30 * time.Second).UnixMilli())
					p.command(Request{Action: "ended", Value: path})
				}
				return
			}
		}
		p.mu.Unlock()
	}
}

// A probe must never stop a later song. Its completed URL serves only 204.
func (p *Player) finishProbe(s *Stream) {
	timer := time.NewTimer(time.Until(s.firstAt.Add(2 * time.Second)))
	defer timer.Stop()
	select {
	case <-s.ctx.Done():
		return
	case <-timer.C:
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.serial != s.gen || s.ctx.Err() != nil || p.mode != "take" {
		return
	}
	s.completeUntil.Store(time.Now().Add(30 * time.Second).UnixMilli())
	_, e := p.send("stop", "probe_finished")
	p.invalidate()
	p.status = "测试结束，请确认是否出声"
	if e != nil {
		p.status = "测试音停止指令失败"
	}
	p.log(envDefault(s.label, s.t.Title), p.status, s.start)
}
