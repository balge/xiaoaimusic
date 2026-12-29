package main

import (
	"context"
	"fmt"
	"os"
)

type retryKey struct{}
type failedChannel struct{ platform, id string }

func retrying(ctx context.Context) bool { return ctx.Value(retryKey{}) != nil }

// Never change artist or recording for mid-song recovery.
func alternatives(t Track, rows []Track) []Track {
	group := []Track{t}
	if t.Artist == "" || t.Title == "" || t.Platform == "local" {
		return group
	}
	seen := map[string]bool{t.Platform: true}
	for _, v := range rows {
		if seen[v.Platform] || v.ID == "" || v.ID == "@test" || norm(v.Artist) != norm(t.Artist) || norm(v.Title) != norm(t.Title) {
			continue
		}
		if t.Duration > 0 && v.Duration > 0 && (v.Duration > t.Duration+5 || v.Duration < t.Duration-5) {
			continue
		}
		group = append(group, v)
		seen[v.Platform] = true
		if len(group) == 3 {
			break
		}
	}
	return group
}

// Keep the output clock and connection alive while replacing just the
// decoder. A replacement can neither outlive its track nor start a retry loop.
func (o *outputSession) recoverSong(s *Stream, reason string) {
	p := o.p
	o.song.cancel()
	if s.t.Platform == "local" || s.ctx.Err() != nil {
		p.failed(s.label, reason, s.start)
		return
	}
	if s.growing != nil {
		s.growing.cancel()
	}
	if s.cache != "" && s.cache == s.file {
		os.Remove(s.cache)
	}
	if s.sourceID != "" {
		p.a.db.Exec("update sources set bad=bad+1 where id=?", s.sourceID)
		p.a.penalize(s.sourceID, s.t.Platform)
	}
	if s.retried || !p.a.hasSource() {
		p.failed(s.label, reason+" · 无可用的同版本替代", s.start)
		return
	}
	o.song = nil
	offset := max(int64(0), p.elapsed-1000)
	p.status = "正在换源"
	p.log(s.label, fmt.Sprintf("%s · 同版本换源 · 已播 %d 毫秒", reason, p.elapsed), s.start)
	parent := s.ctx
	if p.startup != nil {
		parent = p.startup.ctx
	}
	group := alternatives(s.t, s.variants)
	go func() {
		ctx, cancel := context.WithTimeout(parent, p.a.platformTimeout())
		defer cancel()
		retry := context.WithValue(ctx, retryKey{}, failedChannel{s.t.Platform, s.sourceID})
		next, source, err := p.resolveGroup(retry, s.ctx, group)
		if err != nil && len(group) == 1 && ctx.Err() == nil && s.t.Artist != "" {
			extra := alternatives(s.t, p.a.search(ctx, s.t.Artist+"的"+s.t.Title))
			if len(extra) > 1 {
				next, source, err = p.resolveGroup(retry, s.ctx, extra[1:])
			}
		}
		p.mu.Lock()
		defer p.mu.Unlock()
		if p.session != o || p.serial != s.gen || s.ctx.Err() != nil || o.song != nil {
			return
		}
		if err != nil || ctx.Err() != nil {
			if err == nil {
				err = ctx.Err()
			}
			p.failed(s.label, "同版本换源失败 · "+safeSourceError(err), s.start)
			return
		}
		next.gen, next.p, next.label, next.start = s.gen, p, s.label, s.start
		next.retried = true
		next.offset = offset
		p.elapsed = offset
		if p.startup != nil {
			p.startup.selected = next.t
		} else if p.pos >= 0 && p.pos < len(p.queue) && sameSong(p.queue[p.pos], s.t) {
			p.queue[p.pos] = next.t
			p.persist()
		}
		p.log(s.label, fmt.Sprintf("同版本续播 · %s · %s · 从 %d 毫秒开始", next.t.Platform, source, offset), s.start)
		if err := p.startOutput(next, source); err != nil {
			p.failed(s.label, err.Error(), s.start)
		}
	}()
}
