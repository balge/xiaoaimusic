package main

import (
	"context"
	"encoding/json"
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
	last, _ := strconv.ParseInt(a.get("rotate_last"), 10, 64)
	return rotationConfig{
		Enabled: a.get("rotate_on") == "1",
		Count:   clamp(count, 1, 5, 2),
		Hours:   clamp(hours, 1, 168, 4),
		Last:    last,
		Status:  a.get("rotate_status"),
	}
}

func (a *App) saveRotation(v Request) error {
	if v.Count == nil || v.Hours == nil || *v.Count < 1 || *v.Count > 5 || *v.Hours < 1 || *v.Hours > 168 {
		return fail("轮换源数量须为 1–5 个，间隔须为 1–168 小时")
	}
	a.set("rotate_on", map[bool]string{true: "1"}[v.Enabled])
	a.set("rotate_count", strconv.Itoa(*v.Count))
	a.set("rotate_hours", strconv.Itoa(*v.Hours))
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
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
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
	var list []picked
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
		if !probeSource(ctx, string(b)) {
			log.Print("音源轮换跳过解析实测失败 ", s.Title)
			continue
		}
		name := strings.TrimSpace(s.Title)
		if name == "" {
			name = strings.TrimSpace(s.Name)
		}
		if len([]rune(name)) > 100 {
			name = string([]rune(name)[:100])
		}
		list = append(list, picked{name, string(b)})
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
	for {
		cfg := a.rotation()
		if cfg.Enabled && time.Now().Unix()-cfg.Last >= int64(cfg.Hours)*3600 {
			a.rotateSources(context.Background())
		}
		time.Sleep(time.Minute)
	}
}

// Monitor init success does not prove a source can resolve in this
// sandbox (some die on first parse). Accept a rotated source only if it
// resolves at least one sample track here.
func probeSource(ctx context.Context, script string) bool {
	samples := []Track{
		{Platform: "tx", ID: "0039MnYb0qxYhV", Title: "晴天", Artist: "周杰伦", Album: "叶惠美", Duration: 269},
		{Platform: "wy", ID: "5257138", Title: "屋顶", Artist: "周杰伦", Duration: 321},
	}
	src := Source{Kind: "JS", body: script}
	for _, t := range samples {
		c, cancel := context.WithTimeout(ctx, 20*time.Second)
		u, e := src.parse(c, t, "320k")
		cancel()
		if e == nil && u != "" {
			return true
		}
	}
	return false
}
