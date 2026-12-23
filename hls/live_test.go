// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

package hls

import (
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"nimbleterminal.dev/ntbrowser/internal/hlstest"
)

func TestLiveStartsThreeTargetsBeforeTheEnd(t *testing.T) {
	run(t, liveServer(), nil, func(r *rig) {
		if got := r.state(); got.Phase != Loading || !got.Live {
			t.Errorf("at first: %+v", got)
		}
		r.until(Playing, 2*time.Second)
		time.Sleep(200 * time.Millisecond)
		if got := r.seqs(0); !reflect.DeepEqual(got, from(3, 3)) { // 0 to 5 are listed, 6 s from the end is 3
			t.Errorf("began with %v", got)
		}
	})
	// Fewer segments than that: from the first.
	srv := liveServer()
	srv.Window = 2
	run(t, srv, nil, func(r *rig) {
		r.until(Playing, 2*time.Second)
		if got := r.seqs(0); got[0] != 0 {
			t.Errorf("began with %v", got)
		}
	})
}

// Two hundred segments, about seven minutes: each is written once and in
// order, and playback keeps pace with the server.
func TestLiveWritesEachSegmentOnce(t *testing.T) {
	run(t, liveServer(), nil, func(r *rig) {
		r.until(Playing, 2*time.Second)
		time.Sleep(394 * time.Second)
		got := r.seqs(0)
		if len(got) < 199 || !reflect.DeepEqual(got, from(3, len(got))) || r.count() != 1 {
			t.Errorf("%d segments in %d streams: %v", len(got), r.count(), got)
		}
		r.mu.Lock()
		defer r.mu.Unlock()
		if r.most > 2 {
			t.Errorf("%d requests at once", r.most)
		}
		for i, s := range r.states {
			if s.Phase == Buffering || s.Phase == Stalled {
				t.Errorf("state %d: %+v", i, s)
			}
		}
		// Each second changes the time played and the buffer, and each segment
		// the buffer again.
		if len(r.states) > 3*394 {
			t.Errorf("%d notifications for 394 s", len(r.states))
		}
	})
}

func gaps(rs []hlstest.Request) []time.Duration {
	var out []time.Duration
	for i := 1; i < len(rs); i++ {
		out = append(out, rs[i].At.Sub(rs[i-1].At))
	}
	return out
}

func TestLiveRefreshPace(t *testing.T) {
	srv := liveServer()
	srv.Target, srv.Length = 6*time.Second, 6*time.Second
	srv.Media = labelled(6*time.Second, segmentSize)
	run(t, srv, nil, func(r *rig) {
		time.Sleep(61 * time.Second)
		got := gaps(srv.Requests("/live.m3u8"))
		for i, g := range got {
			if g < 3*time.Second || g > 6500*time.Millisecond {
				t.Errorf("refresh %d came after %v", i, g)
			}
		}
		if len(got) < 9 || len(got) > 14 {
			t.Errorf("%d refreshes in a minute", len(got))
		}
	})
	// Nothing new: half the target duration, but never under a second.
	for target, want := range map[time.Duration]time.Duration{6 * time.Second: 3 * time.Second, time.Second: time.Second} {
		srv := liveServer()
		srv.Target, srv.Length = target, time.Hour
		srv.Window = 1
		run(t, srv, nil, func(r *rig) {
			time.Sleep(25 * time.Second)
			got := gaps(srv.Requests("/live.m3u8"))
			for i, g := range got[1:] {
				if g < want || g > want+200*time.Millisecond {
					t.Errorf("target %v, refresh %d came after %v, want %v", target, i+1, g, want)
				}
			}
		})
	}
}

func TestLiveWaitsForTheFirstSegment(t *testing.T) {
	srv := liveServer()
	var quiet atomic.Bool
	quiet.Store(true)
	srv.Answer = func(w http.ResponseWriter, r *http.Request) bool {
		if quiet.Load() && r.URL.Path == "/live.m3u8" {
			fmt.Fprint(w, "#EXTM3U\n#EXT-X-TARGETDURATION:2\n")
			return true
		}
		return false
	}
	run(t, srv, nil, func(r *rig) {
		time.Sleep(20 * time.Second)
		if got := r.state(); got.Phase != Loading || r.count() != 0 {
			t.Errorf("%+v, %d streams", got, r.count())
		}
		quiet.Store(false)
		r.until(Playing, 3*time.Second)
	})
}

