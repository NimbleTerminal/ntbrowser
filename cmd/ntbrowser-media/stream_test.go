// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"nimbleterminal.dev/ntbrowser/hls"
	"nimbleterminal.dev/ntbrowser/internal/hlstest"
	"nimbleterminal.dev/ntmediabox"
)

const segment = time.Second

// clips are the segments of a test picture, and its init segment for fMP4.
type clips struct {
	init     []byte
	segments [][]byte
}

// makeClips has FFmpeg cut a test picture into segments of one second.
func makeClips(t *testing.T, format string, seconds int) clips {
	t.Helper()
	if os.Getenv("NTVIDEO_TEST_FILE") == "" {
		t.Skip("set NTVIDEO_TEST_FILE")
	}
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg makes the test streams")
	}
	dir := t.TempDir()
	args := []string{"-v", "error", "-f", "lavfi", "-i", "testsrc2=size=320x180:rate=25", "-t", strconv.Itoa(seconds),
		"-c:v", "libx264", "-preset", "ultrafast", "-pix_fmt", "yuv420p", "-g", "25",
		"-f", "hls", "-hls_time", "1", "-hls_list_size", "0"}
	if format == "fmp4" {
		args = append(args, "-hls_segment_type", "fmp4")
	}
	cmd := exec.Command(ffmpeg, append(args, "-hls_segment_filename", "%d.seg", "list.m3u8")...)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("ffmpeg: %v: %s", err, out)
	}
	var c clips
	c.init, _ = os.ReadFile(filepath.Join(dir, "init.mp4"))
	for i := range seconds {
		b, err := os.ReadFile(filepath.Join(dir, strconv.Itoa(i)+".seg"))
		if err != nil {
			t.Fatal(err)
		}
		c.segments = append(c.segments, b)
	}
	return c
}

func (c clips) recording() *hlstest.Server {
	s := &hlstest.Server{Target: segment, Length: segment, Count: len(c.segments), Media: func(_ string, seq uint64) []byte { return c.segments[seq] }}
	if c.init != nil {
		s.Head = "#EXT-X-MAP:URI=\"/init.mp4\"\n"
		s.Answer = func(w http.ResponseWriter, r *http.Request) bool {
			if r.URL.Path != "/init.mp4" {
				return false
			}
			_, _ = w.Write(c.init)
			return true
		}
	}
	return s
}

// viewer is ntbrowser without its screen: the session, the socket and the real
// helper in its real sandbox.
type viewer struct {
	t       *testing.T
	session *hls.Session
	pid     int

	mu     sync.Mutex
	stream *ntmediabox.Stream
	states []hls.State
	frames []seen
}

type seen struct {
	gen uint64
	at  time.Time
}

