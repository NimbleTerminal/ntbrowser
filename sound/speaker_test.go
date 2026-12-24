// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

package sound

import (
	"fmt"
	"net"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"nimbleterminal.dev/ntmediabox"
)

func show(c Command) string {
	switch c.Kind {
	case Setup:
		return fmt.Sprintf("setup %s", c.Delay)
	case OpenStream:
		return fmt.Sprintf("open %d with %d", c.Gen, c.Channels)
	case Chunk:
		return fmt.Sprintf("chunk of %d at %s: %d×%d %v", c.Gen, c.PTS, len(c.Samples), c.Channels, c.Samples[:min(4, len(c.Samples))])
	case Play:
		return fmt.Sprintf("play %d %v", c.Gen, c.On)
	case End:
		return fmt.Sprintf("end %d", c.Gen)
	case Cut:
		return "cut"
	case Gain:
		return fmt.Sprintf("gain %.2f", c.Gain)
	case CloseDevice:
		return "close"
	}
	return fmt.Sprintf("kind %d", c.Kind)
}

// rig is a Speaker with a test in the helper's place.
type rig struct {
	t      *testing.T
	s      *Speaker
	helper net.Conn
	got    chan string

	mu     sync.Mutex
	states []State
}

func newRig(t *testing.T) *rig {
	t.Helper()
	a, b := net.Pipe()
	r := &rig{t: t, helper: b, got: make(chan string, 100000)}
	r.s = New(a, Options{Delay: DefaultDelay, Notify: func(st State) {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.states = append(r.states, st)
	}})
	t.Cleanup(func() { _ = r.s.Close(); _ = b.Close() })
	return r
}

// listen reads what the Speaker sends, as the helper does.
func (r *rig) listen() *rig {
	go func() {
		in := NewReader(r.helper)
		for {
			c, err := in.Next()
			if err != nil {
				r.got <- "error: " + err.Error()
				return
			}
			r.got <- show(c)
		}
	}()
	return r
}

// want waits for exactly these messages, and for no other in between.
func (r *rig) want(messages ...string) {
	r.t.Helper()
	for i, w := range messages {
		select {
		case got := <-r.got:
			if !strings.HasPrefix(got, w) {
				r.t.Fatalf("message %d is %q, want %q", i, got, w)
			}
		case <-time.After(5 * time.Second):
			r.t.Fatalf("message %d never came: %q", i, w)
		}
	}
}

// nothing checks that nothing else has been sent, with a message that is known
// to come last.
func (r *rig) nothing() {
	r.t.Helper()
	r.s.SetGain(0.25)
	r.want("gain 0.25")
	r.s.SetGain(1)
	r.want("gain 1.00")
}

func (r *rig) wantStates(want ...State) {
	r.t.Helper()
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(time.Millisecond) {
		r.mu.Lock()
		got := slices.Clone(r.states)
		r.mu.Unlock()
		if slices.Equal(got, want) {
			break
		}
		if len(got) > len(want) || time.Now().After(deadline) {
			r.t.Fatalf("states %+v, want %+v", got, want)
		}
	}
	time.Sleep(20 * time.Millisecond)
	r.mu.Lock()
	defer r.mu.Unlock()
	if !slices.Equal(r.states, want) {
		r.t.Fatalf("states %+v, want %+v", r.states, want)
	}
}

func has(gen uint64) ntmediabox.AudioState {
	return ntmediabox.AudioState{Gen: gen, Rate: 48000, Channels: 2, MaxFrames: 4096}
}

func chunk(gen, seq uint64) ntmediabox.AudioChunk {
	return ntmediabox.AudioChunk{Gen: gen, Seq: seq, PTS: time.Duration(seq) * 20 * time.Millisecond, Channels: 2, Samples: []int16{int16(seq), 2, 3, 4}}
}

func status(gen uint64, s ntmediabox.State) ntmediabox.Status {
	return ntmediabox.Status{Gen: gen, State: s}
}