// A segment that fails is tried four times, then left out; what follows goes
// to the same stream.
func TestSegmentRetriesThenSkips(t *testing.T) {
	srv := liveServer()
	srv.Window = 12
	srv.Answer = failing(func(path string) bool { return path == "/s/only/14.ts" })
	run(t, srv, nil, func(r *rig) {
		time.Sleep(60 * time.Second)
		tries := srv.Requests("/s/only/14.ts")
		if len(tries) != 4 {
			t.Fatalf("%d tries", len(tries))
		}
		g := gaps(tries)
		if !slices.IsSorted(g) || g[0] < 500*time.Millisecond || g[2] < 2*g[0] {
			t.Errorf("the delay does not grow: %v", g)
		}
		got := r.seqs(0)
		want := slices.DeleteFunc(from(9, len(got)+1), func(n uint64) bool { return n == 14 })
		if len(got) < 20 || !reflect.DeepEqual(got, want) || r.count() != 1 {
			t.Errorf("%d streams, %v", r.count(), got)
		}
	})
}

func failing(match func(path string) bool) func(http.ResponseWriter, *http.Request) bool {
	return func(w http.ResponseWriter, r *http.Request) bool {
		if match(r.URL.Path) {
			w.WriteHeader(http.StatusForbidden)
			return true
		}
		return false
	}
}

func TestSegmentRecoversOnRetry(t *testing.T) {
	var broken atomic.Int32
	broken.Store(3)
	run(t, liveServer(), func(r *rig) {
		r.partial = func(path string) bool {
			if path == "/s/only/4.ts" && broken.Load() > 0 {
				broken.Add(-1)
				return true
			}
			return false
		}
	}, func(r *rig) {
		time.Sleep(20 * time.Second)
		// Half of 4 arrived three times. None of it reached the helper.
		if got := r.seqs(0); broken.Load() != 0 || !reflect.DeepEqual(got, from(3, len(got))) {
			t.Errorf("%v", got)
		}
		r.mu.Lock()
		defer r.mu.Unlock()
		if f := r.streams[0]; f.tail != "" {
			t.Errorf("%d stray bytes", len(f.tail))
		}
	})
}

func TestGapsAreNotFetched(t *testing.T) {
	srv := liveServer()
	srv.Tags = func(_ string, seq uint64) string {
		if seq == 5 {
			return "#EXT-X-GAP\n"
		}
		return ""
	}
	run(t, srv, nil, func(r *rig) {
		time.Sleep(12 * time.Second)
		if got := r.seqs(0); len(srv.Requests("/s/only/5.ts")) != 0 || len(got) < 5 || got[1] != 4 || got[2] != 6 {
			t.Errorf("%v", got)
		}
	})
}

// A helper that takes nothing leaves two segments with the host and no
// request running.
func TestHostHoldsAtMostTwoSegments(t *testing.T) {
	srv := liveServer()
	srv.Window = 40
	run(t, srv, nil, func(r *rig) {
		r.until(Playing, 2*time.Second)
		r.s.Pause(true)
		time.Sleep(2 * time.Minute)
		// The helper took 30 s of media, and two more segments wait here.
		if got, has := len(srv.Requests("/s/")), len(r.seqs(0)); has < 15 || got != has+2 {
			t.Errorf("%d segments asked for while paused, %d with the helper", got, has)
		}
		r.mu.Lock()
		defer r.mu.Unlock()
		if r.inFlight != 0 {
			t.Errorf("%d requests running", r.inFlight)
		}
		for _, q := range r.asked {
			if q.Kind == SegmentRequest && (q.Limit != r.limit || q.Total != 30*time.Second) {
				t.Errorf("%+v", q)
			}
			if q.Kind == PlaylistRequest && q.Limit != MaxPlaylistBytes && q.Limit != 0 {
				t.Errorf("%+v", q)
			}
		}
	})
}

