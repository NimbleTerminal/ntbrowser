// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

package main

import (
	"cmp"
	"errors"
	"fmt"
	"math"
	"net"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"nimbleterminal.dev/ntbrowser/sound"
	"nimbleterminal.dev/ntmediabox"
)

const ms = time.Millisecond

// inTime runs a subtest in simulated time. In real time it would measure how
// well the machine keeps time, not the player: one that stands still for 60 ms
// looks like sound that is late.
func inTime(t *testing.T, name string, test func(t *testing.T)) {
	t.Run(name, func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, test)
	})
}

// hold is a moment at which the picture stops for a while. A negative length
// skips pictures instead.
type hold struct {
	at, length time.Duration
	say        ntmediabox.State // what the player calls it
}

// video is one whose pictures and sound are sent as the media helper does.
// Each sample says its own time, modulo one second, and its stream.
type video struct {
	gen       uint64
	length    time.Duration
	soundFrom time.Duration
	soundTo   time.Duration // 0: to the end
	holds     []hold
	unended   bool // breaks off without having ended
	chunk     int  // samples in each piece of sound; 0: 1024

	started time.Time // when the picture at 0 left
}

// leaves says when the picture of a time leaves the media helper.
func (s *video) leaves(at time.Duration) time.Time {
	t := s.started.Add(at)
	for _, h := range s.holds {
		if at >= h.at {
			t = t.Add(h.length)
		}
	}
	return t
}

// position says which picture has left by a moment, and the player's state.
func (s *video) position(now time.Time) (time.Duration, ntmediabox.State) {
	at := now.Sub(s.started)
	for _, h := range s.holds {
		if at < h.at {
			break
		}
		if h.length > 0 && at < h.at+h.length {
			return h.at, h.say
		}
		at -= h.length
	}
	return at, ntmediabox.Playing
}

// rig plays streams through the browser's Speaker and a player.
type rig struct {
	t   *testing.T
	s   *sound.Speaker
	dev *collector

	mu     sync.Mutex
	states []toldState
	opened int
}

type toldState struct {
	at time.Time
	sound.State
}

func newRig(t *testing.T, delay time.Duration, dev *collector) *rig {
	t.Helper()
	a, b := net.Pipe()
	r := &rig{t: t, dev: dev}
	p := newPlayer(func() device {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.opened++
		return dev
	}, func(st sound.State) {
		r.mu.Lock()
		r.states = append(r.states, toldState{time.Now(), st})
		r.mu.Unlock()
		_ = sound.WriteState(b, st)
	})
	r.s = sound.New(a, sound.Options{Delay: delay})
	done := make(chan struct{})
	go func() {
		defer close(done)
		if err := p.run(sound.NewReader(b)); err != nil {
			t.Errorf("the player ended with: %v", err)
		}
		_ = b.Close()
	}()
	t.Cleanup(func() {
		_ = r.s.Close()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("the player goes on without a browser")
		}
		if dev.open() {
			t.Error("the device is still open")
		}
	})
	return r
}

func (r *rig) told() []toldState {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]toldState(nil), r.states...)
}

