package main

import (
	"context"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

func shortAudio(seconds, expected int) bool {
	return expected > 30 && seconds+max(8, expected/10) < expected
}

// A deliberately conservative 32 kbit/s floor catches preview clips early,
// without assuming the requested bitrate was actually served.
func plausibleSize(t Track, n int64) bool {
	return n < 0 || !shortAudio(int(n/4000), t.Duration)
}

func usableCache(t Track, path string) bool {
	st, e := os.Stat(path)
	return e == nil && st.Size() > 0 && plausibleSize(t, st.Size())
}

// Walk the packets rather than trusting a duration from the file header.
// Stream copy measures the timeline without re-encoding or playing the file.
func completeAudio(ctx context.Context, t Track, path string) bool {
	if t.Duration <= 30 || t.Platform == "local" {
		return true
	}
	if !usableCache(t, path) {
		return false
	}
	f, e := os.Open(path)
	if e != nil {
		return false
	}
	defer f.Close()
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "ffmpeg", "-v", "error", "-nostdin", "-protocol_whitelist", "pipe", "-format_whitelist", "mp3,flac,wav,aac,ogg,mov,matroska,webm,asf", "-i", "pipe:0", "-map", "0:a:0", "-c:a", "copy", "-progress", "pipe:1", "-f", "null", "-")
	cmd.Stdin = f
	b, err := cmd.Output()
	if err != nil {
		return false
	}
	var micros int64
	for _, line := range strings.Split(string(b), "\n") {
		if v, ok := strings.CutPrefix(line, "out_time_us="); ok {
			micros, _ = strconv.ParseInt(v, 10, 64)
		}
	}
	return !shortAudio(int(micros/1000000), t.Duration)
}