func TestStalledThenFailed(t *testing.T) {
	for name, match := range map[string]func(string) bool{
		"every segment refused": func(p string) bool { return strings.HasPrefix(p, "/s/") },
		"playlist refused":      func(p string) bool { return p == "/live.m3u8" },
		"both":                  func(string) bool { return true },
	} {
		t.Run(name, func(t *testing.T) {
			srv := liveServer()
			var dead atomic.Bool
			srv.Answer = failing(func(p string) bool { return dead.Load() && match(p) })
			run(t, srv, nil, func(r *rig) {
				r.until(Playing, 2*time.Second)
				time.Sleep(20 * time.Second)
				dead.Store(true)
				if took := r.until(Stalled, time.Minute); took < 28*time.Second || took > 34*time.Second {
					t.Errorf("stalled after %v", took)
				}
				asked := len(srv.Requests("/"))
				if took := r.until(Failed, 6*time.Minute); took < 4*time.Minute || took > 5*time.Minute {
					t.Errorf("failed after another %v", took)
				}
				if n := len(srv.Requests("/")) - asked; n < 60 || n > 700 {
					t.Errorf("%d requests while stalled: not the normal pace", n)
				}
				if got := r.state(); got.Err == nil {
					t.Errorf("%+v", got)
				}
				if err := <-r.ran; err == nil {
					t.Error("Run reported no error")
				} else {
					r.ran <- err
				}
			})
		})
	}
}

func TestStallRecovers(t *testing.T) {
	srv := liveServer()
	var dead atomic.Bool
	srv.Answer = failing(func(string) bool { return dead.Load() })
	run(t, srv, nil, func(r *rig) {
		r.until(Playing, 2*time.Second)
		dead.Store(true)
		r.until(Stalled, time.Minute)
		time.Sleep(time.Minute)
		dead.Store(false)
		r.until(Playing, 10*time.Second)
		first, _ := srv.Listed()
		if got := r.seqs(r.count() - 1); got[0] < first {
			t.Errorf("resumed with %v, listed from %d", got, first)
		}
	})
}

// While the machine slept the stream went on: one look at the playlist, and
// then the live edge, not the segments in between.
func TestWakingGoesToTheLiveEdge(t *testing.T) {
	run(t, liveServer(), nil, func(r *rig) {
		r.until(Playing, 2*time.Second)
		time.Sleep(20 * time.Second)
		before := r.seqs(0)
		srv := r.srv
		segments, lists := len(srv.Requests("/s/")), len(srv.Requests("/live.m3u8"))
		srv.Jump(20 * time.Minute)
		time.Sleep(3 * time.Second)
		if r.count() != 2 {
			t.Fatalf("%d streams", r.count())
		}
		first, end := srv.Listed()
		got := r.seqs(1)
		if len(got) == 0 || got[0] < first || got[0]+5 < end {
			t.Errorf("after %d came %v; %d to %d are listed", before[len(before)-1], got, first, end-1)
		}
		if n := len(srv.Requests("/s/")) - segments; n > 5 {
			t.Errorf("%d segments asked for", n)
		}
		if n := len(srv.Requests("/live.m3u8")) - lists; n > 2 {
			t.Errorf("%d playlists asked for", n)
		}
	})
}

// An encoder that restarts counts from the beginning again.
func TestSequenceNumbersStartOver(t *testing.T) {
	run(t, liveServer(), nil, func(r *rig) {
		r.until(Playing, 2*time.Second)
		time.Sleep(60 * time.Second)
		r.srv.Restart()
		time.Sleep(2500 * time.Millisecond) // one refresh is enough to tell
		if r.count() != 2 {
			t.Fatalf("%d streams", r.count())
		}
		if got := r.seqs(1); len(got) < 3 || !reflect.DeepEqual(got, from(got[0], len(got))) || got[0] > 12 {
			t.Errorf("%v", got)
		}
		r.until(Playing, time.Second)
	})
}