// play sends a stream in real time, 30 times a second and its sound 500 ms
// early, and returns when its last picture has left.
func (r *rig) play(s *video) {
	r.s.Open(s.gen)
	r.s.Status(ntmediabox.Status{Gen: s.gen, State: ntmediabox.Loading})
	r.s.Announce(ntmediabox.AudioState{Gen: s.gen, Rate: 48000, Channels: 2, MaxFrames: 4096})
	frames := cmp.Or(s.chunk, 1024)
	next, seq := s.soundFrom, uint64(0)
	soundTo := s.soundTo
	if soundTo == 0 {
		soundTo = s.length
	}
	samples := make([]int16, 2*frames)
	s.started = time.Now()
	for tick := 0; ; tick++ {
		now := s.started.Add(time.Duration(tick) * time.Second / 30)
		time.Sleep(time.Until(now) + time.Duration(tick*7%5)*ms) // no timer is exact
		at, state := s.position(now)
		picture := at / (40 * ms) * (40 * ms) // 25 pictures a second
		for next < soundTo && next <= picture+sound.Lead {
			n := min(frames, int((soundTo-next)*48000/time.Second))
			if n == 0 {
				next = soundTo
				break
			}
			for i := range n {
				t := (next + time.Duration(i)*time.Second/48000).Seconds()
				samples[2*i] = int16(math.Round((0.25 + 0.5*(t-math.Floor(t))) * 32768))
				samples[2*i+1] = int16(s.gen * 3277)
			}
			seq++
			r.s.Chunk(ntmediabox.AudioChunk{Gen: s.gen, Seq: seq, PTS: next, Channels: 2, Samples: samples[:2*n]})
			next += time.Duration(n) * time.Second / 48000
		}
		if at >= s.length {
			if !s.unended {
				r.s.Status(ntmediabox.Status{Gen: s.gen, State: ntmediabox.Ended})
			}
			return
		}
		r.s.Status(ntmediabox.Status{Gen: s.gen, State: state, Position: picture})
	}
}

// piece is some sound that was heard without a break.
type piece struct {
	from, to time.Time     // when
	at, end  time.Duration // the times of its first and last sample
	late     []lateness
}

// lateness says how late the sample of a time was.
type lateness struct{ at, by time.Duration }

func (p piece) String() string {
	lo, hi := p.lateIn(0, time.Hour)
	return fmt.Sprintf("%s to %s, %s to %s late", p.at, p.end, lo, hi)
}

// lateIn says how late the sound of some time was, at least and at most.
func (p piece) lateIn(from, to time.Duration) (lo, hi time.Duration) {
	lo, hi = time.Hour, -time.Hour
	for _, l := range p.late {
		if l.at >= from && l.at < to {
			lo, hi = min(lo, l.by), max(hi, l.by)
		}
	}
	return lo, hi
}

// pieces takes apart what was heard of a stream. How late each sample is, is
// measured against delay after its picture, and is between -500 and 500 ms.
func (r *rig) pieces(s *video, delay time.Duration) (out []piece) {
	r.dev.mu.Lock()
	samples := append([]heard(nil), r.dev.samples...)
	r.dev.mu.Unlock()
	tooShort := func() bool { // what interpolation makes of a sudden start
		return len(out) > 0 && out[len(out)-1].to.Sub(out[len(out)-1].from) < ms
	}
	for _, h := range samples {
		if h.left < 0.2 || uint64(math.Round(float64(h.right)*10)) != s.gen {
			continue
		}
		// While the picture stands still, so should the sound, with its last
		// moments still to come. So this is where the picture was, less delay.
		should, _ := s.position(h.when)
		should -= delay
		phase := time.Duration((float64(h.left) - 0.25) / 0.5 * float64(time.Second))
		at := should.Truncate(time.Second) + phase
		for at-should > 500*ms {
			at -= time.Second
		}
		for at-should < -500*ms {
			at += time.Second
		}
		if len(out) > 0 {
			// From one second to the next the code falls from its highest value
			// to its lowest, and interpolation makes anything of that.
			p := &out[len(out)-1]
			since := h.when.Sub(p.to)
			if next := p.end + since; since < ms && (next+ms)%time.Second < 2*ms {
				p.to, p.end = h.when, next
				continue
			}
		}
		follows := func() bool {
			return len(out) > 0 && h.when.Sub(out[len(out)-1].to) < 3*ms && (at-out[len(out)-1].end).Abs() < 3*ms
		}
		if !follows() && tooShort() {
			out = out[:len(out)-1]
		}
		if !follows() {
			out = append(out, piece{from: h.when, at: at})
		}
		p := &out[len(out)-1]
		p.to, p.end = h.when, at
		p.late = append(p.late, lateness{at, should - at})
	}
	if tooShort() {
		out = out[:len(out)-1]
	}
	return out
}

