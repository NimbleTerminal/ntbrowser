// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

package hls

import (
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"nimbleterminal.dev/ntbrowser/internal/hlstest"
)

func recording(count int, each time.Duration) *hlstest.Server {
	return &hlstest.Server{Target: each, Length: each, Count: count, Media: labelled(each, segmentSize)}
}

func TestRecording(t *testing.T) {
	srv := recording(20, 2*time.Second)
	run(t, srv, nil, func(r *rig) {
		r.until(Playing, time.Second)
		if got := r.state(); got.Live || got.Duration != 40*time.Second {
			t.Errorf("%+v", got)
		}
		time.Sleep(10 * time.Second)
		if got := r.state(); got.Position < 9*time.Second || got.Position > 10*time.Second {
			t.Errorf("after 10 s: %+v", got)
		}
		r.until(Ended, 32*time.Second)
		if got := r.state(); got.Position != 40*time.Second {
			t.Errorf("at the end: %+v", got)
		}
		if got := r.seqs(0); r.count() != 1 || !reflect.DeepEqual(got, from(0, 20)) {
			t.Errorf("%d streams, %v", r.count(), got)
		}
		if n := len(srv.Requests("/live.m3u8")); n != 1 {
			t.Errorf("%d playlist requests for a recording", n)
		}
	})
}

// A recording has every segment ready, so only the limit holds the host back.
func TestRecordingHoldsAtMostTwoSegments(t *testing.T) {
	srv := recording(200, 2*time.Second)
	run(t, srv, nil, func(r *rig) {
		r.until(Playing, time.Second)
		r.s.Pause(true)
		time.Sleep(time.Minute)
		if got, has := len(srv.Requests("/s/")), len(r.seqs(0)); has < 15 || got != has+2 {
			t.Errorf("%d segments asked for while paused, %d with the helper", got, has)
		}
	})
}

func TestRecordingFailsWithItsSegment(t *testing.T) {
	srv := recording(20, 2*time.Second)
	srv.Answer = failing(func(p string) bool { return p == "/s/only/3.ts" })
	run(t, srv, nil, func(r *rig) {
		r.until(Failed, 10*time.Second)
		if n := len(srv.Requests("/s/only/3.ts")); n != 4 {
			t.Errorf("%d tries", n)
		}
		if got := r.state(); got.Err == nil || !strings.Contains(got.Err.Error(), "403") {
			t.Errorf("%+v", got)
		}
	})
}

// While there is something left to show, a recording waits for the network.
func TestRecordingOutlastsAnOutage(t *testing.T) {
	for name, srv := range map[string]*hlstest.Server{"one quality": recording(60, 2*time.Second), "several": ladder(recording(60, 2*time.Second))} {
		for _, long := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, long %v", name, long), func(t *testing.T) {
				var dead atomic.Bool
				srv.Answer = failing(func(string) bool { return dead.Load() })
				run(t, srv, nil, func(r *rig) {
					r.until(Playing, time.Second)
					time.Sleep(10 * time.Second)
					dead.Store(true)
					if long {
						if took := r.until(Failed, time.Minute); took < 29*time.Second {
							t.Errorf("gave up after %v with 30 s buffered", took)
						}
						if got := r.state(); got.Position < 40*time.Second {
							t.Errorf("not everything was shown: %+v", got)
						}
						return
					}
					time.Sleep(20 * time.Second)
					dead.Store(false)
					time.Sleep(30 * time.Second)
					if got := r.all(); r.count() != 1 || !reflect.DeepEqual(got, from(0, len(got))) || r.sawPhase(Buffering) || r.sawPhase(Failed) {
						t.Errorf("%d streams, %v, %+v", r.count(), got, r.state())
					}
				})
			})
		}
	}
}

func tagAt(at uint64, tag string) func(string, uint64) string {
	return func(_ string, seq uint64) string {
		if seq == at {
			return tag
		}
		return ""
	}
}