// A cache may answer with a playlist a little older than the last one.
func TestOlderPlaylistIsNotARestart(t *testing.T) {
	var n atomic.Int32
	srv := liveServer()
	srv.Answer = func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path != "/live.m3u8" || n.Add(1)%3 != 0 {
			return false
		}
		_, end := srv.Listed()
		fmt.Fprintf(w, "#EXTM3U\n#EXT-X-TARGETDURATION:2\n#EXT-X-MEDIA-SEQUENCE:%d\n", max(end, 8)-8)
		for i := max(end, 8) - 8; i < end-2; i++ {
			fmt.Fprintf(w, "#EXTINF:2,\n/s/only/%d.ts\n", i)
		}
		return true
	}
	run(t, srv, nil, func(r *rig) {
		time.Sleep(2 * time.Minute)
		if got := r.seqs(0); r.count() != 1 || len(got) < 55 || !reflect.DeepEqual(got, from(got[0], len(got))) {
			t.Errorf("%d streams, %v", r.count(), got)
		}
	})
}

func TestPause(t *testing.T) {
	srv := liveServer()
	srv.Window = 40
	run(t, srv, nil, func(r *rig) {
		r.until(Playing, 2*time.Second)
		r.s.Pause(true)
		if got := r.state(); got.Phase != Paused || !got.Live {
			t.Errorf("%+v", got)
		}
		time.Sleep(50 * time.Second) // the buffers fill
		lists := len(srv.Requests("/live.m3u8"))
		time.Sleep(20 * time.Second)
		if n := len(srv.Requests("/live.m3u8")) - lists; n != 0 {
			t.Errorf("%d refreshes while paused with full buffers", n)
		}
		if got := r.state(); got.Phase != Paused {
			t.Errorf("%+v", got)
		}
		r.s.Pause(false)
		time.Sleep(20 * time.Second)
		if got := r.seqs(0); r.count() != 1 || !reflect.DeepEqual(got, from(got[0], len(got))) {
			t.Errorf("a short pause lost something: %d streams, %v", r.count(), got)
		}
		if got := r.state(); got.Phase != Playing {
			t.Errorf("%+v", got)
		}
	})
}

func TestResumeAfterTheSegmentLeft(t *testing.T) {
	run(t, liveServer(), func(r *rig) { r.latency = 500 * time.Millisecond }, func(r *rig) {
		r.until(Playing, 2*time.Second)
		r.s.Pause(true)
		time.Sleep(10 * time.Minute)
		if got := r.state(); got.Phase != Paused { // not Stalled, not Failed
			t.Errorf("%+v", got)
		}
		segments := len(r.srv.Requests("/s/"))
		r.s.Pause(false)
		time.Sleep(2 * time.Second)
		first, _ := r.srv.Listed()
		if got := r.seqs(r.count() - 1); r.count() != 2 || got[0] < first {
			t.Errorf("%d streams, %v, listed from %d", r.count(), got, first)
		}
		asked := r.srv.Requests("/s/")[segments:]
		if len(asked) > 5 {
			t.Errorf("%d segments asked for", len(asked))
		}
		for _, q := range asked { // not one that the old playlist listed and the new one does not
			var seq uint64
			if fmt.Sscanf(q.Path, "/s/only/%d.ts", &seq); seq < first {
				t.Errorf("asked for %s, listed from %d", q.Path, first)
			}
		}
		r.until(Playing, 2*time.Second)
	})
}

// Far behind the live edge, the old playlist still lists what to fetch next
// although the server has long dropped it.
func TestResumeTrustsOnlyANewPlaylist(t *testing.T) {
	srv := liveServer()
	srv.Window = 40
	var slow atomic.Bool
	run(t, srv, func(r *rig) {
		r.delay = func(path string) time.Duration {
			if slow.Load() && path == "/live.m3u8" {
				return 5 * time.Second
			}
			return 0
		}
	}, func(r *rig) {
		r.until(Playing, 5*time.Second)
		r.s.Pause(true)
		time.Sleep(time.Minute)
		r.s.Pause(false)
		time.Sleep(5 * time.Second)
		r.s.Pause(true)
		time.Sleep(10 * time.Minute)
		asked := len(srv.Requests("/s/"))
		first, _ := srv.Listed()
		slow.Store(true)
		r.s.Pause(false)
		time.Sleep(6 * time.Second)
		for _, q := range srv.Requests("/s/")[asked:] {
			var seq uint64
			if fmt.Sscanf(q.Path, "/s/only/%d.ts", &seq); seq < first {
				t.Errorf("asked for %s, listed from %d", q.Path, first)
			}
		}
	})
}