// wantInStep wants a piece no more than this far from its place.
func (p piece) wantInStep(t *testing.T, off time.Duration) {
	t.Helper()
	p.wantInStepIn(t, off, -time.Hour, time.Hour)
}

func (p piece) wantInStepIn(t *testing.T, off, from, to time.Duration) {
	t.Helper()
	if lo, hi := p.lateIn(from, to); lo < -off || hi > off {
		t.Errorf("the sound from %s to %s is %s to %s late", max(from, p.at), min(to, p.end), lo, hi)
	}
}

func (r *rig) noGaps() {
	r.t.Helper()
	for _, st := range r.told() {
		if st.Gaps != 0 || st.Phase == sound.Failed {
			r.t.Errorf("state %+v", st.State)
		}
	}
}

func TestPlayerInStep(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ device, delay time.Duration }{
		{58 * ms, 0}, {58 * ms, 160 * ms}, {58 * ms, 400 * ms},
		{250 * ms, 0}, {250 * ms, 160 * ms}, {250 * ms, 400 * ms},
		{700 * ms, 160 * ms},
	} {
		inTime(t, c.device.String()+" with "+c.delay.String(), func(t *testing.T) {
			r := newRig(t, c.delay, newCollector(c.device))
			s := &video{gen: 1, length: 4 * time.Second}
			r.play(s)
			time.Sleep(c.delay + 150*ms)
			// Below 80 ms the buffer does not go, so this much cannot be made up.
			late := max(0, 80*ms-(500*ms+c.delay-c.device))
			got := r.pieces(s, c.delay+late)
			if len(got) != 1 {
				t.Fatalf("the sound is in %d pieces: %s", len(got), got)
			}
			got[0].wantInStep(t, 50*ms)
			// What comes too late for the device at the start is left out.
			if want := max(0, c.device-c.delay-late); (got[0].at - want).Abs() > 30*ms {
				t.Errorf("the first sound is of %s, want %s", got[0].at, want)
			}
			if got[0].end < 3990*ms {
				t.Errorf("the last sound is of %s", got[0].end)
			}
			r.noGaps()
		})
	}
}

// source/pcm steers by the average level of its buffer, which is lower than the
// level right after sound has come. That must not shift the sound.
func TestPlayerStaysInStep(t *testing.T) {
	t.Parallel()
	for name, chunk := range chunks {
		inTime(t, name, func(t *testing.T) {
			r := newRig(t, 160*ms, newCollector(58*ms))
			s := &video{gen: 1, length: 12 * time.Second, chunk: chunk}
			r.play(s)
			time.Sleep(200 * ms)
			got := r.pieces(s, 160*ms)
			t.Log(got)
			if len(got) != 1 {
				t.Fatal("not in one piece")
			}
			got[0].wantInStepIn(t, 12*ms, 11*time.Second, time.Hour)
			r.noGaps()
		})
	}
}

// chunks are the samples in one piece of sound.
var chunks = map[string]int{"AAC": 1024, "HE-AAC": 2048, "FLAC": 4096}

// The media helper sends a chunk when its first sample is due, not its last. A
// stream that went by the last would begin up to a chunk early, and people
// notice sound that is early.
func TestPlayerStartsInStep(t *testing.T) {
	t.Parallel()
	for name, chunk := range chunks {
		for _, from := range []time.Duration{0, 7 * ms, 14 * ms, 31 * ms} {
			inTime(t, name+" from "+from.String(), func(t *testing.T) {
				r := newRig(t, 160*ms, newCollector(58*ms))
				s := &video{gen: 1, length: 1500 * ms, soundFrom: from, chunk: chunk}
				r.play(s)
				time.Sleep(300 * ms)
				got := r.pieces(s, 160*ms)
				if len(got) != 1 {
					t.Fatal(got)
				}
				lo, hi := got[0].lateIn(0, time.Second)
				t.Logf("%s to %s late", lo, hi)
				if lo < -5*ms || hi > 40*ms {
					t.Errorf("the first second is %s to %s late", lo, hi)
				}
				r.noGaps()
			})
		}
	}
}

