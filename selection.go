package main

import (
	"context"
	"iter"
	"math/rand/v2"
	"regexp"
	"strings"
	"time"
)

// Match the entire request so a title like “我想听歌声与微笑” stays intact.
var genericSong = regexp.MustCompile(`^(请|麻烦)?(帮我|给我)?(随便|随机)?(我想听|我要听|想听|听|来|播放|放|播|点|选|推荐)(一?首|一?点|点儿|几首|一?些|个|段)?(好听的|好听点的|随机的)?(歌曲|歌|音乐|曲子)(听听|吧|呀|啊|呗|好吗|可以吗)?$`)
var genericShort = regexp.MustCompile(`^(请|麻烦)?(帮我|给我)?(随便|随机)?((来|放|播|播放|点|听|我想听|我要听)(一?首|几首)(好听的|好听点的)?|(来|放|播|播放)一?点好听的|我想听|我要听|(我想听听|我要听听)(歌|音乐)|(随便|随机)(来点|放点|听听|听|播放|放))(吧|呀|啊|呗)?$`)
var otherAudio = regexp.MustCompile(`^(今天的|今日|最新|早间|晚间|一段|一个|儿童)?(新闻|天气|预报|广播|电台|播客|相声|评书|故事|有声书|小说|闹钟|时间|笑话|白噪音|英语课|电视|视频|电影)`)

type choice struct {
	track  Track
	reason string
}

func testToneRequest(q string) bool {
	name := norm(q)
	return name == "音箱测试音" || name == "小爱播放的音箱测试音"
}

func sameSong(a, b Track) bool {
	return a.ID != "" && (a.Platform == b.Platform && a.ID == b.ID || norm(a.Title) == norm(b.Title) && norm(a.Artist) == norm(b.Artist))
}

func songHint(q string) (artist, title string) {
	artist, title, ok := strings.Cut(q, "的")
	if !ok || len([]rune(artist)) < 2 || title == "" {
		return "", q
	}
	switch title {
	case "歌", "歌曲", "音乐", "一首歌", "一首歌曲":
		title = ""
	}
	return artist, title
}