// A discontinuity needs a new stream. The old one is played to its end first,
// and the wait is used to fetch.
func TestDrainAtADiscontinuity(t *testing.T) {
	for name, srv := range map[string]*hlstest.Server{"recording": recording(20, 2*time.Second), "live": liveServer(), "live, counted": liveServer()} {
		t.Run(name, func(t *testing.T) {
			srv.Discs = name == "live, counted"
			srv.Tags = tagAt(8, "#EXT-X-DISCONTINUITY\n")
			run(t, srv, nil, func(r *rig) {
				time.Sleep(24 * time.Second)
				if r.count() != 2 {
					t.Fatalf("%d streams", r.count())
				}
				before, after := r.seqs(0), r.seqs(1)
				if before[len(before)-1] != 7 || after[0] != 8 || !reflect.DeepEqual(append(before, after...), from(before[0], len(before)+len(after))) {
					t.Errorf("%v, then %v", before, after)
				}
				r.mu.Lock()
				defer r.mu.Unlock()
				if r.streams[0].early {
					t.Error("the old stream was cut off")
				}
				if name == "recording" {
					asked := srv.Requests("/s/only/9.ts")
					if len(asked) != 1 || asked[0].At.After(r.streams[1].opened) {
						t.Errorf("the wait was not used to fetch: %v, opened %v", asked, r.streams[1].opened)
					}
				}
				if r.most > 2 {
					t.Errorf("%d requests at once", r.most)
				}
			})
		})
	}
}

func TestDrainWhenTheDiscontinuityWasSkipped(t *testing.T) {
	srv := liveServer()
	srv.Window = 12
	srv.Tags = tagAt(14, "#EXT-X-DISCONTINUITY\n")
	srv.Answer = failing(func(p string) bool { return p == "/s/only/14.ts" })
	run(t, srv, nil, func(r *rig) {
		time.Sleep(40 * time.Second)
		if r.count() != 2 || r.seqs(0)[len(r.seqs(0))-1] != 13 || r.seqs(1)[0] != 15 {
			t.Errorf("%d streams, %v", r.count(), r.seqs(0))
		}
	})
}

// If the helper never says that it is done, playback goes on anyway.
func TestDrainThatNeverEnds(t *testing.T) {
	srv := recording(20, 2*time.Second)
	srv.Tags = tagAt(3, "#EXT-X-DISCONTINUITY\n")
	run(t, srv, func(r *rig) { r.mute = true }, func(r *rig) {
		time.Sleep(6 * time.Second)
		r.s.Pause(true)
		time.Sleep(time.Minute)
		if r.count() != 1 {
			t.Error("a pause was taken for the end")
		}
		r.s.Pause(false)
		time.Sleep(50 * time.Millisecond)
		if r.count() != 1 {
			t.Error("the pause counted as waiting")
		}
		time.Sleep(12 * time.Second)
		if r.count() != 2 || r.seqs(1)[0] != 3 {
			t.Errorf("%d streams", r.count())
		}
	})
}

// A decoder that stops in the middle is given a new stream, not silence.
func TestHelperEndsEarly(t *testing.T) {
	run(t, recording(40, 2*time.Second), nil, func(r *rig) {
		r.until(Playing, time.Second)
		time.Sleep(5 * time.Second)
		had := r.seqs(0)
		r.mu.Lock()
		r.quit = true
		r.mu.Unlock()
		time.Sleep(2 * time.Second)
		if r.count() != 2 {
			t.Fatalf("%d streams", r.count())
		}
		if got := r.seqs(1); got[0] <= had[len(had)-1] || got[0] > had[len(had)-1]+2 {
			t.Errorf("%v, then %v", had, got)
		}
		r.until(Playing, time.Second)
	})
}

func initSegments(srv *hlstest.Server, bodies map[string]string) {
	srv.Answer = func(w http.ResponseWriter, r *http.Request) bool {
		body, ok := bodies[r.URL.Path]
		fmt.Fprint(w, body)
		return ok
	}
}

// fMP4: a stream begins with its init segment, and another one needs another
// stream.
func TestInitSegments(t *testing.T) {
	srv := recording(12, 2*time.Second)
	srv.Head = "#EXT-X-MAP:URI=\"/a.mp4\"\n"
	srv.Tags = func(_ string, seq uint64) string {
		switch seq {
		case 3:
			return "#EXT-X-MAP:URI=\"/a.mp4\"\n" // said again: nothing changes
		case 6:
			return "#EXT-X-MAP:URI=\"/b.mp4\"\n"
		}
		return ""
	}
	initSegments(srv, map[string]string{"/a.mp4": "INIT-A", "/b.mp4": "INIT-B"})
	run(t, srv, nil, func(r *rig) {
		r.until(Ended, 30*time.Second)
		if r.count() != 2 || !reflect.DeepEqual(r.seqs(0), from(0, 6)) || !reflect.DeepEqual(r.seqs(1), from(6, 6)) {
			t.Fatalf("%d streams, %v", r.count(), r.seqs(0))
		}
		r.mu.Lock()
		defer r.mu.Unlock()
		for i, want := range []string{"INIT-A", "INIT-B"} {
			got := r.streams[i].pieces
			if got[0] != want || strings.Join(got[1:], "") != "" {
				t.Errorf("stream %d: %q", i, got)
			}
		}
		for _, q := range r.asked { // the two together stay within a segment's limit
			if strings.Contains(q.URL, "/s/") && q.Limit != r.limit-6 {
				t.Errorf("%+v", q)
			}
		}
		if n := len(srv.Requests("/a.mp4")) + len(srv.Requests("/b.mp4")); n != 2 {
			t.Errorf("init segments fetched %d times", n)
		}
	})
}