func TestPlayerLateTrack(t *testing.T) {
	t.Parallel()
	for _, delay := range []time.Duration{58 * ms, 250 * ms} {
		inTime(t, delay.String(), func(t *testing.T) {
			r := newRig(t, 160*ms, newCollector(delay))
			s := &video{gen: 1, length: 2 * time.Second, soundFrom: 500 * ms}
			r.play(s)
			time.Sleep(300 * ms)
			got := r.pieces(s, 160*ms)
			if len(got) != 1 || got[0].at > 502*ms || got[0].end < 1990*ms {
				t.Fatal(got)
			}
			got[0].wantInStep(t, 50*ms)
			r.noGaps()
		})
	}
}

func TestPlayerCorrects(t *testing.T) {
	t.Parallel()
	for name, length := range map[string]time.Duration{"too early": 150 * ms, "too late": -150 * ms} {
		inTime(t, name, func(t *testing.T) {
			r := newRig(t, 160*ms, newCollector(58*ms))
			// The picture stops, or jumps, and nobody says so.
			s := &video{gen: 1, length: 7 * time.Second, holds: []hold{{at: 2 * time.Second, length: length, say: ntmediabox.Playing}}}
			r.play(s)
			time.Sleep(200 * ms)
			var silence time.Duration
			got := r.pieces(s, 160*ms)
			t.Log(got)
			for i, p := range got {
				if i > 0 {
					silence += p.from.Sub(got[i-1].to)
				}
				if p.from.After(s.leaves(5 * time.Second)) {
					t.Errorf("a correction more than 3 s later")
				}
			}
			if len(got) < 2 {
				t.Fatal("nothing was corrected")
			}
			last := got[len(got)-1]
			if last.at > 5*time.Second || last.end < 6990*ms {
				t.Errorf("the last piece goes from %s to %s", last.at, last.end)
			}
			last.wantInStep(t, 50*ms)
			if length < 0 && silence > 20*ms {
				t.Errorf("%s of silence", silence)
			}
			r.noGaps()
		})
	}
}

func TestPlayerHolds(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, 160*ms, newCollector(58*ms))
		s := &video{gen: 1, length: 9 * time.Second, holds: []hold{
			{at: 1 * time.Second, length: 2 * time.Second, say: ntmediabox.Paused},
			{at: 4600 * ms, length: 400 * ms, say: ntmediabox.Buffering},
		}}
		r.play(s)
		time.Sleep(200 * ms)
		got := r.pieces(s, 160*ms)
		if len(got) < 3 {
			t.Fatal(got)
		}
		for i, h := range s.holds {
			if quiet := got[i+1].from.Sub(got[i].to); (quiet - h.length).Abs() > 50*ms {
				t.Errorf("silence for %s during a stop of %s", quiet, h.length)
			}
		}
		t.Log(got)
		for _, p := range got {
			// The device plays what it already has after the picture has stopped.
			p.wantInStep(t, 80*ms)
			p.wantInStepIn(t, 50*ms, 0, 800*ms)
			p.wantInStepIn(t, 50*ms, 4*time.Second, 4400*ms)
			p.wantInStepIn(t, 50*ms, 7600*ms, time.Hour)
		}
		if last := got[len(got)-1]; last.end < 8990*ms {
			t.Errorf("the last sound is of %s", last.end)
		}
		r.noGaps()
	})
}

