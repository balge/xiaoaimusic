package main

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
)

type Track struct {
	SearchRank                                    int  `json:",omitempty"`
	LegacyWY                                      bool `json:",omitempty"`
	Platform, ID, Title, Artist, Album, Hash, Mid string
	Duration                                      int
}

func str(x any) string {
	if x == nil {
		return ""
	}
	return fmt.Sprint(x)
}
func field(x any, keys ...string) any {
	for _, k := range keys {
		switch v := x.(type) {
		case M:
			x = v[k]
		case []any:
			if len(v) == 0 {
				return nil
			}
			x = v[0]
		default:
			return nil
		}
	}
	return x
}
func first(m M, keys ...string) string {
	for _, k := range keys {
		if x := str(m[k]); x != "" {
			return x
		}
	}
	return ""
}

var normalize = strings.NewReplacer(" ", "", "·", "", "，", "", "。", "", "！", "")

func norm(s string) string {
	return strings.ToLower(normalize.Replace(s))
}
func score(t Track, q string) int {
	name, artist := norm(t.Title), norm(t.Artist)
	s := norm(q)
	if name == "" || s == "" {
		return -1
	}
	n := -1
	switch {
	case s == artist+"的"+name || s == artist+name || s == name+artist:
		n = 150
	case s == name:
		n = 135
	case strings.Contains(s, name) && artist != "" && strings.Contains(s, artist):
		n = 115
	case strings.Contains(name, s):
		n = 85
	case artist != "" && strings.HasPrefix(s, artist+"的") && strings.Contains(name, strings.TrimPrefix(s, artist+"的")):
		n = 100
	case s == artist:
		n = 70
	case strings.Contains(s, name):
		n = 30
	}
	for _, v := range []string{"live", "现场", "伴奏", "纯音乐", "翻唱", "cover", "dj", "remix", "加速", "片段", "高潮部分", "铃声", "伴奏版"} {
		if strings.Contains(name, v) != strings.Contains(s, v) {
			n -= 45
		}
	}
	if n >= 0 && t.Platform == "local" {
		n += 8
	}
	return n
}
func (a *App) local() []Track {
	out := []Track{{Platform: "local", ID: "@test", Title: "音箱测试音", Artist: "小爱播放", Duration: 2}}
	files, _ := os.ReadDir(a.dir + "/music")
	for _, f := range files {
		if !f.Type().IsRegular() {
			continue
		}
		ext := filepath.Ext(f.Name())
		switch strings.ToLower(ext) {
		case ".mp3", ".wav", ".m4a", ".flac", ".ogg":
		default:
			continue
		}
		name := strings.TrimSuffix(f.Name(), ext)
		art, title, ok := strings.Cut(name, " - ")
		if !ok {
			title = name
			art = ""
		}
		out = append(out, Track{Platform: "local", ID: f.Name(), Artist: art, Title: title})
	}
	return out
}

// Keep legacy mg queue support, but its search endpoint returns HTML.
var platforms = []string{"kw", "kg", "tx", "wy"}

type searchPage struct {
	tracks                       []Track
	raw, missingID, missingTitle int
	total, status                string
}