// A step back into a stream that is gone needs the init segment again.
func TestInitSegmentAfterAStep(t *testing.T) {
	srv := recording(12, 2*time.Second)
	srv.Head = "#EXT-X-MAP:URI=\"/a.mp4\"\n"
	initSegments(srv, map[string]string{"/a.mp4": "INIT-A"})
	run(t, srv, nil, func(r *rig) {
		time.Sleep(12 * time.Second)
		r.s.Step(-5 * time.Second)
		time.Sleep(time.Second)
		r.mu.Lock()
		defer r.mu.Unlock()
		if len(r.streams) != 2 || r.streams[1].pieces[0] != "INIT-A" {
			t.Errorf("%d streams", len(r.streams))
		}
	})
}

func TestByteRanges(t *testing.T) {
	each := labelled(2*time.Second, 100)
	file := "INIT-A"
	for i := range uint64(6) {
		file += string(each("only", i))
	}
	srv := recording(6, 2*time.Second)
	srv.Head = "#EXT-X-MAP:URI=\"/all.mp4\",BYTERANGE=\"6@0\"\n"
	srv.Address = func(string, uint64) string { return "/all.mp4" }
	srv.Tags = func(_ string, seq uint64) string {
		if seq == 0 {
			return "#EXT-X-BYTERANGE:100@6\n"
		}
		return "#EXT-X-BYTERANGE:100\n"
	}
	initSegments(srv, map[string]string{"/all.mp4": file})
	run(t, srv, nil, func(r *rig) {
		r.until(Ended, 20*time.Second)
		if got := r.seqs(0); !reflect.DeepEqual(got, from(0, 6)) || r.streams[0].pieces[0] != "INIT-A" {
			t.Errorf("%v, %q", got, r.streams[0].pieces)
		}
	})
}

// The helper's own clock starts anywhere; the reader sees the playlist's.
func TestPositionAcrossRestarts(t *testing.T) {
	for _, first := range []time.Duration{0, 2070 * time.Millisecond} {
		t.Run(first.String(), func(t *testing.T) {
			srv := recording(30, 2*time.Second)
			srv.Tags = tagAt(5, "#EXT-X-DISCONTINUITY\n")
			run(t, srv, func(r *rig) { r.first = first }, func(r *rig) {
				near := func(when string, want time.Duration) {
					t.Helper()
					if got := r.state().Position; got < want-time.Second || got > want {
						t.Errorf("%s: at %v, want about %v", when, got, want)
					}
				}
				r.until(Playing, time.Second)
				near("at the start", 0)
				time.Sleep(4 * time.Second)
				near("after 4 s", 4*time.Second)
				time.Sleep(10 * time.Second)
				near("after the discontinuity", 14*time.Second)
				r.s.Step(21 * time.Second)
				near("on the key", 34*time.Second)
				if got := r.state(); got.Phase != Buffering {
					t.Errorf("before the picture: %+v", got)
				}
				r.until(Playing, time.Second)
				near("at the new picture", 34*time.Second)
				time.Sleep(4 * time.Second)
				near("4 s later", 38*time.Second)
			})
		})
	}
}

