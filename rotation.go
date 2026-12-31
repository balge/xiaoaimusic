package main

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Built-in LX source rotation from the AnhePlayer source monitor.
// The monitor re-checks every source every few hours and publishes a
// status JSON; we rank by current platform passes (QQ/NetEase weighted),
// average latency and recent history, then import the best N scripts.
// Auto-imported sources are marked auto=1 and replaced wholesale on the
// next rotation; manually added sources are never touched.
const rotationStatusURL = "https://anhe-player.loc.cc/sources-status.json"
const rotationScriptBase = "https://anhe-player.loc.cc/sources/"

type rotationConfig struct {
	Enabled bool
	Count   int
	Hours   int
	Health  int
	Last    int64
	Status  string
}

func clamp(n, lo, hi, def int) int {
	if n < lo || n > hi {
		return def
	}
	return n
}

func (a *App) rotation() rotationConfig {
	count, _ := strconv.Atoi(a.get("rotate_count"))
	hours, _ := strconv.Atoi(a.get("rotate_hours"))
	health, _ := strconv.Atoi(a.get("rotate_health"))
	last, _ := strconv.ParseInt(a.get("rotate_last"), 10, 64)
	return rotationConfig{
		Enabled: a.get("rotate_on") == "1",
		Count:   clamp(count, 1, 5, 2),
		Hours:   clamp(hours, 1, 168, 4),
		Health:  clamp(health, 5, 1440, 30),
		Last:    last,
		Status:  a.get("rotate_status"),
	}
}

func (a *App) saveRotation(v Request) error {
	if v.Count == nil || v.Hours == nil || *v.Count < 1 || *v.Count > 5 || *v.Hours < 1 || *v.Hours > 168 {
		return fail("轮换源数量须为 1–5 个，间隔须为 1–168 小时")
	}
	if v.Health != nil && (*v.Health < 5 || *v.Health > 1440) {
		return fail("健康检测间隔须为 5–1440 分钟")
	}
	a.set("rotate_on", map[bool]string{true: "1"}[v.Enabled])
	a.set("rotate_count", strconv.Itoa(*v.Count))
	a.set("rotate_hours", strconv.Itoa(*v.Hours))
	if v.Health != nil {
		a.set("rotate_health", strconv.Itoa(*v.Health))
	}
	if v.Enabled {
		go a.rotateSources(context.Background())
	}
	return nil
}

type monitorPlatform struct {
	Key string
	OK  bool
	MS  float64
}
type monitorSource struct {
	ID        string
	Title     string
	Name      string
	SourceURL *string `json:"sourceUrl"`
	Remote    bool
	Status    string
	InitOK    bool `json:"initOk"`
	Platforms []monitorPlatform
	History   []struct {
		OK     int
		Tested int
	}
}

func (s monitorSource) score() float64 {
	if !s.InitOK || s.Status == "unavailable" {
		return -1
	}
	weight := map[string]float64{"tx": 2, "wy": 2, "kg": 1, "kw": 1, "mg": 1, "qs": 0.5}
	score, latency, ok := 0.0, 0.0, 0
	for _, p := range s.Platforms {
		if p.OK {
			score += weight[p.Key]
			latency += p.MS
			ok++
		}
	}
	if ok == 0 {
		return -1
	}
	score -= latency / float64(ok) / 10000
	history := s.History
	if len(history) > 6 {
		history = history[len(history)-6:]
	}
	if len(history) > 0 {
		ratio := 0.0
		for _, h := range history {
			if h.Tested > 0 {
				ratio += float64(h.OK) / float64(h.Tested)
			}
		}
		score += 2 * ratio / float64(len(history))
	}
	return score
}

func (s monitorSource) scriptURL() string {
	if s.Remote && s.SourceURL != nil && *s.SourceURL != "" {
		return *s.SourceURL
	}
	return rotationScriptBase + s.ID + ".js"
}

var rotating sync.Mutex

