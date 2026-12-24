// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

//go:build darwin

package main

import (
	"bytes"
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"nimbleterminal.dev/ntbrowser/hls"
	"nimbleterminal.dev/ntbrowser/internal/hlstest"
	"nimbleterminal.dev/ntbrowser/profile"
	"nimbleterminal.dev/ntbrowser/sandbox"
	"nimbleterminal.dev/ntbrowser/sound"
	"nimbleterminal.dev/ntmediabox"
)

// These tests play a stream through all of it: the session, the real media
// helper in its real sandbox, the real client and Speaker, and this helper's
// player, with a device that remembers when each sample is heard. Only what
// joins them is the test's own; app.TestBridgeOrder holds ntbrowser to the same
// order. Only on macOS is there any sound so far.

// runAs is what this test binary does under another name, before any test.
var runAs = map[string]func(){}

func TestMain(m *testing.M) {
	if run := runAs[filepath.Base(os.Args[0])]; run != nil {
		run()
		return
	}
	code := m.Run()
	if helperDir != "" {
		os.RemoveAll(helperDir)
	}
	os.Exit(code)
}

var helperDir string

// mediaHelper builds the real one.
var mediaHelper = sync.OnceValues(func() (string, error) {
	dir, err := os.MkdirTemp("", "ntbrowser-sound-test-")
	if err != nil {
		return "", err
	}
	helperDir = dir
	if dir, err = filepath.EvalSymlinks(dir); err != nil {
		return "", err
	}
	path := filepath.Join(dir, "ntbrowser-media")
	cmd := exec.Command("go", "build", "-o", path, ".")
	cmd.Dir = "../ntbrowser-media"
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := cmd.CombinedOutput(); err != nil {
		return "", fmt.Errorf("%w: %s", err, out)
	}
	return path, nil
})

// watcher sees the pictures as ntbrowser gets them, and hears the sound as the
// device plays it.
type watcher struct {
	*testing.T
	session *hls.Session
	dev     *collector
	height  atomic.Int32
	busy    atomic.Bool // hold the client's callbacks up once

	mu      sync.Mutex
	stream  *ntmediabox.Stream
	phases  []hls.State
	flashes []flash
	white   bool
	frames  int
	audio   ntmediabox.AudioState
	speaker sound.State
}

type flash struct {
	gen    uint64
	at     time.Time
	bright bool // as in every other second
}

func watch(t *testing.T, srv *hlstest.Server) *watcher {
	t.Helper()
	if os.Getenv("NTVIDEO_TEST_FILE") == "" {
		t.Skip("set NTVIDEO_TEST_FILE to run the real media helper")
	}
	path, err := mediaHelper()
	if err != nil {
		t.Fatal(err)
	}
	media, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	p, _ := profile.Builtin("glynx")
	p.Enforcement = profile.EnforceRequired
	h, err := sandbox.StartHelper(p.WithStream(), path, media)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { h.Close() })

	w := &watcher{T: t, dev: newCollector(57 * time.Millisecond)} // as a MacBook's
	w.height.Store(90)
	speaker := w.newSpeaker()
	c := ntmediabox.NewClientWithOptions(h.Conn, ntmediabox.ClientOptions{
		OnStatus: func(s ntmediabox.Status) {
			if w.busy.CompareAndSwap(true, false) {
				time.Sleep(300 * time.Millisecond)
			}
			speaker.Status(s)
			w.mu.Lock()
			st := w.stream
			w.mu.Unlock()
			if st != nil && st.Gen() == s.Gen {
				w.session.Status(hls.Status{Stream: st, Position: s.Position, Loading: s.State == ntmediabox.Idle || s.State == ntmediabox.Loading,
					Buffering: s.State == ntmediabox.Buffering, Ended: s.State == ntmediabox.Ended, Err: s.Err})
			}
		},
		OnFrame: func(f ntmediabox.Frame) {
			now, size := time.Now(), f.Image.Rect.Size()
			light := f.Image.RGBAAt(size.X/2, size.Y/2).R
			white := light > 128
			w.mu.Lock()
			defer w.mu.Unlock()
			if white && (!w.white || w.flashes[len(w.flashes)-1].gen != f.Gen) {
				w.flashes = append(w.flashes, flash{f.Gen, now, light > 215})
			}
			w.white = white
			w.frames++
		},
		OnAudio: speaker.Chunk,
		OnAudioState: func(st ntmediabox.AudioState) {
			speaker.Announce(st)
			w.mu.Lock()
			defer w.mu.Unlock()
			w.audio = st
		},
		OnKill: func() { h.Close() },
	})
	t.Cleanup(func() { c.Close() })
	for _, err := range []error{c.Handshake(ntmediabox.KindAV), c.Resize(160, 90)} {
		if err != nil {
			t.Fatal(err)
		}
	}

	fetch := func(ctx context.Context, r hls.Request) (hls.Response, error) {
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, httptest.NewRequestWithContext(ctx, http.MethodGet, r.URL, nil))
		if rec.Code != http.StatusOK {
			return hls.Response{}, fmt.Errorf("status %d", rec.Code)
		}
		return hls.Response{URL: r.URL, Body: rec.Body.Bytes()}, nil
	}
	first, err := fetch(t.Context(), hls.Request{URL: "https://live.test/live.m3u8"})
	if err != nil {
		t.Fatal(err)
	}
	w.session, err = hls.New(hls.Config{
		Fetch: fetch,
		Open: func() (hls.Stream, error) {
			s, err := c.OpenStream(ntmediabox.StreamRequest{})
			if err != nil {
				return nil, err
			}
			speaker.Open(s.Gen())
			w.mu.Lock()
			defer w.mu.Unlock()
			w.stream = s
			return s, nil
		},
		Play: func(on bool) error {
			if on {
				return c.Play()
			}
			return c.Pause()
		},
		Notify:       func(s hls.State) { w.mu.Lock(); defer w.mu.Unlock(); w.phases = append(w.phases, s) },
		Height:       func() int { return int(w.height.Load()) },
		SegmentLimit: 16 << 20,
	}, first)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); _ = w.session.Run(ctx) }()
	t.Cleanup(func() { cancel(); <-done })
	return w
}

