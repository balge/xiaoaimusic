package main

import (
	"context"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// Keep the advertised length stable across HEAD, range probes and playback.
// Only publish the cache entry after all declared bytes have arrived.
const startupBytes = 128 << 10

type growingMP3 struct {
	track         Track
	mu            sync.Mutex
	part, dst     string
	size, written int64
	changed       chan struct{}
	done, failed  bool
	cancel        context.CancelFunc
}

func (g *growingMP3) notify(n int, done, failed bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.written += int64(n)
	g.done, g.failed = done, failed
	close(g.changed)
	g.changed = make(chan struct{})
}
func (g *growingMP3) download(ctx context.Context, body io.Closer, file *os.File, src io.Reader) {
	defer g.cancel()
	defer body.Close()
	defer os.Remove(g.part)
	defer file.Close()
	buf := make([]byte, 64<<10)
	written := int64(startupBytes)
	for ctx.Err() == nil {
		n, err := src.Read(buf)
		if n > 0 {
			if written+int64(n) > g.size {
				break
			}
			if _, e := file.Write(buf[:n]); e != nil {
				break
			}
			written += int64(n)
			g.notify(n, false, false)
		}
		if err == io.EOF && written == g.size && ctx.Err() == nil && file.Close() == nil && completeAudio(ctx, g.track, g.part) && ctx.Err() == nil && os.Rename(g.part, g.dst) == nil {
			g.notify(0, true, false)
			trimCache(filepath.Dir(g.dst))
			return
		}
		if err != nil {
			break
		}
	}
	g.notify(0, true, true)
	if ctx.Err() != context.Canceled {
		log.Printf("prepare incomplete bytes=%d expected=%d", written, g.size)
	}
}

type growingReader struct {
	g    *growingMP3
	file *os.File
	ctx  context.Context
}

func (r growingReader) ReadAt(b []byte, off int64) (int, error) {
	for {
		r.g.mu.Lock()
		available, done, changed := r.g.written, r.g.done, r.g.changed
		r.g.mu.Unlock()
		if off+int64(len(b)) <= available {
			return r.file.ReadAt(b, off)
		}
		if done {
			return 0, io.ErrUnexpectedEOF
		}
		select {
		case <-changed:
		case <-r.ctx.Done():
			return 0, r.ctx.Err()
		}
	}
}
func (g *growingMP3) serve(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	failed := g.failed
	g.mu.Unlock()
	if failed {
		http.Error(w, "incomplete upstream", http.StatusBadGateway)
		return
	}
	f, err := os.Open(g.part)
	if err != nil {
		f, err = os.Open(g.dst)
	}
	if err != nil {
		http.Error(w, "unavailable", http.StatusBadGateway)
		return
	}
	defer f.Close()
	reader := growingReader{g, f, r.Context()}
	http.ServeContent(w, r, "audio.mp3", time.Time{}, io.NewSectionReader(reader, 0, g.size))
}