func (a *App) rotateSources(ctx context.Context) {
	if !rotating.TryLock() {
		return
	}
	defer rotating.Unlock()
	cfg := a.rotation()
	if !cfg.Enabled {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Minute)
	defer cancel()
	fail := func(msg string) {
		log.Print("音源轮换失败 ", msg)
		a.set("rotate_last", strconv.FormatInt(time.Now().Unix(), 10))
		a.set("rotate_status", "失败："+msg)
	}
	res, e := external(ctx, rotationStatusURL, "GET", nil, nil)
	if e != nil {
		fail("拉取监测站状态失败：" + e.Error())
		return
	}
	body, e := limited(res.Body, 4<<20)
	res.Body.Close()
	if e != nil || res.StatusCode != 200 {
		fail("拉取监测站状态失败：HTTP " + strconv.Itoa(res.StatusCode))
		return
	}
	var doc struct {
		Sources []monitorSource
	}
	if json.Unmarshal(body, &doc) != nil || len(doc.Sources) == 0 {
		fail("监测站状态格式异常")
		return
	}
	sort.Slice(doc.Sources, func(i, j int) bool { return doc.Sources[i].score() > doc.Sources[j].score() })
	manual := 0
	for _, s := range a.sources(false) {
		if !s.Auto {
			manual++
		}
	}
	want := min(cfg.Count, 10-manual)
	if want < 1 {
		fail("手动音源已占满 10 个上限")
		return
	}
	type picked struct{ name, script string }
	var list, fallback []picked
	scanned := 0
	for _, s := range doc.Sources {
		if len(list) >= want {
			break
		}
		if s.score() < 0 {
			continue
		}
		r, e := external(ctx, s.scriptURL(), "GET", nil, nil)
		if e != nil {
			continue
		}
		b, e := limited(r.Body, 2<<20)
		r.Body.Close()
		if e != nil || r.StatusCode != 200 {
			continue
		}
		scanned++
		passes, e := probeSource(ctx, string(b))
		if passes == 0 {
			log.Print("音源轮换跳过解析实测失败 ", s.Title, " ", e)
			continue
		}
		name := strings.TrimSpace(s.Title)
		if name == "" {
			name = strings.TrimSpace(s.Name)
		}
		if len([]rune(name)) > 100 {
			name = string([]rune(name)[:100])
		}
		if passes >= 2 {
			list = append(list, picked{name, string(b)})
		} else {
			fallback = append(fallback, picked{name, string(b)})
		}
	}
	if len(list) == 0 {
		fail("候选音源全部下载或初始化失败，保留现有音源")
		return
	}
	tx, e := a.db.Begin()
	if e != nil {
		fail("写入音源失败")
		return
	}
	defer tx.Rollback()
	if _, e := tx.Exec("delete from sources where auto=1"); e != nil {
		fail("写入音源失败")
		return
	}
	names := []string{}
	for _, p := range list {
		if _, e := tx.Exec("insert into sources(id,name,body,enabled,auto) values(?,?,?,1,1)", id(), p.name, a.seal(p.script)); e != nil {
			fail("写入音源失败")
			return
		}
		names = append(names, p.name)
	}
	if tx.Commit() != nil {
		fail("写入音源失败")
		return
	}
	a.set("rotate_last", strconv.FormatInt(time.Now().Unix(), 10))
	a.set("rotate_status", "已轮换："+strings.Join(names, "、"))
	log.Print("音源轮换完成 ", strings.Join(names, "、"))
	a.preheat()
}

func (a *App) rotationLoop() {
	lastHealth := time.Now()
	for {
		cfg := a.rotation()
		if cfg.Enabled && time.Now().Unix()-cfg.Last >= int64(cfg.Hours)*3600 {
			a.rotateSources(context.Background())
			lastHealth = time.Now()
		} else if cfg.Enabled && time.Since(lastHealth) >= time.Duration(cfg.Health)*time.Minute {
			lastHealth = time.Now()
			a.checkSourceHealth()
		}
		time.Sleep(time.Minute)
	}
}

// Sources die between rotations. Probe only the current auto sources on
// the health interval; any failure triggers an immediate rotation
// instead of waiting for the next scheduled one.
func (a *App) checkSourceHealth() {
	for _, s := range a.sources(true) {
		if !s.Auto || s.Kind != "JS" {
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		passes, e := probeSource(ctx, s.body)
		cancel()
		if passes == 0 {
			log.Print("音源健康检测失败 ", s.Name, " ", e, "，立即轮换")
			a.rotateSources(context.Background())
			return
		}
	}
}

// Monitor init success does not prove a source can resolve in this
// sandbox (some die on first parse, others return prompt-length audio).
// Accept a rotated source only if both samples resolve here to audio
// whose size plausibly matches the track duration.
func probeSource(ctx context.Context, script string) (int, error) {
	samples := []Track{
		{Platform: "tx", ID: "0039MnYb0qxYhV", Title: "晴天", Artist: "周杰伦", Album: "叶惠美", Duration: 269},
		{Platform: "wy", ID: "5257138", Title: "屋顶", Artist: "周杰伦", Duration: 321},
	}
	src := Source{Kind: "JS", body: script}
	passes := 0
	var lastErr error
	for _, t := range samples {
		var e error
		for try := 0; try < 2; try++ {
			c, cancel := context.WithTimeout(ctx, 12*time.Second)
			u, err := src.parse(c, t, "320k")
			if err == nil && u != "" {
				err = probeAudio(c, t, u)
			}
			cancel()
			e = err
			if e == nil {
				break
			}
		}
		if e != nil {
			lastErr = e
		} else {
			passes++
		}
	}
	return passes, lastErr
}

func probeAudio(ctx context.Context, t Track, link string) error {
	res, e := external(ctx, link, "GET", map[string]string{"Range": "bytes=0-65535"}, nil)
	if e != nil {
		return e
	}
	defer res.Body.Close()
	if res.StatusCode != 200 && res.StatusCode != 206 {
		// Some CDNs reject Range; retry plain and only read the head.
		res.Body.Close()
		res, e = external(ctx, link, "GET", nil, nil)
		if e != nil {
			return e
		}
		defer res.Body.Close()
		if res.StatusCode != 200 {
			return fail("样本音频不可用")
		}
	}
	size := res.ContentLength
	if cr := res.Header.Get("Content-Range"); cr != "" {
		if i := strings.LastIndex(cr, "/"); i >= 0 {
			size, _ = strconv.ParseInt(cr[i+1:], 10, 64)
		}
	}
	if size > 0 && !plausibleSize(t, size) {
		return fail("样本音频长度不符")
	}
	head := make([]byte, 12)
	n, _ := io.ReadFull(res.Body, head)
	if n < 4 {
		return fail("样本音频为空")
	}
	mp3 := string(head[:3]) == "ID3" || head[0] == 0xff && head[1]&0xe6 == 0xe2
	flac := string(head[:4]) == "fLaC"
	m4a := n >= 8 && string(head[4:8]) == "ftyp"
	if !mp3 && !flac && !m4a && !strings.HasPrefix(res.Header.Get("Content-Type"), "audio/") {
		return fail("样本音频格式不符")
	}
	return nil
}