// newSpeaker connects a Speaker to this helper's player over a real socket.
func (w *watcher) newSpeaker() *sound.Speaker {
	w.Helper()
	fds, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_STREAM, 0)
	if err != nil {
		w.Fatal(err)
	}
	var ends [2]net.Conn
	for i, fd := range fds {
		f := os.NewFile(uintptr(fd), "speaker")
		if ends[i], err = net.FileConn(f); err != nil {
			w.Fatal(err)
		}
		f.Close()
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		p := newPlayer(func() device { return w.dev }, func(st sound.State) { _ = sound.WriteState(ends[1], st) })
		if err := p.run(sound.NewReader(ends[1])); err != nil {
			w.Errorf("the speaker helper: %v", err)
		}
	}()
	s := sound.New(ends[0], sound.Options{Delay: sound.DefaultDelay, Notify: func(st sound.State) { w.mu.Lock(); defer w.mu.Unlock(); w.speaker = st }})
	s.SetGain(1)
	w.Cleanup(func() { s.Close(); <-done; ends[1].Close() })
	return s
}

// wait goes on until ok, which is called with mu held.
func (w *watcher) wait(what string, ok func() bool) {
	w.Helper()
	for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		w.mu.Lock()
		done := ok()
		if n := len(w.phases); n > 0 && w.phases[n-1].Phase == hls.Failed {
			w.mu.Unlock()
			w.Fatalf("failed: %v", w.phases[n-1].Err)
		}
		w.mu.Unlock()
		if done {
			return
		}
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.Fatalf("never %s: %d pictures, %d flashes, %+v, speaker %+v", what, w.frames, len(w.flashes), w.phases[max(0, len(w.phases)-3):], w.speaker)
}

// flashed waits for the n-th flash, and until half a second after it, when
// neither the picture nor the sound has anything under way.
func (w *watcher) flashed(n int) {
	w.Helper()
	w.wait(fmt.Sprintf("%d flashes", n), func() bool { return len(w.flashes) >= n && time.Since(w.flashes[n-1].at) > 500*time.Millisecond })
}

func (w *watcher) phase() hls.Phase { return w.phases[len(w.phases)-1].Phase }

type beep struct {
	at     time.Time
	length time.Duration
	loud   bool // as in every other second
}

// beeps finds the sound in what the device has played.
func (w *watcher) beeps() (out []beep) {
	w.dev.mu.Lock()
	defer w.dev.mu.Unlock()
	var last time.Time
	for _, s := range w.dev.samples {
		if max(s.left, -s.left) < 0.1 {
			continue
		}
		if len(out) == 0 || s.when.Sub(last) > 200*time.Millisecond {
			out = append(out, beep{at: s.when})
		}
		last = s.when
		b := &out[len(out)-1]
		b.length, b.loud = last.Sub(b.at), b.loud || max(s.left, -s.left) > 0.37
	}
	return out
}