func TestPlayerPlaysOut(t *testing.T) {
	t.Parallel()
	inTime(t, "two streams", func(t *testing.T) {
		r := newRig(t, 160*ms, newCollector(58*ms))
		one, two := &video{gen: 1, length: 2 * time.Second}, &video{gen: 2, length: 3 * time.Second}
		r.play(one)
		time.Sleep(100 * ms)
		r.play(two)
		time.Sleep(200 * ms)
		for _, s := range []*video{one, two} {
			got := r.pieces(s, 160*ms)
			if len(got) != 1 || got[0].at > 2*ms || got[0].end < s.length-10*ms {
				t.Fatalf("stream %d: %s", s.gen, got)
			}
			got[0].wantInStep(t, 50*ms)
		}
		r.noGaps()
	})
	inTime(t, "sound that outlasts the picture", func(t *testing.T) {
		r := newRig(t, 160*ms, newCollector(58*ms))
		one, two := &video{gen: 1, length: 2 * time.Second, soundTo: 2300 * ms}, &video{gen: 2, length: 2 * time.Second}
		r.play(one)
		r.play(two)
		time.Sleep(200 * ms)
		got := r.pieces(one, 160*ms)
		if len(got) != 1 || got[0].end < 2290*ms {
			t.Fatal(got)
		}
		// Its beginning would be heard at the same time, so it is left out.
		got = r.pieces(two, 160*ms)
		if len(got) != 1 || got[0].at > 350*ms || got[0].end < 1990*ms {
			t.Fatal(got)
		}
		got[0].wantInStep(t, 50*ms)
		r.noGaps()
	})
	inTime(t, "a short one", func(t *testing.T) {
		r := newRig(t, 160*ms, newCollector(58*ms))
		s := &video{gen: 1, length: 300 * ms}
		r.play(s)
		ended := time.Now()
		time.Sleep(700 * ms)
		got := r.pieces(s, 160*ms)
		if len(got) != 1 || got[0].at > 2*ms || got[0].end < 295*ms || got[0].from.Sub(ended) > 120*ms {
			t.Fatalf("%s, and it ended at %s", got, ended)
		}
	})
}

// A stream can be so short that it ends before it is due. It is heard to its
// end all the same, whatever follows.
func TestPlayerPlaysOutAShortOne(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, 160*ms, newCollector(58*ms))
		one, two := &video{gen: 1, length: 250 * ms}, &video{gen: 2, length: 2 * time.Second}
		r.play(one)
		ended := time.Now()
		r.play(two)
		time.Sleep(200 * ms)
		got := r.pieces(one, 160*ms)
		if len(got) != 1 || got[0].at > 2*ms || got[0].end < 245*ms || got[0].from.Sub(ended) > 120*ms {
			t.Errorf("%s, from %s after its end", got, got[0].from.Sub(ended))
		}
		got = r.pieces(two, 160*ms)
		if len(got) != 1 || got[0].at > 300*ms || got[0].end < 1990*ms {
			t.Fatal(got)
		}
		got[0].wantInStep(t, 50*ms)
		r.noGaps()
	})
}

func TestPlayerCuts(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, 160*ms, newCollector(58*ms))
		one, two := &video{gen: 1, length: 2 * time.Second, unended: true}, &video{gen: 2, length: 2 * time.Second}
		r.play(one)
		cut := time.Now()
		r.play(two)
		time.Sleep(200 * ms)
		got := r.pieces(one, 160*ms)
		if len(got) != 1 {
			t.Fatal(got)
		}
		if d := got[0].to.Sub(cut); d > (58+30)*ms {
			t.Errorf("the old stream is heard for another %s", d)
		}
		got = r.pieces(two, 160*ms)
		if len(got) != 1 || got[0].at > 2*ms {
			t.Fatal(got)
		}
		got[0].wantInStep(t, 50*ms)
	})
}

func (r *rig) waitFor(what string, limit time.Duration, ok func(st sound.State) bool) {
	r.t.Helper()
	for deadline := time.Now().Add(limit); ; time.Sleep(5 * ms) {
		if states := r.told(); len(states) > 0 && ok(states[len(states)-1].State) {
			return
		}
		if time.Now().After(deadline) {
			r.t.Fatalf("not %s after %s: %+v", what, limit, r.told())
		}
	}
}

func isPlaying(st sound.State) bool { return st.Phase == sound.Playing }

func failedWith(reason string) func(sound.State) bool {
	return func(st sound.State) bool { return st.Phase == sound.Failed && st.Reason == reason }
}