func online(ctx context.Context, p, q string) []Track { return lookup(ctx, p, q).tracks }
func lookup(ctx context.Context, p, q string) searchPage {
	kw := url.QueryEscape(q)
	paths := map[string]string{
		"kw": "https://search.kuwo.cn/r.s?all=" + kw + "&ft=music&itemset=web_2013&client=kt&pn=0&rn=30&rformat=json&encoding=utf8",
		"kg": "https://songsearch.kugou.com/song_search_v2?format=json&page=1&pagesize=30&keyword=" + kw,
		"tx": "https://c.y.qq.com/splcloud/fcgi-bin/smartbox_new.fcg?format=json&key=" + kw,
		"wy": "https://music.163.com/api/search/get/web?type=1&offset=0&limit=30&s=" + kw,
		"mg": "https://m.music.migu.cn/migu/remoting/scr_search_tag?type=2&pgc=1&rows=30&keyword=" + kw}
	req, _ := http.NewRequestWithContext(ctx, "GET", paths[p], nil)
	res, e := http.DefaultClient.Do(req)
	if e != nil {
		status := "request_error"
		if ctx.Err() != nil {
			status = ctx.Err().Error()
		}
		return searchPage{status: status}
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return searchPage{status: fmt.Sprintf("http_%d", res.StatusCode)}
	}
	b, e := limited(res.Body, 2<<20)
	if e != nil {
		return searchPage{status: "read_error"}
	}
	return decodePage(p, string(b))
}
func parseResults(p, raw string) []Track { return decodePage(p, raw).tracks }
func decodePage(p, raw string) searchPage {
	if p == "kw" && strings.HasPrefix(raw, "{'") {
		raw = strings.ReplaceAll(raw, "'", "\"")
	}
	var root M
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.UseNumber()
	if dec.Decode(&root) != nil {
		return searchPage{status: "invalid_json"}
	}
	keys := map[string][]string{"kw": {"abslist"}, "kg": {"data", "lists"}, "tx": {"data", "song", "itemlist"}, "wy": {"result", "songs"}, "mg": {"musics"}}
	list, ok := field(root, keys[p]...).([]any)
	if !ok {
		return searchPage{status: "no_list"}
	}
	totals := map[string][]string{"kg": {"data", "total"}, "kw": {"TOTAL"}, "tx": {"data", "song", "count"}, "wy": {"result", "songCount"}, "mg": {"totalCount"}}
	page := searchPage{raw: len(list), status: "ok", total: str(field(root, totals[p]...))}
	for index, obj := range list {
		m, _ := obj.(M)
		t := Track{Platform: p, Title: first(m, "SongName", "songname", "songName", "name", "SONGNAME", "NAME"), Artist: first(m, "SingerName", "singername", "singerName", "ARTIST", "artist"), Album: first(m, "AlbumName", "albumname", "albumName", "ALBUM"), SearchRank: index + 1, Hash: first(m, "FileHash", "hash"), Mid: first(m, "mid", "songmid")}
		switch p {
		case "wy":
			t.ID = first(m, "id")
		case "tx":
			t.ID = t.Mid
			t.Artist = str(m["singer"])
		case "kw":
			t.ID = first(m, "MUSICRID", "id")
		case "kg":
			t.ID = t.Hash
		case "mg":
			t.ID = first(m, "copyrightId", "id")
		}
		if p == "kw" {
			clean := func(v string) string { return strings.ReplaceAll(html.UnescapeString(v), "\u00a0", " ") }
			t.Title = clean(t.Title)
			t.Artist = clean(t.Artist)
			t.Album = clean(t.Album)
		}
		t.ID = strings.TrimPrefix(t.ID, "MUSIC_")
		if t.Artist == "" {
			t.Artist = str(field(m, "artists", "0", "name"))
			if t.Artist == "" {
				t.Artist = str(field(m, "singer", "0", "name"))
			}
		}
		if t.Album == "" {
			t.Album = str(field(m, "album", "name"))
		}
		if p == "kg" && t.Title == "" {
			_, t.Title, _ = strings.Cut(first(m, "filename"), " - ")
		}
		fmt.Sscan(first(m, "Duration", "duration", "interval", "DURATION"), &t.Duration)
		if t.Duration > 10000 {
			t.Duration /= 1000
		}
		switch {
		case strings.TrimSpace(t.Title) == "":
			page.missingTitle++
		case t.ID == "" || t.ID == "0":
			page.missingID++
		default:
			page.tracks = append(page.tracks, t)
		}
	}
	return page
}
func (a *App) search(ctx context.Context, q string) []Track {
	tracks := []Track{}
	q = strings.TrimSpace(q)
	for _, t := range a.local() {
		if q == "" || score(t, q) >= 0 || strings.Contains(norm(t.Artist+t.Title), norm(q)) {
			tracks = append(tracks, t)
		}
	}
	if q == "" || len(q) > 300 {
		return tracks
	}
	if len(tracks) > 0 {
		ordered := ranked(q, tracks)
		if score(ordered[0].track, q) >= 135 {
			for i, c := range ordered {
				tracks[i] = c.track
			}
			return tracks
		}
	}
	timeout := a.platformTimeout()
	seq := searchSeq.Add(1)
	seen := map[[2]string]int{}
	// Merge in query order so equal results do not depend on network timing.
	type query struct{ phase, p, term string }
	batch := func(phase, term string) []query {
		var queries []query
		for _, p := range platforms {
			queries = append(queries, query{phase, p, term})
		}
		return queries
	}
	fetch := func(services []query) {
		ctx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		pages := make([]chan searchPage, len(services))
		for i, req := range services {
			ch := make(chan searchPage, 1)
			pages[i] = ch
			go func() { ch <- lookup(ctx, req.p, req.term) }()
		}
		for i, req := range services {
			p, phase := req.p, req.phase
			page := <-pages[i]
			duplicates := 0
			for _, t := range page.tracks {
				k := [2]string{p, t.ID}
				if j, ok := seen[k]; ok {
					duplicates++
					if t.SearchRank < tracks[j].SearchRank {
						tracks[j] = t
					}
					continue
				}
				seen[k] = len(tracks)
				tracks = append(tracks, t)
			}
			log.Printf("search id=%d phase=%s platform=%s status=%q total=%q raw=%d added=%d missing_id=%d missing_title=%d duplicate=%d", seq, phase, p, page.status, page.total, page.raw, len(page.tracks)-duplicates, page.missingID, page.missingTitle, duplicates)
		}
	}
	artist, title := songHint(q)
	if artist != "" && title != "" {
		// Keep the complete title for songs containing 的. The suggestion service
		// needs a space between the singer and title for explicit requests.
		fetch(append(batch("title", q), batch("pair", artist+" "+title)...))
	} else {
		fetch(batch("title", q))
	}
	hint := originalArtist(q, tracks)
	if hint != "" && !hasRecording(tracks, hint, q) && ctx.Err() == nil {
		fetch(batch("credit", hint+" "+q))
	}
	for i, c := range ranked(q, tracks) {
		tracks[i] = c.track
		if i < 10 {
			log.Printf("candidate id=%d rank=%d platform=%s artist=%q title=%q site_rank=%d score=%d reason=%q", seq, i+1, c.track.Platform, c.track.Artist, c.track.Title, c.track.SearchRank, c.points, c.reason)
		}
	}
	return tracks
}

