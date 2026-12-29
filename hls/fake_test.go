// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

package hls

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"nimbleterminal.dev/ntbrowser/internal/hlstest"
)

const origin = "https://live.test"

// rig is a whole player on a fake clock: a server, a network with latency, and
// a helper that takes a second of stream time to play a second of media.
type rig struct {
	t   *testing.T
	srv *hlstest.Server
	s   *Session

	latency time.Duration          // of every request
	speed   int                    // network speed in bytes per second; 0 is instant
	partial func(path string) bool // the connection breaks halfway
	silent  func(path string) bool // the server takes the request and never answers
	refuse  func(path string) error
	delay   func(path string) time.Duration // more latency
	rewrite func(path, body string) string
	first   time.Duration                // the position a stream's first picture reports
	report  func(n int, st *Status) bool // changes or drops report n of a stream that has media
	height  int
	limit   int64

	mu                sync.Mutex
	inFlight, most    int
	asked             []Request
	streams           []*fakeStream
	paused            bool
	states            []State
	openErr, writeErr error
	mute              bool // never says that a stream has ended
	quit              bool // says so in the middle of one
	ran               chan error
	cancel            context.CancelFunc
}

// segmentSize is small, and larger than its label.
const segmentSize = 1000

func liveServer() *hlstest.Server {
	return &hlstest.Server{Target: 2 * time.Second, Length: 2 * time.Second, Window: 6, Live: true, Media: labelled(2*time.Second, segmentSize)}
}

// labelled ends each segment with what it is, so that a stream which has read
// the label has had every byte before it.
func labelled(length time.Duration, size int) func(string, uint64) []byte {
	return func(variant string, seq uint64) []byte {
		label := fmt.Sprintf("[%s %d %d]", variant, seq, length.Milliseconds())
		return []byte(strings.Repeat(".", size-len(label)) + label)
	}
}

var label = regexp.MustCompile(`\[(\S+) (\d+) (\d+)\]`)

// run plays srv in a bubble and calls body. The bubble fails the test if any
// goroutine outlives the session.
func run(t *testing.T, srv *hlstest.Server, setup func(*rig), body func(*rig)) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) {
		r := &rig{t: t, srv: srv, latency: 50 * time.Millisecond, height: 360, limit: 16 << 20, ran: make(chan error, 1)}
		if setup != nil {
			setup(r)
		}
		ctx, cancel := context.WithCancel(t.Context())
		r.cancel = cancel
		first, err := r.fetch(ctx, Request{URL: origin + "/live.m3u8"})
		if err != nil {
			t.Fatal(err)
		}
		if r.s, err = New(Config{Fetch: r.fetch, Open: r.open, Play: r.play, Notify: r.notify, Height: func() int { return r.height }, SegmentLimit: r.limit}, first); err != nil {
			t.Fatal(err)
		}
		go r.helper(ctx)
		go func() { r.ran <- r.s.Run(ctx) }()
		body(r)
		cancel()
		synctest.Wait()
		if len(r.ran) == 0 {
			t.Error("Run did not return after its context ended")
		}
	})
}

func (r *rig) fetch(ctx context.Context, q Request) (Response, error) {
	r.mu.Lock()
	r.inFlight++
	r.most = max(r.most, r.inFlight)
	r.asked = append(r.asked, q)
	r.mu.Unlock()
	defer func() { r.mu.Lock(); r.inFlight--; r.mu.Unlock() }()
	path := strings.TrimPrefix(q.URL, origin)
	if r.refuse != nil {
		if err := r.refuse(path); err != nil {
			return Response{}, err
		}
	}
	w := httptest.NewRecorder()
	latency := r.latency
	if r.delay != nil {
		latency += r.delay(path)
	}
	if q.Total > 0 { // as netpolicy does
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, q.Total)
		defer cancel()
	}
	if r.silent != nil && r.silent(path) {
		return Response{}, cmp.Or(sleep(ctx, headerTimeout), errors.New("no answer"))
	}
	if err := sleep(ctx, latency); err != nil {
		return Response{}, err
	}
	r.srv.ServeHTTP(w, httptest.NewRequest(http.MethodGet, q.URL, nil))
	body := w.Body.Bytes()
	if r.rewrite != nil {
		body = []byte(r.rewrite(path, string(body)))
	}
	r.mu.Lock()
	speed := r.speed
	r.mu.Unlock()
	if speed > 0 {
		if err := sleep(ctx, time.Duration(len(body))*time.Second/time.Duration(speed)); err != nil {
			return Response{}, err
		}
	}
	if w.Code != http.StatusOK {
		return Response{}, fmt.Errorf("status %d", w.Code)
	}
	if q.Range != (Range{}) {
		body = body[q.Range.Offset:][:q.Range.Length]
	}
	if q.Limit > 0 && int64(len(body)) > q.Limit {
		return Response{}, errors.New("too large")
	}
	if r.partial != nil && r.partial(path) {
		return Response{URL: q.URL, Body: body[:len(body)/2]}, errors.New("connection reset")
	}
	return Response{URL: q.URL, Body: body}, nil
}

