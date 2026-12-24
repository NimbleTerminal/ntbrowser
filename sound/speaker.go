// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

package sound

import (
	"io"
	"math"
	"sync"
	"time"

	"nimbleterminal.dev/ntmediabox"
)

const (
	maxWaitingChunks   = 64  // then new ones are dropped
	maxWaitingMessages = 192 // then all are, which only a stuck helper can cause
	writeTimeout       = 2 * time.Second
)

// Options configure a Speaker.
type Options struct {
	Delay time.Duration
	// Notify gets the helper's state when it changes, on a goroutine of its
	// own. While it takes its time, only the newest state is kept for it.
	Notify func(State)
}

// Speaker sends the sound of the current stream to the helper. None of its
// methods waits: when the helper is slow sound is lost, and when it is gone
// they do nothing. Nor do they on a nil Speaker, which is one without a helper.
//
// A stream is named by its ntmediabox generation. What comes for an older one
// is ignored. A status may have a newer number than its stream, because seeking
// or choosing a track counts up too.
type Speaker struct {
	conn   io.ReadWriteCloser
	notify func(State)

	mu   sync.Mutex
	wake sync.Cond // there is something to write, or news, or it is over
	over bool

	gen     uint64 // the newest stream
	stopped bool   // it was stopped, and nothing more is taken for it
	open    bool   // the helper has been told about its sound, and not of an end
	ended   bool   // its sound has ended, or it has none
	playing bool

	// What is to be written. The first three overtake the queue, and only the
	// newest of each is kept. The queue has a stream's start, chunks and end.
	setup, closing, cut, gain []byte
	play                      bool // whether playing is to be told, once told is gen
	told                      uint64
	queue                     []queued
	chunks                    int // of the queue

	news *State // not yet passed to notify
}

type queued struct {
	kind Kind
	gen  uint64
	b    []byte
}

// New starts talking to a helper over conn, which belongs to the Speaker from
// then on.
func New(conn io.ReadWriteCloser, o Options) *Speaker {
	s := &Speaker{conn: conn, notify: o.Notify, setup: setupMessage(o.Delay)}
	s.wake.L = &s.mu
	go s.write()
	go s.read()
	if s.notify != nil {
		go s.tell()
	}
	return s
}

// Open says that gen is the newest stream. One before it that has not ended is
// cut off.
func (s *Speaker) Open(gen uint64) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.openLocked(gen)
}

func (s *Speaker) openLocked(gen uint64) {
	if s.over || gen <= s.gen {
		return
	}
	s.cutLocked()
	s.gen, s.stopped, s.ended, s.playing = gen, false, false, false
}

// cutLocked drops the current stream's sound, unless it has ended: then what is
// left of it may still be heard.
func (s *Speaker) cutLocked() {
	if !s.open {
		return
	}
	s.open, s.play = false, false
	s.queue, s.chunks = nil, 0
	s.cut = frame(byte(Cut), 0)
	s.wake.Broadcast()
}

// Announce says what sound a stream has, or that it has no more.
func (s *Speaker) Announce(st ntmediabox.AudioState) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.openLocked(st.Gen) // word of the stream itself may come after this
	if s.over || st.Gen != s.gen || s.stopped || s.ended || s.open && st.Channels != 0 {
		return
	}
	if st.Channels == 0 {
		s.endLocked()
		return
	}
	s.open, s.play = true, s.playing
	s.pushLocked(OpenStream, openMessage(st.Gen, st.Channels))
}

// Chunk takes some of a stream's sound. It copies the samples.
func (s *Speaker) Chunk(c ntmediabox.AudioChunk) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.over || c.Gen != s.gen || !s.open || s.chunks >= maxWaitingChunks {
		return
	}
	s.pushLocked(Chunk, soundMessage(c))
}

// Status takes the state of the player.
func (s *Speaker) Status(st ntmediabox.Status) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.over || st.Gen < s.gen || s.stopped || s.ended {
		return
	}
	switch st.State {
	case ntmediabox.Ended:
		s.endLocked()
		return
	case ntmediabox.Failed:
		s.cutLocked()
		s.ended = true
		return
	}
	playing := st.State == ntmediabox.Playing
	if playing != s.playing {
		s.playing = playing
		if s.open {
			s.play = true
			s.wake.Broadcast()
		}
	}
}

