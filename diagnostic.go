package main

import (
	"context"
	"fmt"
	"log"
	"strings"
	"time"
)

// Device replies can contain signed media URLs. Expose only a media
// category and validated numeric fields, never the raw payload.
func playbackSummary(info M, err error, count int) string {
	status := map[string]string{"0": "空闲", "1": "播放中", "2": "暂停", "3": "停止"}[str(info["status"])]
	if status == "" {
		status = "未知"
	}
	if err != nil {
		status = "查询失败"
	}
	volume := "未知"
	if n, ok := info["volume"].(float64); ok && n >= 0 && n <= 100 {
		volume = fmt.Sprint(n)
	}
	media := "未知"
	switch {
	case strings.Contains(enc(info), "/stream/"):
		media = "容器流"
	case info["play_song_detail"] != nil || info["song"] != nil || info["url"] != nil || info["playList"] != nil:
		media = "其他媒体"
	}
	hint := "检查音箱能否访问取流地址和端口"
	if volume == "0" {
		hint = "先调高音箱音量，再测试"
	}
	if count >= 2 {
		hint = "请停止音箱当前播放，重启音箱后重发测试音，仍失败请切换播放输出并检查网络隔离"
	}
	return fmt.Sprintf("连续 %d 次未拉流 · 状态 %s · 音量 %s · 媒体 %s · %s", count, status, volume, media, hint)
}
func (p *Player) logMissing(label string, start time.Time, count int, info M, err error) {
	detail := playbackSummary(info, err, count)
	log.Printf("no_pull device=%q detail=%q", p.dev.Name, detail)
	p.log(label, detail, start)
}
func (p *Player) diagnoseMissing(s *Stream) {
	if p.mi == nil {
		return
	}
	p.misses++
	count := p.misses
	go func() {
		ctx, cancel := context.WithTimeout(p.ctx, 2*time.Second)
		defer cancel()
		info, err := p.sendContext(ctx, "status", "")
		if p.ctx.Err() == nil {
			p.logMissing(s.label, s.start, count, info, err)
		}
	}()
}