// together checks each flash from the from-th on against the beep nearest to
// where it should be, which has to be that second's, and wants no other beeps.
// It may be a little farther off for three seconds from each of the flashes
// news on (counted from 0), where something began anew.
func (w *watcher) together(from int, news ...int) {
	w.Helper()
	time.Sleep(400 * time.Millisecond) // the last beep has still to come
	beeps := w.beeps()
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(beeps) != len(w.flashes)-from {
		w.Errorf("%d beeps for %d flashes", len(beeps), len(w.flashes)-from)
	}
	var errs []string
	for i, f := range w.flashes[from:] {
		due := f.at.Add(sound.DefaultDelay)
		best, loud := time.Hour, false
		for _, b := range beeps {
			if d := b.at.Sub(due); d.Abs() < best.Abs() {
				best, loud = d, b.loud
			}
		}
		if loud != f.bright {
			w.Errorf("flash %d has the beep of another second", from+i+1)
		}
		limit := 50 * time.Millisecond
		for _, n := range append(news, from) {
			if from+i >= n && f.at.Sub(w.flashes[n].at) < 2900*time.Millisecond {
				limit = 80 * time.Millisecond
			}
		}
		errs = append(errs, fmt.Sprintf("%+.0f", float64(best)/1e6))
		if best.Abs() > limit {
			w.Errorf("flash %d: its beep is %v off, more than %v", from+i+1, best, limit)
		}
	}
	w.Logf("%d flashes, %d beeps; off by %s ms; speaker %+v", len(w.flashes), len(beeps), strings.Join(errs, " "), w.speaker)
}

func TestFlashAndBeep(t *testing.T) {
	for name, clip := range map[string]hlstest.Clip{
		"ts":                      {Format: "ts", Seconds: 10},
		"fmp4":                    {Format: "fmp4", Seconds: 10},
		"sound that starts later": {Format: "ts", Seconds: 8, SoundFrom: 3 * time.Second},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := watch(t, hlstest.FlashBeep(t, clip).Server())
			w.wait("the end", func() bool { return len(w.phases) > 0 && w.phase() == hls.Ended })
			silent := int(clip.SoundFrom / time.Second)
			w.together(silent)
			w.mu.Lock()
			defer w.mu.Unlock()
			if n := len(w.beeps()); len(w.flashes) != clip.Seconds || n != clip.Seconds-silent {
				t.Errorf("%d flashes and %d beeps in %d s", len(w.flashes), n, clip.Seconds)
			}
			if w.speaker.Gaps != 0 {
				t.Errorf("%+v", w.speaker)
			}
		})
	}
}

func TestFlashAndBeepAfterAPause(t *testing.T) {
	t.Parallel()
	w := watch(t, hlstest.FlashBeep(t, hlstest.Clip{Format: "ts", Seconds: 9}).Server())
	w.flashed(3)
	w.session.Pause(true)
	w.wait("paused", func() bool { return w.phase() == hls.Paused })
	time.Sleep(1300 * time.Millisecond)
	if n := len(w.beeps()); n != 3 {
		t.Errorf("%d beeps while it pauses after the third", n)
	}
	w.session.Pause(false)
	w.flashed(9)
	w.together(0, 3)
}

func TestFlashAndBeepAfterWaitingForData(t *testing.T) {
	t.Parallel()
	srv := hlstest.FlashBeep(t, hlstest.Clip{Format: "ts", Seconds: 9}).Server()
	release := make(chan struct{})
	media := srv.Media
	srv.Media = func(v string, seq uint64) []byte {
		if seq == 3 {
			<-release
		}
		return media(v, seq)
	}
	w := watch(t, srv)
	w.wait("out of data", func() bool { return len(w.flashes) >= 3 && w.phase() == hls.Buffering })
	time.Sleep(1300 * time.Millisecond)
	close(release)
	w.flashed(9)
	w.together(0, 3)
}