// Keep the first result for an explicit request deterministic. Generate each
// later group only if the previous group could not be resolved.
func (a *App) choices(ctx context.Context, q string, found, queue []Track, current Track) iter.Seq[choice] {
	return func(yield func(choice) bool) {
		seen := map[[2]string]bool{}
		library := a.local()
		pool := append(library, queue...)
		evidence := append(append([]Track{}, found...), pool...)
		required := norm(requestedArtist(q, evidence))
		_, requestedTitle := songHint(q)
		if required == "" {
			requestedTitle = q
		}
		strictVersion := false
		if required != "" && requestedTitle != "" {
			for _, row := range evidence {
				if norm(row.Artist) == required && (norm(row.Title) == norm(requestedTitle) || unwantedVersion(row, requestedTitle)) {
					strictVersion = true
					break
				}
			}
		}
		var repeat []choice
		onlineEnabled := a.hasSource()
		quality := envDefault(a.get("quality"), "320k")
		allowTest := testToneRequest(q)
		offer := func(t Track, why string) bool {
			if ctx.Err() != nil {
				return false
			}
			if (strictVersion && norm(t.Title) != norm(requestedTitle)) || unwantedVersion(t, requestedTitle) ||
				(q != "" && norm(t.Title) != norm(requestedTitle) && !studioTrack(t)) {
				return true
			}
			if required != "" && norm(t.Artist) != required {
				return true
			}
			key := [2]string{t.Platform, t.ID}
			if seen[key] || t.Title == "" || t.ID == "" || (t.ID == "@test" && !allowTest) {
				return true
			}
			seen[key] = true
			if t.Platform != "local" && !onlineEnabled {
				if file, _ := a.findCache(t, quality); file == "" && !a.hasMP3Cache(t, quality) {
					return true
				}
			}
			if why != "指定曲目" && why != "同版本" && sameSong(t, current) {
				repeat = append(repeat, choice{t, why})
				return true
			}
			return yield(choice{t, why})
		}
		if q == "" && len(found) > 0 {
			for _, v := range found {
				if studioTrack(v) && !offer(v, "随机播放") {
					return
				}
			}
		}
		artist, title := songHint(q)
		if q != "" && required == "" && title != "" {
			artist, title = "", q
		}
		if q != "" && title != "" && len(found) > 0 && score(found[0], q) >= 65 && !unwantedVersion(found[0], requestedTitle) && (required == "" || norm(found[0].Artist) == required) {
			best := found[0]
			if !offer(best, "指定曲目") {
				return
			}
			artist, title = best.Artist, best.Title
			for _, t := range found[1:] {
				if sameSong(best, t) && !offer(t, "同版本") {
					return
				}
			}
		}
		shuffle := func(list []Track) { rand.Shuffle(len(list), func(i, j int) { list[i], list[j] = list[j], list[i] }) }
		shuffle(pool)
		if q != "" {
			related := append(append([]Track{}, found...), pool...)
			for _, t := range related {
				if title != "" && norm(t.Title) == norm(title) && !offer(t, "相关 · 同名歌曲") {
					return
				}
			}
			if strictVersion {
				for _, c := range repeat {
					if !yield(c) {
						return
					}
				}
				return
			}
			if artist != "" {
				for _, t := range related {
					if norm(t.Artist) == norm(artist) && !offer(t, "相关 · 同歌手") {
						return
					}
				}
				if onlineEnabled && title != "" && ctx.Err() == nil && norm(artist) != norm(q) {
					more := a.search(ctx, artist)
					shuffle(more)
					for _, t := range more {
						if norm(t.Artist) == norm(artist) && !offer(t, "相关 · 同歌手") {
							return
						}
					}
				}
			}
		}
		if required != "" {
			for _, c := range repeat {
				if !yield(c) {
					return
				}
			}
			return
		}
		why := "随机播放"
		if q != "" {
			why = "未能匹配 · 随机回退"
		}
		// Without local music, refresh the pool so a new installation doesn't
		// alternate forever between the first two entries in its queue.
		if onlineEnabled && ctx.Err() == nil && len(library) == 1 {
			seeds := []string{"周杰伦", "孙燕姿", "陈奕迅", "王菲", "林俊杰", "五月天", "张学友", "莫文蔚", "邓紫棋", "朴树", "蔡健雅", "张惠妹"}
			more := a.search(ctx, seeds[rand.IntN(len(seeds))])
			pool = append(pool, more...)
			shuffle(pool)
		}
		for _, t := range pool {
			if !offer(t, why) {
				return
			}
		}
		if onlineEnabled && ctx.Err() == nil && len(library) > 1 {
			more := a.search(ctx, "流行音乐")
			shuffle(more)
			for _, t := range more {
				if !offer(t, why) {
					return
				}
			}
		}
		for _, c := range repeat {
			if ctx.Err() != nil || !yield(c) {
				return
			}
		}
	}
}

func (p *Player) candidates(ctx context.Context, q string, found []Track) iter.Seq[choice] {
	p.mu.Lock()
	queue := append([]Track{}, p.queue...)
	var current Track
	if p.pos >= 0 && p.pos < len(queue) {
		current = queue[p.pos]
	}
	p.mu.Unlock()
	return p.a.choices(ctx, q, found, queue, current)
}

// Resolve equivalent recordings together, never letting a faster cover
// displace a preferred singer. Stagger requests so a cache hit needs no network.
func (p *Player) resolveGroup(ctx, playback context.Context, rows []Track) (*Stream, string, error) {
	// Cap one candidate well below the startup budget so a hung source
	// cannot eat the whole window; the next candidate still gets a try.
	attempt, stop := context.WithTimeout(ctx, min(p.a.platformTimeout(), 4500*time.Millisecond))
	defer stop()
	if len(rows) == 1 {
		return p.resolveFor(attempt, playback, rows[0])
	}
	type outcome struct {
		s      *Stream
		source string
		err    error
	}
	ch := make(chan outcome, len(rows))
	for i, t := range rows {
		go func() {
			if i > 0 {
				select {
				case <-attempt.Done():
					ch <- outcome{err: attempt.Err()}
					return
				case <-time.After(time.Duration(i) * 40 * time.Millisecond):
				}
			}
			s, src, e := p.resolveFor(attempt, playback, t)
			ch <- outcome{s, src, e}
		}()
	}
	var best outcome
	for range rows {
		r := <-ch
		if best.s != nil && r.s != nil && r.s.growing != nil {
			r.s.growing.cancel()
		}
		if best.s == nil {
			best = r
			if r.err == nil {
				stop()
			}
		}
	}
	return best.s, best.source, best.err
}

