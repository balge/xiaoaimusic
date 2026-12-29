package main

import (
	"context"
	"fmt"
	"math/rand/v2"
	"time"
)

func (p *Player) voicePool(ctx context.Context, q string) []Track {
	if q != "" {
		rows := p.a.voiceSearch(ctx, q)
		if artist, title := songHint(q); artist != "" && title == "" {
			p.prioritizeReady(rows)
		}
		return rows
	}
	p.mu.Lock()
	library := p.a.local()
	rows := append(library, p.queue...)
	var current Track
	if p.pos >= 0 && p.pos < len(p.queue) {
		current = p.queue[p.pos]
	}
	p.mu.Unlock()
	if len(library) == 1 && len(rows) < 7 && p.a.hasSource() {
		seeds := []string{"孙燕姿", "陈奕迅", "周杰伦", "林俊杰", "五月天", "王菲", "邓紫棋", "朴树"}
		rows = append(rows, p.a.search(ctx, seeds[rand.IntN(len(seeds))])...)
	}
	rand.Shuffle(len(rows), func(i, j int) { rows[i], rows[j] = rows[j], rows[i] })
	var choices, repeat []Track
	quality := envDefault(p.a.get("quality"), "320k")
	online := p.a.hasSource()
	for _, r := range rows {
		if r.ID == "@test" || !studioTrack(r) || r.ID == "" {
			continue
		}
		if !online && r.Platform != "local" {
			if f, _ := p.a.findCache(r, quality); f == "" && !p.a.hasMP3Cache(r, quality) {
				continue
			}
		}
		if sameSong(current, r) {
			repeat = append(repeat, r)
		} else {
			choices = append(choices, r)
		}
	}
	return append(choices, repeat...)
}
func (p *Player) indexOf(t Track) int {
	for i, row := range p.queue {
		if sameSong(row, t) {
			return i
		}
	}
	return -1
}
func (p *Player) enqueue(t Track, play bool) {
	if i := p.indexOf(t); i >= 0 {
		if play {
			p.pos = i
			p.queue[i] = t
		}
		return
	}
	p.queue = append(p.queue, t)
	if play {
		p.pos = len(p.queue) - 1
	}
}
func (p *Player) enqueueVoice(t Track, q, label string, found []Track, start time.Time) {
	artist, title := songHint(q)
	if q != "" && (artist == "" || title != "") {
		p.enqueue(t, true)
		p.persist()
		return
	}
	batch := []Track{t}
	seen := map[string]bool{norm(t.Title): true}
	for _, other := range found {
		if len(batch) == 5 {
			break
		}
		if other.ID == "@test" || !studioTrack(other) || seen[norm(other.Title)] || artist != "" && norm(other.Artist) != norm(artist) {
			continue
		}
		batch = append(batch, other)
		seen[norm(other.Title)] = true
	}
	// Move the requested set to the tail as a group, retaining unrelated history.
	kept := p.queue[:0]
	for _, old := range p.queue {
		duplicate := false
		for _, v := range batch {
			if sameSong(v, old) {
				duplicate = true
				break
			}
		}
		if !duplicate {
			kept = append(kept, old)
		}
	}
	p.pos = len(kept)
	p.queue = append(kept, batch...)
	p.persist()
	p.log(label, fmt.Sprintf("%s歌单 · %d 首 · 首曲 %s / %s", envDefault(artist, "随机"), len(batch), t.Artist, t.Title), start)
}
func (p *Player) successor() int {
	next := p.pos + 1
	for p.pos >= 0 && next < len(p.queue) && (p.queue[next].ID == "@test" || sameSong(p.queue[p.pos], p.queue[next])) {
		next++
	}
	return next
}