// A segment that keeps failing is given up once the playlist drops it.
func TestRetriesEndWithTheListing(t *testing.T) {
	srv := liveServer()
	srv.Window = 3
	srv.Answer = failing(func(path string) bool { return path == "/s/only/10.ts" })
	run(t, srv, nil, func(r *rig) {
		time.Sleep(40 * time.Second)
		if n := len(srv.Requests("/s/only/10.ts")); n != 3 {
			t.Errorf("%d tries", n)
		}
		r.until(Playing, time.Second)
	})
}

// A pause has no deadline, even when the server goes away meanwhile.
func TestPauseDoesNotStall(t *testing.T) {
	srv := liveServer()
	var dead atomic.Bool
	srv.Answer = failing(func(string) bool { return dead.Load() })
	run(t, srv, nil, func(r *rig) {
		r.until(Playing, 2*time.Second)
		dead.Store(true)
		r.s.Pause(true)
		time.Sleep(10 * time.Minute)
		if got := r.state(); got.Phase != Paused {
			t.Errorf("%+v", got)
		}
		dead.Store(false)
		r.s.Pause(false)
		r.until(Playing, 5*time.Second)
	})
}

func TestEmptySegmentIsAFailure(t *testing.T) {
	srv := liveServer()
	srv.Window = 12
	srv.Answer = func(w http.ResponseWriter, r *http.Request) bool { return r.URL.Path == "/s/only/14.ts" }
	run(t, srv, nil, func(r *rig) {
		time.Sleep(40 * time.Second)
		if n := len(srv.Requests("/s/only/14.ts")); n != 4 {
			t.Errorf("%d tries", n)
		}
	})
}

// With 40-second segments nothing new for 30 s is how it should be.
func TestLongSegmentsAreNotAStall(t *testing.T) {
	srv := liveServer()
	srv.Target, srv.Length, srv.Media = 40*time.Second, 40*time.Second, labelled(40*time.Second, segmentSize)
	run(t, srv, nil, func(r *rig) {
		time.Sleep(10 * time.Minute)
		r.mu.Lock()
		defer r.mu.Unlock()
		for _, s := range r.states {
			if s.Phase == Stalled || s.Phase == Buffering {
				t.Errorf("%+v", s)
			}
		}
	})
}

func TestNothingToPlay(t *testing.T) {
	for name, tags := range map[string]string{"no segments": "", "only gaps": "#EXT-X-GAP\n#EXTINF:1,\na\n"} {
		t.Run(name, func(t *testing.T) {
			srv := liveServer()
			srv.Answer = func(w http.ResponseWriter, r *http.Request) bool {
				fmt.Fprint(w, media(tags+"#EXT-X-ENDLIST\n"))
				return true
			}
			run(t, srv, nil, func(r *rig) {
				r.until(Failed, time.Second)
				if got := r.state(); !errors.Is(got.Err, errNoMedia) {
					t.Errorf("%+v", got)
				}
			})
		})
	}
}

// The newest status wins, but not over news that comes only once.
func TestStatusesMerge(t *testing.T) {
	s, err := New(Config{}, Response{URL: base, Body: []byte(media("#EXTINF:1,\na\n"))})
	if err != nil {
		t.Fatal(err)
	}
	one, two := &fakeStream{}, &fakeStream{}
	s.Status(Status{Stream: one, Ended: true, Err: "broken"})
	s.Status(Status{Stream: one, Position: 5})
	if st := *s.status; !st.Ended || st.Err != "broken" || st.Position != 5 {
		t.Errorf("%+v", st)
	}
	s.Status(Status{Stream: two, Position: 1})
	if st := *s.status; st.Ended || st.Err != "" {
		t.Errorf("%+v", st)
	}
}