func TestPlayerDevice(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		dev := newCollector(58 * ms)
		r := newRig(t, 160*ms, dev)
		r.s.Open(1)
		time.Sleep(50 * ms)
		if dev.open() {
			t.Fatal("the device is open before a stream has sound")
		}
		r.s.Announce(ntmediabox.AudioState{Gen: 1, Rate: 48000, Channels: 1, MaxFrames: 4096})
		r.waitFor("playing", time.Second, func(st sound.State) bool { return isPlaying(st) && st.Delay == 58*ms })
		if !dev.open() {
			t.Fatal("the device is not open")
		}
		r.s.Stop(1)
		r.waitFor("idle", 1500*ms, func(st sound.State) bool { return st == sound.State{} })
		if dev.open() {
			t.Fatal("the device is still open")
		}

		dev.set(func() { dev.backend = "Null" })
		s := &video{gen: 2, length: 5 * time.Second}
		go func() {
			time.Sleep(1200 * ms)
			dev.set(func() { dev.backend = "Test" })
		}()
		go func() {
			r.waitFor("failed", 200*ms, failedWith("no sound device"))
			r.waitFor("playing", 3500*ms, isPlaying)
		}()
		r.play(s)
		time.Sleep(200 * ms)
		got := r.pieces(s, 160*ms)
		if len(got) != 1 || got[0].at > 4*time.Second || got[0].end < 4990*ms {
			t.Fatal(got)
		}
		got[0].wantInStep(t, 50*ms)

		r.s.Stop(2)
		dev.set(func() { dev.refuse = errors.New("no") })
		r.s.Announce(ntmediabox.AudioState{Gen: 3, Rate: 48000, Channels: 2, MaxFrames: 4096})
		r.waitFor("failed", time.Second, failedWith("no sound device"))
	})
}

func TestPlayerDeviceComesBack(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		dev := newCollector(58 * ms)
		r := newRig(t, 160*ms, dev)
		s := &video{gen: 1, length: 10 * time.Second}
		var back time.Time
		done := make(chan struct{})
		go func() {
			defer close(done)
			time.Sleep(2 * time.Second)
			dev.set(func() { dev.still = true })
			gone := time.Now()
			r.waitFor("failed", 1500*ms, failedWith("the sound device stopped"))
			time.Sleep(time.Until(gone.Add(5 * time.Second)))
			dev.set(func() { dev.still = false })
			back = time.Now()
			r.waitFor("playing", 1500*ms, isPlaying)
		}()
		r.play(s)
		<-done
		time.Sleep(200 * ms)
		got := r.pieces(s, 160*ms)
		if len(got) != 2 {
			t.Fatal(got)
		}
		got[1].wantInStep(t, 50*ms)
		if d := got[1].from.Sub(back); d > time.Second || d < 0 {
			t.Errorf("sound comes back after %s", d)
		}
	})
}

// A device may take long to come back, as with Bluetooth, and the player cannot
// do anything meanwhile. It must not play what was missed, and the browser must
// not take it for dead, which would be for good.
func TestPlayerDeviceReopens(t *testing.T) {
	t.Parallel()
	for _, takes := range []time.Duration{40 * ms, 300 * ms, 700 * ms, time.Second, 3 * time.Second, 6 * time.Second, 9 * time.Second} {
		inTime(t, takes.String(), func(t *testing.T) {
			dev := newCollector(58 * ms)
			r := newRig(t, 160*ms, dev)
			s := &video{gen: 1, length: takes + 4*time.Second}
			var back time.Time
			done, pressed := make(chan struct{}), make(chan struct{})
			go func() {
				defer close(done)
				time.Sleep(1100 * ms) // just after the player has looked at the delay
				go func() {           // a volume key is held down
					defer close(pressed)
					for until := time.Now().Add(takes); time.Now().Before(until); time.Sleep(30 * ms) {
						r.s.SetGain(1)
					}
				}()
				dev.set(func() { dev.setDelayLocked(180 * ms) }) // it is another one
				dev.reopen(takes, 30*ms)
				back = time.Now()
			}()
			r.play(s)
			<-done
			<-pressed
			time.Sleep(200 * ms)
			got := r.pieces(s, 160*ms)
			t.Logf("back after %s: %s", back.Sub(s.started), got)
			var in time.Duration // how long after that the sound is in step
			for _, p := range got {
				if p.from.Before(back) {
					continue
				}
				if lo, hi := p.lateIn(0, time.Hour); lo < -50*ms || hi > 50*ms {
					if d := p.to.Sub(p.from); d > 100*ms {
						t.Errorf("%s of sound that is %s to %s late", d, lo, hi)
					}
				} else if in == 0 {
					in = p.from.Sub(back)
				}
			}
			if in == 0 || in > time.Second {
				t.Errorf("sound is back in step after %s", in)
			}
			if last := got[len(got)-1]; last.end < s.length-10*ms {
				t.Errorf("the last sound is of %s", last.end)
			}
			r.noGaps()
		})
	}
}