func TestStepTo(t *testing.T) {
	list := func(each time.Duration, n int, gaps ...int) []Segment {
		out := make([]Segment, n)
		for i := range out {
			out[i] = Segment{Start: time.Duration(i) * each, Duration: each, Gap: slices.Contains(gaps, i)}
		}
		return out
	}
	for _, each := range []time.Duration{500 * time.Millisecond, 2 * time.Second, 10 * time.Second} {
		segs := list(each, 12)
		end := segs[11].Start + each
		for pos := time.Duration(0); pos <= end; pos += 250 * time.Millisecond {
			i, ok := stepTo(segs, pos, 5*time.Second)
			if want := pos < segs[11].Start; ok != want {
				t.Errorf("%v segments, forward from %v: %v", each, pos, ok)
			}
			if ok && (segs[i].Start <= pos || segs[i].Start > max(pos+5*time.Second, segs[slices.IndexFunc(segs, func(s Segment) bool { return s.Start > pos })].Start)) {
				t.Errorf("%v segments, forward from %v: to %v", each, pos, segs[i].Start)
			}
			i, ok = stepTo(segs, pos, -5*time.Second)
			if want := pos > 0; ok != want {
				t.Errorf("%v segments, back from %v: %v", each, pos, ok)
			}
			if ok && (segs[i].Start >= pos || segs[i].Start+each < max(pos-5*time.Second, 0)) {
				t.Errorf("%v segments, back from %v: to %v", each, pos, segs[i].Start)
			}
		}
	}
	segs := list(2*time.Second, 12, 0, 4, 5, 6, 7, 11)
	for _, c := range []struct {
		pos, d time.Duration
		want   int
		ok     bool
	}{
		{17 * time.Second, -5 * time.Second, 3, true}, // over the gap, not into it
		{7 * time.Second, 5 * time.Second, 8, true},
		{3 * time.Second, -5 * time.Second, 1, true},
		{2 * time.Second, -5 * time.Second, 0, false}, // nothing but a gap before it
		{21 * time.Second, 5 * time.Second, 0, false},
	} {
		if i, ok := stepTo(segs, c.pos, c.d); ok != c.ok || (ok && i != c.want) {
			t.Errorf("from %v by %v: %d %v, want %d %v", c.pos, c.d, i, ok, c.want, c.ok)
		}
	}
	if _, ok := stepTo(nil, 0, time.Second); ok {
		t.Error("stepped into nothing")
	}
}

// The helper can say 0 for a position that it does not know yet. In MP4 the next
// one is the time in the recording, which must not count as time played.
func TestPositionNotKnownAtFirst(t *testing.T) {
	for _, first := range []time.Duration{2 * time.Second, time.Hour} {
		for _, zeros := range []int{1, 3} {
			t.Run(fmt.Sprintf("%v, %d", first, zeros), func(t *testing.T) {
				run(t, recording(30, 2*time.Second), func(r *rig) {
					r.first = first
					r.report = func(n int, st *Status) bool {
						if n < zeros {
							st.Position = 0
						}
						return true
					}
				}, func(r *rig) {
					near := func(when string, want, played time.Duration) {
						t.Helper()
						if got := r.state(); !about(got.Position, want) || !about(got.Played, played) {
							t.Errorf("%s: %+v, want about %v and %v played", when, got, want, played)
						}
					}
					r.until(Playing, time.Second)
					time.Sleep(4 * time.Second)
					near("after 4 s", 4*time.Second, 4*time.Second)
					r.s.Seek(20 * time.Second)
					time.Sleep(4 * time.Second)
					near("4 s after a seek", 24*time.Second, 8*time.Second)
					r.s.Pause(true)
					r.s.Seek(40 * time.Second)
					time.Sleep(4 * time.Second)
					near("paused", 40*time.Second, 8*time.Second)
					r.s.Pause(false)
					time.Sleep(4 * time.Second)
					near("4 s after the pause", 44*time.Second, 12*time.Second)
				})
			})
		}
	}
}

// A stream that does begin at 0 has played for as long as its next report says,
// however late that comes.
func TestPositionReportedLate(t *testing.T) {
	run(t, recording(30, 2*time.Second), func(r *rig) {
		r.report = func(n int, st *Status) bool {
			if n == 0 {
				st.Position = 0
			}
			return n == 0 || n > 30
		}
	}, func(r *rig) {
		time.Sleep(5 * time.Second)
		if got := r.state(); !about(got.Position, 5*time.Second) || !about(got.Played, 5*time.Second) {
			t.Errorf("after 5 s: %+v", got)
		}
	})
}

func TestStep(t *testing.T) {
	run(t, recording(30, 10*time.Second), nil, func(r *rig) {
		time.Sleep(25 * time.Second)
		r.s.Step(5 * time.Second)
		r.until(Playing, time.Second)
		if got := r.seqs(1); got[0] != 3 {
			t.Errorf("forward from 25 s: %v", got)
		}
		r.mu.Lock()
		if !r.streams[0].early {
			t.Error("a step waited for the old stream to end")
		}
		r.mu.Unlock()
		time.Sleep(time.Second)
		r.s.Step(-5 * time.Second)
		r.until(Playing, time.Second)
		if got := r.seqs(2); got[0] != 2 {
			t.Errorf("back from 31 s: %v", got)
		}
	})
}