func TestFlashAndBeepAfterANewQuality(t *testing.T) {
	t.Parallel()
	// Each beep ends 20 ms before its segment does, so the last one of the old
	// stream is still to come when the new stream begins.
	srv := hlstest.FlashBeep(t, hlstest.Clip{Format: "ts", Seconds: 40, At: 880 * time.Millisecond}).Server()
	srv.Live, srv.Window = true, 6
	srv.Variants = []hlstest.Variant{
		{Name: "90", Bandwidth: 100_000, Width: 160, Height: 90, Codecs: "avc1.4d401e,mp4a.40.2"},
		{Name: "180", Bandwidth: 200_000, Width: 320, Height: 180, Codecs: "avc1.4d401e,mp4a.40.2"},
	}
	w := watch(t, srv)
	w.flashed(1)
	w.height.Store(180)
	next := 0
	w.wait("a new stream", func() bool {
		for i, f := range w.flashes {
			if f.gen != w.flashes[0].gen {
				next = i
				return true
			}
		}
		return false
	})
	w.flashed(next + 5)
	w.together(0, next)
	for i, b := range w.beeps() {
		if b.length < 90*time.Millisecond || b.length > 120*time.Millisecond {
			t.Errorf("beep %d lasts %v; the new stream begins with the %d.", i+1, b.length, next+1)
		}
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if n, want := len(w.beeps()), len(w.flashes); n != want {
		t.Errorf("%d beeps, %d flashes", n, want)
	}
}

func TestFlashAndBeepAfterEnd(t *testing.T) {
	t.Parallel()
	srv := hlstest.FlashBeep(t, hlstest.Clip{Format: "ts", Seconds: 40}).Server()
	srv.Live, srv.Window = true, 6
	w := watch(t, srv)
	w.flashed(2)
	w.session.Pause(true)
	time.Sleep(3 * time.Second) // the live edge moves on
	w.mu.Lock()
	n, gen := len(w.flashes), w.flashes[0].gen
	w.mu.Unlock()
	w.session.Live()
	w.wait("the live edge", func() bool { return len(w.flashes) > n && w.flashes[n].gen != gen })
	w.flashed(n + 5)
	w.together(0, n)
}

func TestFlashAndBeepWraps(t *testing.T) {
	t.Parallel()
	const wrap = time.Duration(1<<33) * time.Second / 90000
	w := watch(t, hlstest.FlashBeep(t, hlstest.Clip{Format: "ts", Seconds: 9, TimesFrom: wrap - 4*time.Second}).Server())
	w.flashed(9)
	w.together(0)
}

func TestFlashAndBeepBusyBrowser(t *testing.T) {
	t.Parallel()
	w := watch(t, hlstest.FlashBeep(t, hlstest.Clip{Format: "ts", Seconds: 8}).Server())
	w.flashed(3)
	time.Sleep(100 * time.Millisecond)
	w.busy.Store(true)
	w.flashed(8)
	w.together(0)
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.busy.Load() || w.speaker.Gaps != 0 || len(w.beeps()) != 8 {
		t.Errorf("busy %v, %+v, %d beeps", w.busy.Load(), w.speaker, len(w.beeps()))
	}
}

func TestSilentStreams(t *testing.T) {
	for name, c := range map[string]struct {
		clip   hlstest.Clip
		spoil  bool
		reason string
	}{
		"no track":      {hlstest.Clip{Format: "ts", Seconds: 4, NoSound: true}, false, ""},
		"unknown codec": {hlstest.Clip{Format: "fmp4", Seconds: 4}, true, "there is no decoder for this sound"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			clip := hlstest.FlashBeep(t, c.clip)
			if c.spoil {
				for _, name := range []string{"mp4a", "esds"} { // both name the codec
					if !bytes.Contains(clip.Init, []byte(name)) {
						t.Fatalf("no %s to change", name)
					}
					clip.Init = bytes.Replace(clip.Init, []byte(name), []byte("zzzz"), 1)
				}
			}
			w := watch(t, clip.Server())
			w.wait("the end", func() bool { return len(w.phases) > 0 && w.phase() == hls.Ended })
			w.mu.Lock()
			defer w.mu.Unlock()
			t.Logf("%d pictures of 100, %d flashes, sound %+v", w.frames, len(w.flashes), w.audio)
			if w.frames < 50 || len(w.flashes) != 4 {
				t.Errorf("%d pictures, %d flashes", w.frames, len(w.flashes))
			}
			if w.audio.Gen == 0 || w.audio.Channels != 0 || w.audio.Reason != c.reason {
				t.Errorf("%+v", w.audio)
			}
			if w.dev.starts != 0 {
				t.Error("the device was opened")
			}
		})
	}
}