func TestShift(t *testing.T) {
	list := func(first uint64, seconds ...int) *Media {
		m, at := &Media{}, time.Duration(0)
		for i, n := range seconds {
			m.Segments = append(m.Segments, Segment{Seq: first + uint64(i), Start: at, Duration: time.Duration(n) * time.Second})
			at += time.Duration(n) * time.Second
		}
		return m
	}
	for name, c := range map[string]struct {
		a, b *Media
		want time.Duration
	}{
		"same":         {list(5, 1, 2, 3), list(5, 1, 2, 3), 0},
		"later":        {list(5, 1, 2, 3), list(7, 3, 4), 3 * time.Second},
		"older":        {list(7, 3, 4), list(5, 1, 2, 3), -3 * time.Second},
		"apart":        {list(5, 1, 2, 3), list(90, 3), 6 * time.Second},
		"starts over":  {list(500, 1, 2, 3), list(0, 3), 6 * time.Second},
		"nothing yet":  {list(5), list(7, 3), 0},
		"nothing left": {list(5, 1), list(7), 0},
	} {
		if got := shift(c.a, c.b); got != c.want {
			t.Errorf("%s: %v, want %v", name, got, c.want)
		}
	}
}

func TestLiveKey(t *testing.T) {
	srv := liveServer()
	srv.Window = 40
	run(t, srv, nil, func(r *rig) {
		r.until(Playing, 2*time.Second)
		time.Sleep(10 * time.Second)
		r.s.Live() // already there: nothing to gain from a restart
		time.Sleep(3 * time.Second)
		if r.count() != 1 {
			t.Errorf("restarted at the live edge: %d streams", r.count())
		}
		r.s.Pause(true)
		time.Sleep(40 * time.Second)
		r.s.Live()
		took := r.until(Playing, 2*time.Second)
		first, end := srv.Listed()
		if got := r.seqs(1); got[0] < first || got[0]+5 < end {
			t.Errorf("%v after %v, listed %d to %d", got, took, first, end-1)
		}
		if got := r.state(); got.Phase != Playing {
			t.Errorf("End leaves it paused: %+v", got)
		}
	})
}

func TestStepDoesNothingWhenLive(t *testing.T) {
	run(t, liveServer(), nil, func(r *rig) {
		r.until(Playing, 2*time.Second)
		r.s.Step(-5 * time.Second)
		r.s.Step(5 * time.Second)
		time.Sleep(5 * time.Second)
		if got := r.seqs(0); r.count() != 1 || !reflect.DeepEqual(got, from(3, len(got))) {
			t.Errorf("%d streams, %v", r.count(), got)
		}
	})
}

func TestLiveStreamEnds(t *testing.T) {
	srv := liveServer()
	srv.Count = 15
	run(t, srv, nil, func(r *rig) {
		r.until(Ended, time.Minute)
		if got := r.seqs(0); !reflect.DeepEqual(got, from(3, 12)) || r.count() != 1 {
			t.Errorf("%d streams, %v", r.count(), got)
		}
		r.mu.Lock()
		if f := r.streams[0]; !f.ended || f.played != f.media {
			t.Errorf("not played to the end: %v of %v", f.played, f.media)
		}
		r.mu.Unlock()
		asked := len(srv.Requests("/"))
		time.Sleep(10 * time.Minute)
		if n := len(srv.Requests("/")) - asked; n != 0 || r.state().Phase != Ended {
			t.Errorf("%d requests after the end, %+v", n, r.state())
		}
	})
}

// Asking again cannot help, so the reader is told at once and by name.
func TestRefusedFailsAtOnce(t *testing.T) {
	refused := fmt.Errorf("%w: cdn.test", ErrRefused)
	run(t, liveServer(), func(r *rig) {
		r.refuse = func(path string) error {
			if strings.HasPrefix(path, "/s/") {
				return refused
			}
			return nil
		}
	}, func(r *rig) {
		if took := r.until(Failed, 2*time.Second); took > time.Second {
			t.Errorf("took %v", took)
		}
		if got := r.state(); !errors.Is(got.Err, ErrRefused) || !strings.Contains(got.Err.Error(), "cdn.test") {
			t.Errorf("%+v", got)
		}
	})
}