func (s *Speaker) endLocked() {
	s.ended = true
	if s.open {
		s.open = false
		s.pushLocked(End, endMessage(s.gen))
	}
}

func (s *Speaker) pushLocked(kind Kind, b []byte) {
	if len(s.queue) >= maxWaitingMessages {
		s.queue, s.chunks = nil, 0
		s.cut = frame(byte(Cut), 0)
		if kind != OpenStream { // it is about a stream that is lost now
			s.open, s.play, s.ended = false, false, true
			return
		}
	}
	if kind == Chunk {
		s.chunks++
	}
	s.queue = append(s.queue, queued{kind: kind, gen: s.gen, b: b})
	s.wake.Broadcast()
}

// SetGain sets the volume, from 0 to 1.
func (s *Speaker) SetGain(g float64) {
	if s == nil {
		return
	}
	if !(g > 0) { // also not a number
		g = 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.over {
		s.gain = gainMessage(uint16(math.Round(min(g, 1) * fullGain)))
		s.wake.Broadcast()
	}
}

// Stop has the helper close its device. What still comes for gen or an older
// stream is ignored.
func (s *Speaker) Stop(gen uint64) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.over || gen < s.gen {
		return
	}
	s.gen = gen
	if s.stopped {
		return
	}
	s.stopped, s.open, s.play = true, false, false
	s.queue, s.chunks, s.cut = nil, 0, nil
	s.closing = frame(byte(CloseDevice), 0)
	s.wake.Broadcast()
}

// Close ends the connection, and with it the helper.
func (s *Speaker) Close() error {
	if s != nil {
		s.finish(nil)
	}
	return nil
}

// finish ends everything. last is what notify gets to hear about it.
func (s *Speaker) finish(last *State) {
	s.mu.Lock()
	first := !s.over
	if first {
		s.over, s.news = true, last
		s.queue, s.chunks = nil, 0
		s.wake.Broadcast()
	}
	s.mu.Unlock()
	if first {
		_ = s.conn.Close()
	}
}

func (s *Speaker) died() { s.finish(&State{Phase: Failed, Reason: "ntbrowser-sound stopped"}) }

func (s *Speaker) write() {
	for {
		b := s.next()
		if b == nil {
			return
		}
		// Not every connection has deadlines.
		stuck := time.AfterFunc(writeTimeout, func() {
			s.finish(&State{Phase: Failed, Reason: "ntbrowser-sound stopped responding"})
		})
		_, err := s.conn.Write(b)
		stuck.Stop()
		if err != nil {
			s.died()
			return
		}
	}
}

// next waits for the next message to write. nil: it is over.
func (s *Speaker) next() []byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	for !s.over {
		for _, newest := range []*[]byte{&s.setup, &s.closing, &s.cut, &s.gain} {
			if b := *newest; b != nil {
				*newest = nil
				return b
			}
		}
		if s.play && s.told == s.gen {
			s.play = false
			return playMessage(s.gen, s.playing)
		}
		if len(s.queue) > 0 {
			q := s.queue[0]
			s.queue[0].b = nil
			s.queue = s.queue[1:]
			switch q.kind {
			case OpenStream:
				s.told = q.gen
			case Chunk:
				s.chunks--
			}
			return q.b
		}
		s.wake.Wait()
	}
	return nil
}

func (s *Speaker) read() {
	for {
		st, err := readState(s.conn)
		if err != nil {
			s.died()
			return
		}
		s.mu.Lock()
		if !s.over {
			s.news = &st
			s.wake.Broadcast()
		}
		s.mu.Unlock()
	}
}

func (s *Speaker) tell() {
	for {
		s.mu.Lock()
		for s.news == nil && !s.over {
			s.wake.Wait()
		}
		news := s.news
		s.news = nil
		s.mu.Unlock()
		if news == nil {
			return
		}
		s.notify(*news)
	}
}
