// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

package hls

import (
	"image"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestStateWidth(t *testing.T) {
	run(t, ladder(liveServer()), func(r *rig) { r.height = 2000 }, func(r *rig) {
		r.until(Playing, 2*time.Second)
		if got := r.state(); got.Width == 0 || got.Width*9/16 != got.Height || got.Best != image.Pt(1920, 1080) {
			t.Errorf("at the start: %+v", got)
		}
		time.Sleep(60 * time.Second)
		if got := r.state(); got.Width != 1920 || got.Height != 1080 || got.Best != image.Pt(1920, 1080) {
			t.Errorf("at the best quality: %+v", got)
		}
	})
	run(t, liveServer(), nil, func(r *rig) {
		r.until(Playing, 2*time.Second)
		if got := r.state(); got.Width != 0 || got.Best != (image.Point{}) {
			t.Errorf("without a RESOLUTION: %+v", got)
		}
	})
}

// about says whether d is want or up to a second before it.
func about(d, want time.Duration) bool { return d <= want && d >= want-time.Second }

func TestLivePlayed(t *testing.T) {
	for _, first := range []time.Duration{0, 2070 * time.Millisecond} {
		srv := liveServer()
		srv.Window = 40
		run(t, srv, func(r *rig) { r.first = first }, func(r *rig) {
			r.until(Playing, 2*time.Second)
			if got := r.state(); got.Played != 0 {
				t.Errorf("at the start: %+v", got)
			}
			time.Sleep(10 * time.Second)
			if got := r.state(); !about(got.Played, 10*time.Second) || got.Position != 0 {
				t.Errorf("after 10 s: %+v", got)
			}
			r.s.Pause(true)
			time.Sleep(time.Second)
			paused := r.state().Played
			time.Sleep(40 * time.Second)
			if got := r.state(); got.Played != paused {
				t.Errorf("went on from %v while paused: %+v", paused, got)
			}
			r.s.Live()
			r.until(Playing, 2*time.Second)
			time.Sleep(10 * time.Second)
			if got := r.state(); r.count() != 2 || got.Played < paused+9*time.Second || got.Played > paused+11*time.Second {
				t.Errorf("10 s after going live from %v: %d streams, %+v", paused, r.count(), got)
			}
		})
	}
}

func TestLivePlayedInAStall(t *testing.T) {
	srv := liveServer()
	var dead atomic.Bool
	srv.Answer = failing(func(string) bool { return dead.Load() })
	run(t, srv, nil, func(r *rig) {
		r.until(Playing, 2*time.Second)
		dead.Store(true)
		r.until(Stalled, 2*time.Minute)
		stalled := r.state().Played
		time.Sleep(20 * time.Second)
		if got := r.state(); got.Phase != Stalled || got.Played != stalled || stalled == 0 {
			t.Errorf("stalled at %v, then %+v", stalled, got)
		}
	})
}

// A live change of quality needs another stream, and time goes on across it.
func TestPlayedAcrossQualities(t *testing.T) {
	run(t, ladder(liveServer()), func(r *rig) { r.height = 2000 }, func(r *rig) {
		took := r.until(Playing, 2*time.Second)
		time.Sleep(60*time.Second - took)
		if got := r.state(); r.count() < 2 || got.Played < 50*time.Second || got.Played > 60*time.Second {
			t.Errorf("%d streams, %+v", r.count(), got)
		}
	})
}

func TestBuffered(t *testing.T) {
	srv := recording(30, 2*time.Second)
	var dead atomic.Bool
	srv.Answer = failing(func(p string) bool { return dead.Load() && strings.HasPrefix(p, "/s/") })
	run(t, srv, nil, func(r *rig) {
		r.until(Playing, time.Second)
		time.Sleep(5 * time.Second)
		held := func() time.Duration { return time.Duration(len(r.seqs(0))+maxHeld) * 2 * time.Second }
		if got := r.state(); !about(got.Buffered, held()-got.Position) || got.Buffered < helperBuffer {
			t.Errorf("%v held: %+v", held(), got)
		}
		dead.Store(true)
		time.Sleep(20 * time.Second)
		if got := r.state(); got.Buffered < 9*time.Second || got.Buffered > 16*time.Second {
			t.Errorf("20 s without anything new: %+v", got)
		}
		dead.Store(false)
		r.until(Ended, 2*time.Minute)
		if got := r.state(); got.Buffered != 0 {
			t.Errorf("at the end: %+v", got)
		}
	})
	run(t, liveServer(), nil, func(r *rig) {
		r.until(Playing, 2*time.Second)
		time.Sleep(20 * time.Second)
		if got := r.state(); got.Buffered < time.Second || got.Buffered > 8*time.Second {
			t.Errorf("live, 6 s behind: %+v", got)
		}
	})
}

func TestSeek(t *testing.T) {
	run(t, recording(30, 10*time.Second), nil, func(r *rig) {
		r.until(Playing, time.Second)
		for i, c := range []struct {
			to   time.Duration
			want uint64
		}{
			{125 * time.Second, 12}, // a stream begins with a whole segment
			{40 * time.Second, 4},   // back, and exactly at one
			{-5 * time.Second, 0},
			{time.Hour, 29},
			{0, 0},
			{300 * time.Second, 29}, // the end itself
		} {
			if !r.s.Seek(c.to) {
				t.Error("not taken")
			}
			time.Sleep(time.Second)
			if got := r.state(); got.Seeks != i+1 {
				t.Errorf("%d seeks, want %d", got.Seeks, i+1)
			}
			if got := r.seqs(i + 1); len(got) == 0 || got[0] != c.want {
				t.Errorf("to %v: %v, want %d first", c.to, got, c.want)
			}
			if got := r.state(); !about(got.Position, time.Duration(c.want)*10*time.Second+time.Second) || got.Phase != Playing {
				t.Errorf("to %v: %+v", c.to, got)
			}
		}
		r.until(Ended, 12*time.Second)
		r.s.Seek(20 * time.Second)
		r.until(Playing, time.Second)
		if got := r.seqs(7); got[0] != 2 {
			t.Errorf("from the end: %v", got)
		}
		r.s.Pause(true)
		r.s.Seek(100 * time.Second)
		time.Sleep(time.Second)
		if got := r.state(); got.Phase != Paused || got.Position != 100*time.Second {
			t.Errorf("while paused: %+v", got)
		}
	})
}

// A gap cannot be played, so a position in one means the segment before it, or
// the first one there is.
func TestSeekToAGap(t *testing.T) {
	srv := recording(12, 2*time.Second)
	srv.Tags = func(_ string, seq uint64) string {
		if seq == 0 || seq == 5 || seq == 6 {
			return "#EXT-X-GAP\n"
		}
		return ""
	}
	run(t, srv, nil, func(r *rig) {
		r.until(Playing, 5*time.Second)
		r.s.Seek(13 * time.Second)
		time.Sleep(time.Second)
		r.s.Seek(0)
		time.Sleep(time.Second)
		if a, b := r.seqs(1), r.seqs(2); a[0] != 4 || b[0] != 1 {
			t.Errorf("%v, then %v", a, b)
		}
	})
}

func TestSeekDoesNothingWhenLive(t *testing.T) {
	run(t, liveServer(), nil, func(r *rig) {
		r.until(Playing, 2*time.Second)
		r.s.Seek(0)
		time.Sleep(5 * time.Second)
		if r.count() != 1 || r.state().Phase != Playing {
			t.Errorf("%d streams, %+v", r.count(), r.state())
		}
	})
}