func watch(t *testing.T, srv *hlstest.Server) *viewer {
	t.Helper()
	media, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	h := realHelper(t, media)
	v := &viewer{t: t, pid: h.PID()}
	c := ntmediabox.NewClientWithKill(h.Conn, func(s ntmediabox.Status) {
		v.mu.Lock()
		st := v.stream
		v.mu.Unlock()
		if st != nil && st.Gen() == s.Gen {
			v.session.Status(hls.Status{Stream: st, Position: s.Position, Loading: s.State == ntmediabox.Loading, Buffering: s.State == ntmediabox.Buffering, Ended: s.State == ntmediabox.Ended, Err: s.Err})
		}
	}, func(f ntmediabox.Frame) {
		v.mu.Lock()
		v.frames = append(v.frames, seen{f.Gen, time.Now()})
		v.mu.Unlock()
	}, func() { h.Close() })
	t.Cleanup(func() { c.Close() })
	for _, err := range []error{c.Handshake("video"), c.Resize(160, 90)} {
		if err != nil {
			t.Fatal(err)
		}
	}
	fetch := func(ctx context.Context, r hls.Request) (hls.Response, error) {
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, httptest.NewRequestWithContext(ctx, http.MethodGet, r.URL, nil))
		if w.Code != http.StatusOK {
			return hls.Response{}, fmt.Errorf("status %d", w.Code)
		}
		return hls.Response{URL: r.URL, Body: w.Body.Bytes()}, nil
	}
	first, err := fetch(t.Context(), hls.Request{URL: "https://live.test/live.m3u8"})
	if err != nil {
		t.Fatal(err)
	}
	v.session, err = hls.New(hls.Config{
		Fetch: fetch,
		Open: func() (hls.Stream, error) {
			s, err := c.OpenStream(ntmediabox.StreamRequest{})
			if err != nil {
				return nil, err
			}
			v.mu.Lock()
			v.stream = s
			v.mu.Unlock()
			return s, nil
		},
		Play: func(on bool) error {
			if on {
				return c.Play()
			}
			return c.Pause()
		},
		Notify:       func(s hls.State) { v.mu.Lock(); v.states = append(v.states, s); v.mu.Unlock() },
		Height:       func() int { return 90 },
		SegmentLimit: 16 << 20,
	}, first)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); _ = v.session.Run(ctx) }()
	t.Cleanup(func() { cancel(); <-done })
	return v
}

// until waits for a state after the first skip ones, and says how many there
// have been.
func (v *viewer) until(skip int, what string, ok func(hls.State) bool) int {
	v.t.Helper()
	for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		v.mu.Lock()
		states := v.states
		v.mu.Unlock()
		for i := skip; i < len(states); i++ {
			if states[i].Phase == hls.Failed {
				v.t.Fatalf("failed: %v", states[i].Err)
			}
			if ok(states[i]) {
				return i + 1
			}
		}
	}
	v.t.Fatalf("never %s: %+v", what, v.states)
	return 0
}

func (v *viewer) phase(skip int, p hls.Phase) int {
	v.t.Helper()
	return v.until(skip, p.String(), func(s hls.State) bool { return s.Phase == p })
}

// gaps are the times without a picture between one stream and the next.
func (v *viewer) gaps() []time.Duration {
	v.mu.Lock()
	defer v.mu.Unlock()
	var out []time.Duration
	for i := 1; i < len(v.frames); i++ {
		if v.frames[i].gen != v.frames[i-1].gen {
			out = append(out, v.frames[i].at.Sub(v.frames[i-1].at))
		}
	}
	return out
}