// headerTimeout is how long the browser waits for an answer to begin.
const headerTimeout = 15 * time.Second

func (r *rig) setSpeed(bitsPerSecond int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.speed = bitsPerSecond / 8
}

func sleep(ctx context.Context, d time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}

func (r *rig) notify(s State) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.states = append(r.states, s)
}

func (r *rig) state() State {
	synctest.Wait()
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.states) == 0 {
		return State{}
	}
	return r.states[len(r.states)-1]
}

// until runs the clock until the session is in a phase, for at most limit.
func (r *rig) until(p Phase, limit time.Duration) time.Duration {
	r.t.Helper()
	began := time.Now()
	for r.state().Phase != p {
		if time.Since(began) > limit {
			r.t.Fatalf("still %v after %v, want %v: %+v", r.state().Phase, limit, p, r.state())
		}
		time.Sleep(50 * time.Millisecond)
	}
	return time.Since(began)
}

func (r *rig) sawPhase(p Phase) bool {
	synctest.Wait()
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.ContainsFunc(r.states, func(s State) bool { return s.Phase == p })
}

// helperBuffer is how much media the helper takes before it stops reading.
const helperBuffer = 30 * time.Second

// fakeStream is one byte stream inside the helper.
type fakeStream struct {
	r        *rig
	tail     string // bytes after the last label
	labels   []string
	media    time.Duration // received
	played   time.Duration
	ended    bool
	replaced bool
	early    bool // replaced before it had been played to its end
	opened   time.Time
	reports  int
	pieces   []string // what came before each label, without the padding
}

func (r *rig) open() (Stream, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.openErr != nil {
		return nil, r.openErr
	}
	if n := len(r.streams); n > 0 {
		old := r.streams[n-1]
		old.replaced, old.early = true, !old.ended || old.played < old.media
	}
	r.paused = true
	st := &fakeStream{r: r, opened: time.Now()}
	r.streams = append(r.streams, st)
	return st, nil
}

func (r *rig) play(on bool) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.paused = !on
	return nil
}

func (f *fakeStream) Write(ctx context.Context, p []byte) (int, error) {
	for {
		f.r.mu.Lock()
		err, full := f.r.writeErr, f.media-f.played >= helperBuffer
		if f.replaced || f.ended {
			err = errors.New("stream closed")
		}
		if err != nil || !full {
			break
		}
		f.r.mu.Unlock()
		if err := sleep(ctx, 100*time.Millisecond); err != nil {
			return 0, err
		}
	}
	defer f.r.mu.Unlock()
	if f.r.writeErr != nil {
		return 0, f.r.writeErr
	}
	if f.replaced || f.ended {
		return 0, errors.New("stream closed")
	}
	f.tail += string(p)
	for {
		m := label.FindStringSubmatchIndex(f.tail)
		if m == nil {
			return len(p), nil
		}
		ms, _ := strconv.Atoi(f.tail[m[6]:m[7]])
		f.pieces = append(f.pieces, strings.Trim(f.tail[:m[0]], "."))
		f.labels = append(f.labels, f.tail[m[2]:m[5]])
		f.media += time.Duration(ms) * time.Millisecond
		f.tail = f.tail[m[1]:]
	}
}

func (f *fakeStream) End() error {
	f.r.mu.Lock()
	defer f.r.mu.Unlock()
	f.ended = true
	return nil
}

// helper plays the newest stream and reports on it ten times a second.
func (r *rig) helper(ctx context.Context) {
	const tick = 100 * time.Millisecond
	for sleep(ctx, tick) == nil {
		r.mu.Lock()
		if len(r.streams) == 0 {
			r.mu.Unlock()
			continue
		}
		f := r.streams[len(r.streams)-1]
		starved := f.played >= f.media
		if !r.paused && !starved {
			f.played = min(f.played+tick, f.media)
		}
		st := Status{Stream: f, Position: r.first + f.played, Loading: f.media == 0, Buffering: starved && !f.ended, Ended: starved && f.ended && !r.mute || r.quit}
		r.quit = false
		said := true
		if r.report != nil && !st.Loading {
			said = r.report(f.reports, &st)
			f.reports++
		}
		r.mu.Unlock()
		if said {
			r.s.Status(st)
		}
	}
}

// seqs is what one stream was given, by sequence number.
func (r *rig) seqs(stream int) []uint64 {
	r.t.Helper()
	synctest.Wait()
	r.mu.Lock()
	defer r.mu.Unlock()
	if stream >= len(r.streams) {
		r.t.Fatalf("there are only %d streams", len(r.streams))
	}
	var out []uint64
	for _, l := range r.streams[stream].labels {
		_, seq, _ := strings.Cut(l, " ")
		n, _ := strconv.ParseUint(seq, 10, 64)
		out = append(out, n)
	}
	return out
}

func (r *rig) count() int {
	synctest.Wait()
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.streams)
}

// from is n consecutive sequence numbers.
func from(first uint64, n int) []uint64 {
	out := make([]uint64, n)
	for i := range out {
		out[i] = first + uint64(i)
	}
	return out
}
