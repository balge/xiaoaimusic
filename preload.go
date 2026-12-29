package main

import (
	"context"
	"log"
	"time"
)

type readyKey struct{}
type readyLink struct {
	platform, id, source, quality, url string
	expires                            time.Time
}

func (r *readyLink) matches(t Track) bool {
	return r != nil && r.platform == t.Platform && r.id == t.ID && time.Now().Before(r.expires)
}

// Resolve one queued item, without downloading audio. The result stays in
// memory on this device and is only used while its source remains enabled.
func (p *Player) preloadNext(s *Stream) {
	n := p.successor()
	if s.t.ID == "@test" || p.dev.Model != "OH2" || p.pos < 0 || n >= len(p.queue) {
		return
	}
	t := p.queue[n]
	if t.Platform == "local" || t.LegacyWY || p.ready.matches(t) {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(s.ctx, p.a.platformTimeout())
		defer cancel()
		quality := envDefault(p.a.get("quality"), "320k")
		if quality == "flac" {
			quality = "320k"
		}
		if f, _ := p.a.findCache(t, quality); f != "" || p.a.hasMP3Cache(t, quality) {
			return
		}
		for _, src := range p.a.sources(true) {
			if ctx.Err() != nil {
				return
			}
			if p.a.cooling(src.ID, t.Platform) {
				continue
			}
			link, e := src.parse(ctx, t, quality)
			if e != nil {
				if ctx.Err() == nil {
					log.Printf("preload platform=%s source=%q result=%q", t.Platform, src.logName(), safeSourceError(e))
				}
				continue
			}
			p.mu.Lock()
			defer p.mu.Unlock()
			if ctx.Err() == nil && p.serial == s.gen {
				p.ready = &readyLink{t.Platform, t.ID, src.ID, quality, link, time.Now().Add(5 * time.Minute)}
				p.log(s.label, "已预解析下一首 · "+t.Title, s.start)
			}
			return
		}
	}()
}

func (p *Player) prioritizeReady(rows []Track) {
	p.mu.Lock()
	ready := p.ready
	p.mu.Unlock()
	for i, t := range rows {
		if ready.matches(t) {
			copy(rows[1:i+1], rows[:i])
			rows[0] = t
			return
		}
	}
}
