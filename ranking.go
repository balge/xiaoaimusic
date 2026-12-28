package main

import (
	"context"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"
)

// A full title can itself contain 的. Only treat the prefix as an artist
// when there is no full-title match or the requested pair is confirmed.
func requestedArtist(q string, tracks []Track) string {
	artist, title := songHint(q)
	if artist == "" || title == "" {
		return artist
	}
	full := false
	for _, t := range tracks {
		if norm(t.Artist) == norm(artist) && norm(t.Title) == norm(title) {
			return artist
		}
		if norm(t.Title) == norm(q) {
			full = true
		}
	}
	if full {
		return ""
	}
	return artist
}

// Credits in version suffixes are hints, not a catalogue of guaranteed originals.
// Ignore conflicting credits and never overrule an explicit singer.
var creditPattern = regexp.MustCompile(`[（(【\[]\s*原唱[：: ]+([^）)】\]]{1,40})[）)】\]]`)

func originalArtist(q string, tracks []Track) string {
	hint := ""
	for _, t := range tracks {
		if !strings.Contains(t.Title, "原唱") {
			continue
		}
		m := creditPattern.FindStringSubmatchIndex(t.Title)
		if m == nil {
			continue
		}
		prefix, _, _ := strings.Cut(strings.NewReplacer("（", "(", "【", "(", "[", "(").Replace(t.Title[:m[0]]), "(")
		if norm(prefix) != norm(q) {
			continue
		}
		singer := strings.TrimSpace(t.Title[m[2]:m[3]])
		if hint != "" && norm(hint) != norm(singer) {
			return ""
		}
		hint = singer
	}
	return hint
}
func hasRecording(rows []Track, artist, title string) bool {
	for _, t := range rows {
		if norm(t.Artist) == norm(artist) && norm(t.Title) == norm(title) {
			return true
		}
	}
	return false
}

var versionSuffix = regexp.MustCompile(`(?i)(live|现场|演唱会|伴奏|ktv|卡拉ok|纯音乐|翻唱|cover|dj|remix|加速|片段|铃声|钢琴版|吉他版|原唱[:： ]|串烧|环绕|混音|演唱會|组曲|合辑|伴唱|舞曲版|加快版|抖音版|慢速版|变速版|翻弹|medley)`)

func unwantedVersion(t Track, title string) bool {
	name, base := norm(t.Title), norm(title)
	if base == "" || name == base {
		return false
	}
	if tail, ok := strings.CutPrefix(name, base); ok && strings.IndexAny(tail, "([（【") == 0 {
		return true
	}
	return strings.Contains(name, base) && versionSuffix.MatchString(strings.Replace(name, base, "", 1))
}

func studioTrack(t Track) bool {
	return !versionSuffix.MatchString(t.Title) && !strings.ContainsAny(t.Title, "+＋") && (t.Duration == 0 || t.Duration >= 60 || t.Platform == "local")
}

type candidate struct {
	track  Track
	points int
	reason string
}

func ranked(q string, tracks []Track) []candidate {
	// Count each platform once per recording. Duplicate compilation albums
	// on a single service do not increase confidence.
	votes := map[[2]string]map[string]bool{}
	key := func(t Track) [2]string { return [2]string{norm(t.Artist), norm(t.Title)} }
	for _, t := range tracks {
		k := key(t)
		if votes[k] == nil {
			votes[k] = map[string]bool{}
		}
		votes[k][t.Platform] = true
	}
	priority := map[string]int{"local": 6, "wy": 5, "tx": 4, "kg": 3, "kw": 2, "mg": 1}
	artist := norm(requestedArtist(q, tracks))
	singer, song := songHint(q)
	artistOnly := singer != "" && song == ""
	hint := norm(originalArtist(q, tracks))
	title := q
	if artist != "" {
		_, title = songHint(q)
	}
	out := make([]candidate, 0, len(tracks))
	for _, t := range tracks {
		base := score(t, q)
		var reasons []string
		if artistOnly {
			base = 100
			reasons = append(reasons, "歌手作品")
			if !studioTrack(t) {
				base -= 150
				reasons = append(reasons, "非录音室单曲")
			}
		}
		pts := base
		if artist != "" && norm(t.Artist) != artist {
			pts -= 300
			reasons = append(reasons, "歌手不符")
		} else if base >= 135 {
			reasons = append(reasons, "精确匹配")
		}
		if n := len(votes[key(t)]); n > 1 && t.Artist != "" {
			pts += (n - 1) * 5
			reasons = append(reasons, fmt.Sprintf("%d个平台", n))
		}
		if artist == "" && hint != "" && norm(t.Artist) == hint && norm(t.Title) == norm(q) {
			pts += 45
			reasons = append(reasons, "匹配原唱标注")
		}
		if unwantedVersion(t, title) {
			pts -= 60
			reasons = append(reasons, "非指定版本")
		}
		if t.Duration > 0 && t.Duration < 60 && t.Platform != "local" {
			pts -= 35
			reasons = append(reasons, "短片段")
		}
		if t.SearchRank > 0 {
			pts += max(0, 16-t.SearchRank)
			if t.SearchRank == 1 {
				pts += 4
			}
			reasons = append(reasons, fmt.Sprintf("站内第%d", t.SearchRank))
		}
		if t.Platform == "local" {
			pts += 15
			reasons = append(reasons, "本地")
		}
		out = append(out, candidate{t, pts, strings.Join(reasons, "、")})
	}
	sort.Slice(out, func(i, j int) bool {
		x, y := out[i], out[j]
		if x.points != y.points {
			return x.points > y.points
		}
		if a, b := priority[x.track.Platform], priority[y.track.Platform]; a != b {
			return a > b
		}
		return x.track.ID < y.track.ID
	})
	return out
}
func (p *Player) traceCandidates(label, q string, tracks []Track, start time.Time) {
	if q == "" || len(tracks) == 0 {
		return
	}
	rows := ranked(q, tracks)
	parts := make([]string, 0, 3)
	for _, c := range rows[:min(len(rows), 3)] {
		parts = append(parts, fmt.Sprintf("%s %s / %s %d分（%s）", c.track.Platform, c.track.Artist, c.track.Title, c.points, envDefault(c.reason, "文本匹配")))
	}
	p.log(label, "候选 · "+strings.Join(parts, "；"), start)
}

// Versions through 0.1.2 sometimes stored the copyright holder's ID.
// Do not reuse that ID or the corresponding cached audio.
func repairWY(ctx context.Context, t Track) (Track, error) {
	if !t.LegacyWY {
		return t, nil
	}

	for _, r := range online(ctx, "wy", strings.TrimSpace(t.Artist+" "+t.Title)) {
		if norm(r.Artist) != norm(t.Artist) || norm(r.Title) != norm(t.Title) {
			continue
		}
		if t.Duration > 0 && r.Duration > 0 && absDiff(t.Duration, r.Duration) > 5 {
			continue
		}
		return r, nil
	}
	return Track{}, fail("旧队列歌曲无法确认版本，请重新搜索")
}
func absDiff(a, b int) int { return max(a-b, b-a) }