// A stream can end while the device is away. The next one must not wait for
// what nobody could hear.
func TestPlayerDeviceReopensAtAnEnd(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		dev := newCollector(58 * ms)
		r := newRig(t, 160*ms, dev)
		one, two := &video{gen: 1, length: 2200 * ms}, &video{gen: 2, length: 3 * time.Second}
		back := make(chan time.Time, 1)
		go func() {
			time.Sleep(1500 * ms)
			dev.reopen(850*ms, 0)
			back <- time.Now()
		}()
		r.play(one)
		r.play(two)
		time.Sleep(200 * ms)
		there := <-back
		got := r.pieces(one, 160*ms)
		t.Log(got)
		if last := got[len(got)-1]; last.to.After(one.leaves(one.length + 240*ms)) {
			t.Errorf("the ended stream is heard until %s after the device is back", last.to.Sub(there))
		}
		got = r.pieces(two, 160*ms)
		t.Log(got)
		if len(got) != 1 || got[0].from.Sub(there) > 200*ms || got[0].end < 2990*ms {
			t.Fatalf("the device is back at %s: %s", there.Sub(two.started), got)
		}
		got[0].wantInStep(t, 50*ms)
	})
}

// The player may not get to run for a moment, while the device plays on.
func TestPlayerSlowMoment(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		dev := newCollector(58 * ms)
		r := newRig(t, 160*ms, dev)
		s := &video{gen: 1, length: 4 * time.Second}
		go func() {
			time.Sleep(1500 * ms)
			dev.hold(350*ms, func() {})
		}()
		r.play(s)
		time.Sleep(200 * ms)
		got := r.pieces(s, 160*ms)
		if len(got) != 1 {
			t.Fatal(got)
		}
		got[0].wantInStep(t, 50*ms)
		r.noGaps()
	})
}

func TestPlayerStates(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		dev := newCollector(58 * ms)
		r := newRig(t, 160*ms, dev)
		s := &video{gen: 1, length: 5 * time.Second, holds: []hold{{at: 1500 * ms, length: time.Second, say: ntmediabox.Playing}}}
		stop := make(chan struct{})
		go func() {
			for i := 0; ; i++ {
				select {
				case <-stop:
					return
				case <-time.After(70 * ms):
					dev.set(func() { dev.setDelayLocked(time.Duration(58+i%2*20) * ms) })
				}
			}
		}()
		r.play(s)
		close(stop)
		states := r.told()
		for i, st := range states {
			if i > 0 && st.at.Sub(states[i-1].at) < 990*ms {
				t.Errorf("two states within %s", st.at.Sub(states[i-1].at))
			}
		}
		if last := states[len(states)-1]; last.Gaps != 1 {
			t.Errorf("%d gaps in %+v", last.Gaps, states)
		}
		time.Sleep(200 * ms)
		// Once sound has run out, it comes back at its right place.
		got := r.pieces(s, 160*ms)
		got[len(got)-1].wantInStep(t, 80*ms)
	})
}