func TestRealHelperStreams(t *testing.T) {
	const maxGap = 500 * time.Millisecond // design, 7.4
	for _, format := range []string{"ts", "fmp4"} {
		t.Run(format, func(t *testing.T) {
			t.Parallel()
			c := makeClips(t, format, 8)
			t.Run("plays to the end", func(t *testing.T) {
				t.Parallel()
				v := watch(t, clips{c.init, c.segments[:4]}.recording())
				began := time.Now()
				v.phase(0, hls.Ended)
				if took := time.Since(began); took < 3500*time.Millisecond || took > 8*time.Second {
					t.Errorf("4 s took %v", took)
				}
				v.until(0, "at 3 s", func(s hls.State) bool { return s.Phase == hls.Playing && s.Position == 3*time.Second })
				if n := len(v.frames); n < 50 {
					t.Errorf("%d pictures of 100", n)
				}
			})
			t.Run("stall", func(t *testing.T) {
				t.Parallel()
				srv := c.recording()
				var broken atomic.Bool
				answer := srv.Answer
				srv.Answer = func(w http.ResponseWriter, r *http.Request) bool {
					if broken.Load() && strings.HasPrefix(r.URL.Path, "/s/") {
						w.WriteHeader(http.StatusServiceUnavailable)
						return true
					}
					return answer != nil && answer(w, r)
				}
				media := srv.Media
				srv.Media = func(n string, seq uint64) []byte {
					if seq == 2 {
						broken.Store(true)
					}
					return media(n, seq)
				}
				v := watch(t, srv)
				n := v.phase(0, hls.Buffering)
				broken.Store(false)
				v.phase(v.phase(n, hls.Playing), hls.Ended)
				if len(v.gaps()) != 0 {
					t.Error("a stall needs no new stream")
				}
			})
			t.Run("discontinuity", func(t *testing.T) {
				t.Parallel()
				srv := c.recording() // 0 1 2, and 0 1 2 again: its clock goes back
				srv.Count = 6
				srv.Media = func(_ string, seq uint64) []byte { return c.segments[seq%3] }
				srv.Tags = func(_ string, seq uint64) string {
					if seq == 3 {
						return "#EXT-X-DISCONTINUITY\n"
					}
					return ""
				}
				v := watch(t, srv)
				v.until(0, "at 5 s", func(s hls.State) bool { return s.Phase == hls.Playing && s.Position == 5*time.Second })
				gaps := v.gaps()
				t.Logf("without a picture: %v", gaps)
				if len(gaps) != 1 || gaps[0] > maxGap {
					t.Errorf("%v without a picture, want one of at most %v", gaps, maxGap)
				}
			})
			t.Run("step", func(t *testing.T) {
				t.Parallel()
				v := watch(t, c.recording())
				n := v.until(0, "at 1 s", func(s hls.State) bool { return s.Phase == hls.Playing && s.Position == time.Second })
				v.session.Step(5 * time.Second)
				n = v.until(n, "at 7 s", func(s hls.State) bool { return s.Phase == hls.Playing && s.Position == 7*time.Second }) // a second after it landed, so with pictures
				v.session.Step(-5 * time.Second)
				v.until(n, "at 3 s", func(s hls.State) bool { return s.Phase == hls.Playing && s.Position == 3*time.Second })
				gaps := v.gaps()
				t.Logf("without a picture: %v", gaps)
				if len(gaps) != 2 || slices.Max(gaps) > maxGap {
					t.Errorf("%v without a picture, want two of at most %v", gaps, maxGap)
				}
			})
		})
	}
}

// TestRealHelperStreamsForLong plays a live stream for NTBROWSER_TEST_LIVE and
// compares memory at the end with that after a fifth of it.
func TestRealHelperStreamsForLong(t *testing.T) {
	length, err := time.ParseDuration(os.Getenv("NTBROWSER_TEST_LIVE"))
	if err != nil {
		t.Skip("set NTBROWSER_TEST_LIVE, such as 5m")
	}
	c := makeClips(t, "ts", int(length/segment)+30)
	srv := c.recording()
	srv.Window, srv.Count, srv.Live = 6, 0, true
	v := watch(t, srv)
	v.phase(0, hls.Playing)
	memory := func() (host, helper int) {
		var m runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&m)
		out, err := exec.Command("ps", "-o", "rss=", "-p", strconv.Itoa(v.pid)).Output()
		if err != nil {
			t.Fatal(err)
		}
		helper, err = strconv.Atoi(strings.TrimSpace(string(out)))
		if err != nil {
			t.Fatal(err)
		}
		return int(m.HeapAlloc >> 10), helper
	}
	time.Sleep(length / 5)
	host, helper := memory()
	time.Sleep(length - length/5)
	hostEnd, helperEnd := memory()
	t.Logf("host heap %d KiB, then %d; helper %d KiB, then %d", host, hostEnd, helper, helperEnd)
	if hostEnd > host*6/5+1024 || helperEnd > helper*6/5 {
		t.Error("memory grows")
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if st := v.states[len(v.states)-1]; st.Phase != hls.Playing || len(v.frames) < int(length/time.Second)*20 {
		t.Errorf("%+v after %d pictures", st, len(v.frames))
	}
	for _, st := range v.states[1:] {
		if st.Phase == hls.Buffering || st.Phase == hls.Stalled {
			t.Errorf("interrupted: %+v", st)
		}
	}
}