// A held key moves on with every press, but does not make a stream for each.
func TestStepRepeats(t *testing.T) {
	run(t, recording(100, 10*time.Second), func(r *rig) { r.latency = 10 * time.Millisecond }, func(r *rig) {
		r.until(Playing, time.Second)
		for range 30 { // a key repeating for a second
			r.s.Step(5 * time.Second)
			time.Sleep(33 * time.Millisecond)
		}
		r.until(Playing, time.Second)
		if got := r.seqs(r.count() - 1); got[0] != 30 {
			t.Errorf("30 presses came to %v", got)
		}
		if r.count() > 6 {
			t.Errorf("%d streams in a second", r.count())
		}
		r.mu.Lock()
		defer r.mu.Unlock()
		if r.most > 2 {
			t.Errorf("%d requests at once", r.most)
		}
	})
}

// The step must not wait for a slow request that it made pointless.
func TestStepCancelsTheOldRequest(t *testing.T) {
	run(t, recording(100, 10*time.Second), func(r *rig) {
		r.delay = func(path string) time.Duration {
			if path == "/s/only/2.ts" {
				return time.Hour
			}
			return 0
		}
	}, func(r *rig) {
		r.until(Playing, time.Second)
		time.Sleep(time.Second)
		for range 4 {
			r.s.Step(5 * time.Second)
		}
		time.Sleep(time.Second)
		if r.count() != 2 || r.seqs(1)[0] != 4 {
			t.Errorf("%d streams", r.count())
		}
	})
}

// Stepping away from a segment on its last try leaves its failure behind, too.
func TestStepAwayFromAFailure(t *testing.T) {
	srv := recording(30, 10*time.Second)
	srv.Answer = failing(func(p string) bool { return p == "/s/only/2.ts" })
	run(t, srv, func(r *rig) { r.latency = 300 * time.Millisecond }, func(r *rig) {
		tries := func() (n int) {
			r.mu.Lock()
			defer r.mu.Unlock()
			for _, q := range r.asked {
				if q.URL == origin+"/s/only/2.ts" {
					n++
				}
			}
			return n
		}
		for tries() < 4 {
			time.Sleep(20 * time.Millisecond)
		}
		for range 4 {
			r.s.Step(5 * time.Second)
		}
		time.Sleep(3 * time.Second)
		if got := r.state(); got.Phase != Playing || r.seqs(1)[0] != 4 {
			t.Errorf("%+v", got)
		}
	})
}

func TestStepWhilePaused(t *testing.T) {
	run(t, recording(30, 2*time.Second), nil, func(r *rig) {
		r.until(Playing, time.Second)
		r.s.Pause(true)
		r.s.Step(20 * time.Second)
		time.Sleep(5 * time.Second)
		r.mu.Lock()
		if len(r.streams) != 2 || r.streams[1].played != 0 || !r.paused {
			t.Errorf("%d streams, paused %v", len(r.streams), r.paused)
		}
		r.mu.Unlock()
		if got := r.state(); got.Phase != Paused || got.Position != 20*time.Second {
			t.Errorf("%+v", got)
		}
		r.s.Pause(false)
		time.Sleep(3 * time.Second)
		if got := r.state(); got.Phase != Playing || got.Position < 22*time.Second {
			t.Errorf("%+v", got)
		}
	})
}

func TestStepAtTheEnds(t *testing.T) {
	run(t, recording(5, 2*time.Second), nil, func(r *rig) {
		time.Sleep(20 * time.Millisecond) // nothing is playing yet
		r.s.Step(-5 * time.Second)
		r.until(Playing, time.Second)
		if r.count() != 1 {
			t.Errorf("a step back from the start made %d streams", r.count())
		}
		r.until(Ended, 12*time.Second)
		r.s.Step(5 * time.Second)
		time.Sleep(time.Second)
		if r.count() != 1 || r.state().Phase != Ended {
			t.Errorf("a step on from the end made %d streams, %+v", r.count(), r.state())
		}
		r.s.Step(-5 * time.Second)
		r.until(Playing, time.Second)
		if got := r.seqs(1); got[0] != 2 {
			t.Errorf("back from the end: %v", got)
		}
		r.until(Ended, 8*time.Second)
	})
}

// Many cuts at every stage of fetching and writing: whatever was left behind
// must not reach the new stream or end the session.
func TestStepAnyTime(t *testing.T) {
	run(t, recording(400, 2*time.Second), func(r *rig) { r.latency = 70 * time.Millisecond }, func(r *rig) {
		for i := range 120 {
			d := 5 * time.Second
			if i%3 == 0 {
				d = -d
			}
			r.s.Step(d)
			time.Sleep(time.Duration(i*37%900) * time.Millisecond)
		}
		r.until(Playing, 2*time.Second)
		for i := range r.count() {
			if got := r.seqs(i); len(got) > 0 && !reflect.DeepEqual(got, from(got[0], len(got))) {
				t.Errorf("stream %d: %v", i, got)
			}
		}
	})
}