func TestRefusedPlaylistFailsAtOnce(t *testing.T) {
	srv := liveServer()
	srv.Variants = []hlstest.Variant{{Name: "a", Bandwidth: 1000000}}
	run(t, srv, func(r *rig) {
		r.refuse = func(path string) error {
			if path == "/v/a.m3u8" {
				return ErrRefused
			}
			return nil
		}
	}, func(r *rig) {
		if took := r.until(Failed, 2*time.Second); took > 500*time.Millisecond {
			t.Errorf("took %v", took)
		}
	})
}

func TestFirstPlaylistFails(t *testing.T) {
	srv := liveServer()
	srv.Variants = []hlstest.Variant{{Name: "a", Bandwidth: 1000000, Width: 640, Height: 360}}
	srv.Answer = failing(func(p string) bool { return p == "/v/a.m3u8" })
	run(t, srv, nil, func(r *rig) {
		r.until(Failed, 15*time.Second)
		if n := len(srv.Requests("/v/a.m3u8")); n != 4 {
			t.Errorf("%d tries", n)
		}
	})
}

func TestHelperErrors(t *testing.T) {
	for name, breakIt := range map[string]func(*rig){
		"open":   func(r *rig) { r.openErr = errors.New("helper gone") },
		"write":  func(r *rig) { r.writeErr = errors.New("helper gone") },
		"decode": func(r *rig) {},
	} {
		t.Run(name, func(t *testing.T) {
			run(t, liveServer(), breakIt, func(r *rig) {
				if name == "decode" {
					r.until(Playing, 2*time.Second)
					r.s.Status(Status{Stream: r.streams[0], Err: "helper gone"})
				}
				r.until(Failed, 2*time.Second)
				if got := r.state(); got.Err == nil || got.Err.Error() != "helper gone" {
					t.Errorf("%+v", got)
				}
			})
		})
	}
}

// Statuses of a stream that has been replaced say nothing about this one.
func TestOldStatusesAreIgnored(t *testing.T) {
	run(t, liveServer(), nil, func(r *rig) {
		r.until(Playing, 2*time.Second)
		r.s.Status(Status{Stream: &fakeStream{r: r}, Err: "old", Ended: true})
		time.Sleep(time.Second)
		if got := r.state(); got.Phase != Playing {
			t.Errorf("%+v", got)
		}
	})
}

func TestNewRefuses(t *testing.T) {
	for body, want := range map[string]error{
		"<!doctype html>": ErrNotHLS,
		media("#EXT-X-KEY:METHOD=SAMPLE-AES,URI=\"k\"\n#EXTINF:1,\na\n"): ErrProtected,
	} {
		if _, err := New(Config{}, Response{URL: base, Body: []byte(body)}); !errors.Is(err, want) {
			t.Errorf("%q: %v", body, err)
		}
	}
}

func TestPhaseNames(t *testing.T) {
	synctest.Test(t, func(*testing.T) {}) // the bubble itself works here
	for p := Loading; p <= Failed; p++ {
		if p.String() == "" {
			t.Errorf("phase %d has no name", p)
		}
	}
}

// A server that restarts may list nothing for a while, also while a segment is
// still being tried.
func TestPlaylistGoesEmpty(t *testing.T) {
	var broken, tried atomic.Bool
	srv := liveServer()
	srv.Answer = failing(func(p string) bool {
		fails := broken.Load() && strings.HasPrefix(p, "/s/")
		tried.Store(tried.Load() || fails)
		return fails
	})
	run(t, srv, func(r *rig) {
		r.rewrite = func(path, body string) string {
			if broken.Load() && tried.Load() && path == "/live.m3u8" {
				return "#EXTM3U\n#EXT-X-TARGETDURATION:2\n#EXT-X-MEDIA-SEQUENCE:0\n"
			}
			return body
		}
	}, func(r *rig) {
		r.until(Playing, 2*time.Second)
		time.Sleep(10 * time.Second)
		broken.Store(true)
		time.Sleep(20 * time.Second)
		broken.Store(false)
		time.Sleep(10 * time.Second)
		if got := r.state(); got.Phase != Playing {
			t.Errorf("%+v", got)
		}
	})
}