var searchSeq atomic.Uint64

var singerRequest = regexp.MustCompile(`^(?:请|麻烦)?(?:帮我|给我)?(?:放|播放|来|播|点|我想听|我要听|听)(?:一首|几首|一曲|首|点)?(.{2,40}的(?:歌|歌曲|音乐))$`)
var strict = regexp.MustCompile("^(播放歌曲|我想听|来一首|请播放歌曲)\\s*(.+)$")

func intent(s string, wide bool) (string, string) {
	s = strings.Trim(strings.TrimPrefix(strings.TrimSpace(s), "小爱同学"), " ，,。？！!?～")
	if genericSong.MatchString(norm(s)) || genericShort.MatchString(norm(s)) {
		return "random", ""
	}
	if m := singerRequest.FindStringSubmatch(norm(s)); m != nil {
		return "song", m[1]
	}
	if cmd := map[string]string{"继续播放": "play", "继续": "play", "暂停": "pause", "暂停播放": "pause", "停止": "stop", "停止播放": "stop", "下一首": "next", "上一首": "prev", "大声一点": "louder", "小声一点": "quieter"}[s]; cmd != "" {
		return cmd, ""
	}
	if m := strict.FindStringSubmatch(s); m != nil {
		term := strings.TrimSpace(m[2])
		if term == "" || otherAudio.MatchString(term) {
			return "", ""
		}
		return "song", term
	}
	if wide && strings.HasPrefix(s, "播放") && len(s) > 6 && !otherAudio.MatchString(strings.TrimSpace(s[6:])) {
		return "song", strings.TrimSpace(s[6:])
	}
	return "", ""
}