func (p *Player) selectVoice(ctx context.Context, q, label string, found []Track, start time.Time) (*Stream, string, error) {
	return p.selectVoiceFor(ctx, ctx, q, label, found, start)
}
func (p *Player) selectVoiceFor(ctx, playback context.Context, q, label string, found []Track, start time.Time) (*Stream, string, error) {
	artist := requestedArtist(q, found)
	limit := 2*p.a.platformTimeout() + 500*time.Millisecond
	budget, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	hint := originalArtist(q, found)
	tried := map[[2]string]bool{}
	for c := range p.candidates(budget, q, found) {
		if budget.Err() != nil || len(tried) >= 8 {
			break
		}
		t := c.track
		id := [2]string{t.Platform, t.ID}
		if tried[id] {
			continue
		}
		tried[id] = true
		group := []Track{t}
		if (c.reason == "指定曲目" || c.reason == "同版本" || c.reason == "相关 · 同歌手") && t.Platform != "local" && p.a.hasSource() {
			platformSeen := map[string]bool{t.Platform: true}
			for _, other := range found {
				key := [2]string{other.Platform, other.ID}
				if !tried[key] && norm(other.Title) == norm(t.Title) && norm(other.Artist) == norm(t.Artist) && !platformSeen[other.Platform] {
					platformSeen[other.Platform] = true
					group = append(group, other)
					tried[key] = true
					if len(group) == 3 {
						break
					}
				}
			}
		}
		if ctx.Err() != nil {
			return nil, "", ctx.Err()
		}
		var sites []string
		for _, item := range group {
			sites = append(sites, item.Platform)
		}
		p.log(label, c.reason+" · "+strings.Join(sites, "+")+" · "+t.Artist+" / "+t.Title, start)
		stream, src, err := p.resolveGroup(budget, playback, group)
		if ctx.Err() != nil {
			return nil, "", ctx.Err()
		}
		if err == nil {
			chosen := stream.t
			if chosen.Platform != t.Platform {
				p.log(label, "同版本切换 · "+chosen.Platform+" · "+chosen.Artist+" / "+chosen.Title, start)
			}
			if hint != "" && artist == "" && norm(chosen.Title) == norm(q) && norm(chosen.Artist) != norm(hint) {
				why := "未找到原唱"
				if hasRecording(found, hint, q) {
					why = "原唱版本不可用"
				}
				p.log(label, why+" · "+hint+" · 改播同名版本 · "+chosen.Artist, start)
			}
			return stream, src, nil
		}
		p.log(label, t.Title+" · "+err.Error(), start)
	}
	if ctx.Err() != nil {
		return nil, "", ctx.Err()
	}
	if artist != "" {
		return nil, "", fail("未找到可播放的指定歌手作品 · " + artist)
	}
	return nil, "", fail("没有可播放的歌曲，请检查音源或本地曲库")
}

func (a *App) voiceSearch(ctx context.Context, q string) []Track {
	if artist, title := songHint(q); artist != "" && title == "" {
		var tracks []Track
		for _, v := range a.search(ctx, artist) {
			if norm(v.Artist) == norm(artist) && studioTrack(v) && v.ID != "@test" {
				tracks = append(tracks, v)
			}
		}
		for i, c := range ranked(q, tracks) {
			tracks[i] = c.track
		}
		return tracks
	}
	return a.search(ctx, q)
}