func TestSpeakerCommands(t *testing.T) {
	r := newRig(t).listen()
	r.want("setup 160ms")
	s := r.s
	s.Open(1)
	s.Status(status(1, ntmediabox.Loading))
	r.nothing() // nothing is known about its sound yet
	s.Announce(has(1))
	r.want("open 1 with 2")
	s.Status(status(1, ntmediabox.Playing))
	r.want("play 1 true")
	s.Status(status(1, ntmediabox.Playing))
	r.nothing()
	samples := chunk(1, 1)
	s.Chunk(samples)
	samples.Samples[0] = 99 // it was copied
	r.want("chunk of 1 at 20ms: 4×2 [1 2 3 4]")
	for _, off := range []ntmediabox.State{ntmediabox.Buffering, ntmediabox.Paused, ntmediabox.Loading} {
		s.Status(status(1, off))
		r.want("play 1 false")
		s.Status(status(2, ntmediabox.Playing)) // a seek or a track raises the number
		r.want("play 1 true")
	}
	s.Chunk(chunk(1, 2))
	s.Status(status(1, ntmediabox.Ended))
	r.want("chunk of 1", "end 1")
	s.Status(status(1, ntmediabox.Ended))
	s.Status(status(1, ntmediabox.Playing))
	s.Chunk(chunk(1, 3))
	r.nothing()

	// The next stream leaves the end of the last one alone.
	s.Open(5)
	s.Status(status(5, ntmediabox.Playing)) // before the sound is announced
	r.nothing()
	s.Announce(has(5))
	r.want("open 5 with 2", "play 5 true")
	s.Announce(has(5))
	r.nothing()

	// One that has not ended is cut.
	s.Open(6)
	r.want("cut")
	s.Open(6)
	r.nothing()
	s.Open(7) // of 6 there is nothing to cut
	r.nothing()
	s.Announce(ntmediabox.AudioState{Gen: 7, Rate: 48000, Channels: 1, MaxFrames: 4096})
	r.want("open 7 with 1")
	s.Status(status(7, ntmediabox.Failed))
	r.want("cut")
	s.Status(status(7, ntmediabox.Playing))
	s.Chunk(chunk(7, 9))
	r.nothing()
	s.Open(8)
	r.nothing()
}

// When the sound of a stream breaks off, what has come is still played.
func TestSpeakerSoundBreaksOff(t *testing.T) {
	r := newRig(t).listen()
	r.want("setup")
	r.s.Open(1)
	r.s.Announce(has(1))
	r.want("open 1")
	r.s.Chunk(chunk(1, 1))
	r.s.Announce(ntmediabox.AudioState{Gen: 1, Reason: "broken"})
	r.want("chunk of 1", "end 1")
	r.s.Status(status(1, ntmediabox.Playing))
	r.nothing()
	r.s.Open(2)
	r.nothing()
	r.s.Announce(ntmediabox.AudioState{Gen: 2}) // it has none
	r.s.Status(status(2, ntmediabox.Playing))
	r.nothing()
}

func TestSpeakerIgnoresOldStreams(t *testing.T) {
	r := newRig(t).listen()
	r.want("setup")
	s := r.s
	s.Open(5)
	s.Announce(has(4))
	s.Chunk(chunk(4, 1))
	s.Status(status(4, ntmediabox.Ended))
	s.Open(4)
	s.Stop(4)
	r.nothing()
	s.Announce(has(5))
	r.want("open 5")
	s.Announce(ntmediabox.AudioState{Gen: 4})
	s.Chunk(chunk(4, 2))
	s.Status(status(4, ntmediabox.Playing))
	s.Stop(4)
	r.nothing()
	s.Stop(5)
	r.want("close")
	s.Announce(has(5))
	s.Chunk(chunk(5, 1))
	s.Status(status(5, ntmediabox.Playing))
	s.Open(5)
	s.Stop(7) // the helper's device is closed already
	s.Announce(has(6))
	r.nothing()
	// The sound of the next stream may come before word that it was opened.
	s.Announce(has(8))
	s.Chunk(chunk(8, 1))
	r.want("open 8", "chunk of 8")
	s.Open(8)
	s.Status(status(8, ntmediabox.Playing))
	r.want("play 8 true")
}

func TestSpeakerNeverWaits(t *testing.T) {
	r := newRig(t) // and nobody listens
	start := time.Now()
	for i := range 10000 {
		gen := uint64(i + 1)
		r.s.Open(gen)
		r.s.Announce(has(gen))
		r.s.Status(status(gen, ntmediabox.Playing))
		r.s.SetGain(float64(i) / 10000)
		r.s.Chunk(chunk(gen, 1))
		if i%2 == 0 {
			r.s.Status(status(gen, ntmediabox.Ended))
		}
		if i%5000 == 4999 {
			r.s.Stop(gen)
		}
	}
	r.s.Open(20000)
	r.s.Announce(has(20000))
	for i := range 10000 {
		r.s.Chunk(chunk(20000, uint64(i+1)))
	}
	if d := time.Since(start); d > 100*time.Millisecond {
		t.Errorf("the calls took %s", d)
	}
	r.s.mu.Lock()
	chunks, all := r.s.chunks, len(r.s.queue)
	r.s.mu.Unlock()
	if chunks > 64 || all > 200 {
		t.Errorf("%d chunks and %d messages wait", chunks, all)
	}
	r.wantStates(State{Phase: Failed, Reason: "ntbrowser-sound stopped responding"})
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("noticed after %s", d)
	}
	r.s.Chunk(chunk(20000, 20000))
	r.s.mu.Lock()
	defer r.s.mu.Unlock()
	if len(r.s.queue) != 0 {
		t.Error("messages are still kept for a dead helper")
	}
}

