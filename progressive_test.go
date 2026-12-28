package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestOH2Progressive(t *testing.T) {
	for _, mode := range []string{"complete", "cancel", "truncated"} {
		t.Run(mode, func(t *testing.T) {
			p, sent := simulatedOH2(t)
			old := client
			t.Cleanup(func() { client = old })
			if e := p.a.changeSource(Request{Name: "test", Value: "https://example.com"}); e != nil {
				t.Fatal(e)
			}
			tone, _ := embedded.ReadFile("assets/test.mp3")
			data := bytes.Repeat(tone, 20)
			gate := make(chan struct{})
			defer func() {
				select {
				case <-gate:
				default:
					close(gate)
				}
			}()
			var calls atomic.Int32
			client = &http.Client{Transport: fakeTransport(func(r *http.Request) (*http.Response, error) {
				if r.URL.Path != "/fixture" {
					return response("application/json", `{"url":"https://example.com/fixture"}`), nil
				}
				calls.Add(1)
				reader, w := io.Pipe()
				res := response("audio/mpeg", "")
				res.Body = reader
				res.ContentLength = int64(len(data))
				go func() {
					defer w.Close()
					time.Sleep(time.Millisecond * 120)
					w.Write(data[:256<<10])
					select {
					case <-gate:
						if mode == "complete" {
							w.Write(data[256<<10:])
						}
					case <-r.Context().Done():
					}
				}()
				return res, nil
			})}
			track := Track{Title: "合成样本", Artist: "测试", ID: "slow", Platform: "tx"}
			start := time.Now()
			p.command(Request{Action: "start", Track: track})
			var addr string
			select {
			case r := <-sent:
				addr = r.addr
			case <-time.After(time.Second):
				t.Fatal("blocked on entire download")
			}
			get := func(method, rng string) *httptest.ResponseRecorder {
				req := httptest.NewRequest(method, addr, nil)
				req.RemoteAddr = "192.168.1.10:1234"
				req.Header.Set("Range", rng)
				out := httptest.NewRecorder()
				p.a.handler().ServeHTTP(out, req)
				return out
			}
			if head := get("HEAD", ""); head.Code != 200 || head.Header().Get("Content-Length") != fmt.Sprint(len(data)) {
				t.Fatal("invalid length", head.Header())
			}
			r := get("GET", "bytes=0-127")
			if r.Code != 206 || !bytes.Equal(r.Body.Bytes(), data[:128]) || r.Header().Get("Content-Range") != fmt.Sprintf("bytes 0-127/%d", len(data)) {
				t.Fatal("invalid initial range")
			}
			cold := time.Since(start)
			t.Log("synthetic cold first pull", cold)
			dst := cacheName(p.a.dir, track, "oh2-320k")
			if _, err := os.Stat(dst); !os.IsNotExist(err) {
				t.Fatal("published partial audio")
			}
			if mode == "complete" {
				full := make(chan *httptest.ResponseRecorder, 1)
				go func() { full <- get("GET", "bytes=0-") }()
				select {
				case <-full:
					t.Fatal("premature EOF")
				case <-time.After(30 * time.Millisecond):
				}
				close(gate)
				select {
				case all := <-full:
					if all.Code != 206 || !bytes.Equal(data, all.Body.Bytes()) {
						t.Fatal("full stream corrupted")
					}
				case <-time.After(time.Second):
					t.Fatal("full stream stalled")
				}
			} else if mode == "cancel" {
				p.command(Request{Action: "stop"})
			} else {
				close(gate)
			}
			waitFor(t, func() bool {
				entries, _ := os.ReadDir(p.a.dir + "/cache")
				for _, f := range entries {
					if strings.HasPrefix(f.Name(), "part-") {
						return false
					}
				}
				return true
			})
			contents, err := os.ReadFile(dst)
			if mode != "complete" {
				if !os.IsNotExist(err) {
					t.Fatal("incomplete cache")
				}
				return
			}
			if !bytes.Equal(contents, data) {
				t.Fatal("incorrect cache")
			}
			if tail := get("GET", "bytes=-1024"); tail.Code != 206 || !bytes.Equal(tail.Body.Bytes(), data[len(data)-1024:]) {
				t.Fatal("invalid suffix")
			}
			start = time.Now()
			p.command(Request{Action: "start", Track: track})
			select {
			case r := <-sent:
				addr = r.addr
			case <-time.After(time.Second):
				t.Fatal("cache stalled")
			}
			if get("GET", "bytes=0-127").Code != 206 || calls.Load() != 1 {
				t.Fatal("cache miss")
			}
			t.Log("synthetic warm first pull", time.Since(start))
		})
	}
}

func TestOH2VoiceDownloadLifetime(t *testing.T) {
	p := testPlayer(t)
	p.dev.Model = "OH2"
	p.mi = &Mi{}
	old := client
	t.Cleanup(func() { client = old })
	tone, _ := embedded.ReadFile("assets/test.mp3")
	data := bytes.Repeat(tone, 20)
	gate := make(chan struct{})
	client = &http.Client{Transport: fakeTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path != "/body" {
			return response("application/json", `{"url":"https://example.com/body"}`), nil
		}
		in, out := io.Pipe()
		res := response("audio/mpeg", "")
		res.Body = in
		res.ContentLength = int64(len(data))
		go func() {
			defer out.Close()
			out.Write(data[:256<<10])
			select {
			case <-r.Context().Done():
			case <-gate:
				out.Write(data[256<<10:])
			}
		}()
		return res, nil
	})}
	if e := p.a.changeSource(Request{Name: "fixture", Value: "https://example.com"}); e != nil {
		t.Fatal(e)
	}
	ctx, cancel := context.WithTimeout(p.ctx, 2*time.Second)
	defer cancel()
	track := Track{Artist: "合成", Title: "样本", Platform: "tx", ID: "fixture"}
	s, _, err := p.selectVoice(ctx, "样本", "样本", []Track{track}, time.Now())
	close(gate)
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { b, _ := os.ReadFile(s.cache); return bytes.Equal(b, data) })
}