func TestSpeakerDies(t *testing.T) {
	r := newRig(t).listen()
	r.want("setup")
	r.s.Open(1)
	r.s.Announce(has(1))
	r.want("open 1")
	_ = r.helper.Close()
	r.wantStates(State{Phase: Failed, Reason: "ntbrowser-sound stopped"})
	start := time.Now()
	for i := range 1000 {
		r.s.Open(uint64(i + 2))
		r.s.Announce(has(uint64(i + 2)))
		r.s.Chunk(chunk(uint64(i+2), 1))
		r.s.Status(status(uint64(i+2), ntmediabox.Playing))
		r.s.SetGain(0)
		r.s.Stop(uint64(i + 2))
	}
	if d := time.Since(start); d > 50*time.Millisecond {
		t.Errorf("the calls took %s", d)
	}
	r.wantStates(State{Phase: Failed, Reason: "ntbrowser-sound stopped"})
}

// Closing is not dying: nobody asks for the reason any more.
func TestSpeakerClose(t *testing.T) {
	r := newRig(t).listen()
	r.want("setup")
	if err := r.s.Close(); err != nil {
		t.Fatal(err)
	}
	_ = r.s.Close()
	r.s.Open(1)
	r.s.Announce(has(1))
	r.want("error")
	r.wantStates()
}

func TestSpeakerGainIsNewestOnly(t *testing.T) {
	r := newRig(t)
	go func() {
		in := NewReader(r.helper)
		for {
			c, err := in.Next()
			if err != nil {
				return
			}
			r.got <- show(c)
			time.Sleep(20 * time.Millisecond)
		}
	}()
	for i := range 100000 {
		r.s.SetGain(float64(i%100) / 200)
	}
	r.s.SetGain(0.75)
	n := 0
	for last := ""; last != "gain 0.75"; n++ {
		select {
		case last = <-r.got:
		case <-time.After(5 * time.Second):
			t.Fatalf("the last of %d messages is %q", n, last)
		}
	}
	if n > 10 {
		t.Errorf("%d messages", n)
	}
	for _, g := range []struct {
		set  float64
		want string
	}{{-1, "gain 0.00"}, {7, "gain 1.00"}} {
		r.s.SetGain(g.set)
		r.want(g.want)
	}
}

func TestSpeakerStates(t *testing.T) {
	r := newRig(t).listen()
	r.want("setup")
	playing := State{Phase: Playing, Delay: 58 * time.Millisecond}
	if err := WriteState(r.helper, playing); err != nil {
		t.Fatal(err)
	}
	r.wantStates(playing)
	lost := State{Phase: Failed, Reason: "no sound device"}
	if err := WriteState(r.helper, lost); err != nil {
		t.Fatal(err)
	}
	r.wantStates(playing, lost)
	if err := WriteState(r.helper, playing); err != nil { // it has come back
		t.Fatal(err)
	}
	r.wantStates(playing, lost, playing)
}

// Someone who takes long over a state misses those in between.
func TestSpeakerTellsTheNewestState(t *testing.T) {
	a, b := net.Pipe()
	defer b.Close()
	first, goOn, seen := make(chan struct{}), make(chan struct{}), make(chan State, 100)
	s := New(a, Options{Notify: func(st State) {
		if st.Gaps == 0 {
			close(first)
			<-goOn
		}
		seen <- st
	}})
	defer s.Close()
	go func() { _, _ = NewReader(b).Next() }()
	for i := range 50 {
		if err := WriteState(b, State{Phase: Playing, Gaps: i}); err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			<-first
		}
	}
	for s.pendingGaps() != 49 {
		time.Sleep(time.Millisecond)
	}
	close(goOn)
	<-seen
	if st := <-seen; st.Gaps != 49 {
		t.Fatalf("the second state is %+v", st)
	}
}

func (s *Speaker) pendingGaps() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.news == nil {
		return -1
	}
	return s.news.Gaps
}

func TestSpeakerStateIsChecked(t *testing.T) {
	for name, bad := range map[string][]byte{
		"phase":  message(1, uint8(9), uint16(0), uint32(0)),
		"reason": message(1, uint8(2), uint16(0), uint32(0), make([]byte, 1025)),
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t).listen()
			r.want("setup")
			go func() { _, _ = r.helper.Write(bad) }()
			r.wantStates(State{Phase: Failed, Reason: "ntbrowser-sound stopped"})
		})
	}
}

// Without a helper there is a nil Speaker, and nobody has to ask.
func TestNoSpeaker(t *testing.T) {
	var s *Speaker
	s.Open(1)
	s.Announce(ntmediabox.AudioState{Gen: 1, Channels: 2})
	s.Chunk(ntmediabox.AudioChunk{Gen: 1})
	s.Status(ntmediabox.Status{Gen: 1})
	s.SetGain(1)
	s.Stop(1)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
}
