// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

package main

import (
	"io"
	"slices"
	"time"

	"nimbleterminal.dev/ntaudio/source/pcm"
	"nimbleterminal.dev/ntbrowser/sound"
)

const (
	tick = 5 * time.Millisecond
	// turn is how often the media helper sends what is due.
	turn = time.Second / 30
	// settled: when no chunk has come for so long, all have come that belong
	// together.
	settled = 8 * time.Millisecond
	// lateStart is how late a stream may start without being shortened.
	lateStart = 20 * time.Millisecond
	// ease is how long source/pcm gets to start with what it has been given.
	ease = 50 * time.Millisecond
	// maxCorrection: when it is off by more than this, the buffer is emptied and
	// filled again.
	maxCorrection = 500 * time.Millisecond
	// pictureAge is how far the media helper's clock is behind on average: it
	// shows when the last picture was due.
	pictureAge  = 20 * time.Millisecond
	maxWaiting  = 2 * time.Second // sound of a stream that has not started
	capacity    = 4 * time.Second
	stateEvery  = time.Second
	maxCommands = 1024 // that wait while the player is busy with the device
	maxChunks   = 256  // of these; five seconds of sound with most codecs
)

// command is a message, and when it came. The player may be busy with the
// device then, and a stream's start goes by when its sound came.
type command struct {
	sound.Command
	at time.Time
}

// player plays the sound of streams so that it is heard when it should be: the
// media helper sends it sound.Lead before its picture, and it is heard
// sound.Options.Delay after that. In between it waits in src, for as long as is
// left after the device's own delay.
//
// One goroutine owns it (run). Only src is shared, with the device.
type player struct {
	open  func() device
	tell  func(sound.State)
	delay time.Duration // that it is heard after its picture
	src   *pcm.Source
	epoch uint64 // of src's content
	fed   int    // frames given to src in this epoch

	dev         device
	retry       time.Time // when to try to open it again
	still       bool      // it takes no samples
	played      uint64
	moved       time.Time // when played last changed
	reopens     uint64
	opened      time.Time // when the device was last opened, or opened again
	looked      time.Time
	delayLooked time.Time
	target      time.Duration // how much sound should wait in src
	state, last sound.State
	lastAt      time.Time

	streams   []*stream // the first is in src, or will be next
	level     level
	arrived   time.Time     // when a chunk last came
	length    time.Duration // of that chunk
	unjudged  bool          // and the buffer has not been looked at since
	holdUntil time.Time     // to correct a buffer that is too empty
	easeUntil time.Time
	underruns uint64
}

// stream is the sound of one video. It waits outside src until it is due,
// because src can leave nothing out at its start, and while the end of the one
// before is still in there.
type stream struct {
	channels int
	line     timeline
	waiting  []int16 // stereo
	started  bool    // it is in src
	ended    bool    // nothing more comes, and the rest may be heard

	// Its clock stands still while the picture does.
	on    bool
	ran   time.Duration
	since time.Time

	due     bool // startAt is known
	startAt time.Duration
}

func (s *stream) clock(now time.Time) time.Duration {
	if s.on {
		return s.ran + now.Sub(s.since)
	}
	return s.ran
}

func newPlayer(open func() device, tell func(sound.State)) *player {
	src, err := pcm.New(pcm.Config{
		SampleRate: sampleRate, Channels: 2, EngineRate: sampleRate,
		JitterBuffer: sound.Lead, BufferCapacity: capacity,
	})
	if err != nil {
		panic(err) // the numbers above are wrong
	}
	return &player{open: open, tell: tell, src: src}
}

// run plays what the browser sends until it closes the connection.
func (p *player) run(r *sound.Reader) error {
	defer p.closeDevice()
	commands := make(chan command, maxCommands)
	var failed error
	go func() {
		defer close(commands)
		for {
			c, err := r.Next()
			if err != nil {
				if err != io.EOF {
					failed = err
				}
				return
			}
			// The device can keep the player for seconds, while it is opened or
			// closed. If nobody read the connection for so long, the browser
			// would take this helper for dead.
			switch {
			case c.Kind == sound.Gain:
				p.src.SetGain(float32(c.Gain))
				continue
			case c.Kind == sound.Chunk && len(commands) >= maxChunks:
				continue // it is too late when the device is there again
			}
			c.Samples = slices.Clone(c.Samples)
			commands <- command{c, time.Now()}
		}
	}()
	ticker := time.NewTicker(tick)
	defer ticker.Stop()
	for {
		ticks := ticker.C
		if p.dev == nil && len(p.streams) == 0 && p.state == p.last {
			ticks = nil // nothing can change by itself
		}
		select {
		case c, ok := <-commands:
			if !ok {
				return failed
			}
			p.do(c)
		case <-ticks:
			p.tick(time.Now())
		}
	}
}

func (p *player) do(c command) {
	var s *stream
	if n := len(p.streams); n > 0 {
		s = p.streams[n-1]
	}
	switch c.Kind {
	case sound.Setup:
		p.delay = c.Delay
	case sound.OpenStream:
		if s != nil && !s.ended {
			p.cut()
		}
		p.streams = append(p.streams, &stream{channels: c.Channels})
		if p.dev == nil && !c.at.Before(p.retry) {
			p.openDevice()
		}
	case sound.Chunk:
		if s != nil && !s.ended && !p.deaf() {
			p.chunk(s, c)
		}
	case sound.Play:
		if s != nil && s.on != c.On {
			s.ran, s.since, s.on = s.clock(c.at), c.at, c.On
			p.level.reset(time.Time{})
			p.pause(c.at)
		}
	case sound.End:
		if s != nil {
			s.ended = true
			if !s.started && c.at.Before(p.opened) {
				p.streams = p.streams[:len(p.streams)-1] // nobody could hear it
			} else if s.started {
				p.src.MarkEOF()
			} else if at := s.clock(c.at); !s.due || s.startAt > at {
				s.due, s.startAt = true, at
			}
			p.level.reset(time.Time{})
			p.pause(c.at)
		}
	case sound.Cut:
		p.cut()
	case sound.CloseDevice:
		p.cut()
		p.closeDevice()
		p.retry = time.Time{}
		p.state = sound.State{}
	}
}

// deaf reports that nothing can be heard now, so nothing is kept.
func (p *player) deaf() bool { return p.dev == nil || p.still }

func (p *player) cut() {
	p.streams = nil
	p.empty()
}

// empty throws away what is in src.
func (p *player) empty() {
	p.epoch++
	p.fed = 0
	p.src.Flush(p.epoch)
	p.holdUntil, p.easeUntil = time.Time{}, time.Time{}
	p.level.reset(time.Time{})
	p.pause(time.Now())
}

// refill lets the streams that still get sound begin anew with what comes next.
func (p *player) refill() {
	p.streams = slices.DeleteFunc(p.streams, func(s *stream) bool { return s.ended })
	for _, s := range p.streams {
		s.restart()
	}
	p.empty()
}

func (s *stream) restart() {
	s.line, s.waiting, s.started, s.due = timeline{}, nil, false, false
}

// chunk takes sound of the newest stream.
func (p *player) chunk(s *stream, c command) {
	p.lookForGaps()
	frames := len(c.Samples) / c.Channels
	silence, skip, fresh := s.line.place(c.PTS, frames)
	if fresh && (s.started || len(s.waiting) > 0) {
		p.beginAgain(s)
		s.line.place(c.PTS, frames)
	}
	p.arrived, p.length, p.unjudged = c.at, timeOf(frames), true
	samples := make([]int16, 2*silence, 2*(silence+frames-skip))
	for i := skip; i < frames; i++ {
		samples = append(samples, c.Samples[i*c.Channels], c.Samples[(i+1)*c.Channels-1])
	}
	if s.started {
		p.feed(s, samples)
		return
	}
	s.waiting = append(s.waiting, samples...)
	// From now on the oldest has to wait until the buffer would have been full.
	have := timeOf(len(s.waiting) / 2)
	if at := s.clock(c.at) + p.target + ahead(p.length) - have; !s.due || at < s.startAt {
		s.due, s.startAt = true, at
	}
	if have > maxWaiting {
		s.restart()
	}
}

// ahead is how far the end of a chunk of some length is ahead of where the
// buffer should end, on average, when it comes. A chunk is sent when its first
// sample is sound.Lead ahead of its picture, or later by up to a turn, or up to
// the chunk's own length when several come in each turn.
func ahead(chunk time.Duration) time.Duration { return chunk - min(chunk, turn)/2 }

// inStep is how much src holds when its sound is in step: just after a chunk has
// come, and on average.
func (p *player) inStep() (full, average time.Duration) {
	full = p.target + ahead(p.length) - pictureAge
	return full, full - max(p.length, turn)/2
}

// beginAgain drops what there is of a stream.
func (p *player) beginAgain(s *stream) {
	if s.started {
		p.empty()
	}
	s.restart()
}

// feed gives samples to src.
func (p *player) feed(s *stream, samples []int16) {
	const most = 2 * 4096
	for len(samples) > 0 {
		part := samples[:min(most, len(samples))]
		ok, err := p.src.WriteInt16(part, pcm.ChunkMeta{Generation: p.epoch, PTS: timeOf(p.fed)})
		if !ok || err != nil { // it is full, which is seconds more than it should be
			p.beginAgain(s)
			return
		}
		p.fed += len(part) / 2
		samples = samples[len(part):]
	}
}

// steer tells src how much it should hold. It keeps that by playing a little
// faster or slower.
func (p *player) steer() {
	_, average := p.inStep()
	_ = p.src.SetJitterBuffer(max(leastBuffered, average))
}

func (p *player) buffered() time.Duration { return timeOf(int(p.src.BufferedFrames())) }

// tick does what is due.
func (p *player) tick(now time.Time) {
	p.lookAtDevice(now)
	now = time.Now() // that can take seconds
	for len(p.streams) > 0 && !p.deaf() {
		s := p.streams[0]
		if !s.started && !p.start(s, now) || !s.ended || p.src.BufferedFrames() > 0 {
			break
		}
		p.streams = p.streams[1:] // it has been heard
	}
	if len(p.streams) > 0 && p.streams[0].started && p.unjudged && now.Sub(p.arrived) >= settled {
		p.keepInStep(p.streams[0], now)
	}
	if !p.easeUntil.IsZero() && now.After(p.easeUntil) {
		p.easeUntil = time.Time{}
		p.steer()
	}
	p.pause(now)
	if p.state != p.last && (now.Sub(p.lastAt) >= stateEvery || p.state.Phase == sound.Failed && p.state.Reason != p.last.Reason) {
		p.last, p.lastAt = p.state, now
		p.tell(p.state)
	}
}

// start gives a stream to src if it is due.
func (p *player) start(s *stream, now time.Time) bool {
	late := s.clock(now) - s.startAt
	if s.ended && !s.on {
		late = 0
	}
	if !s.due || late < 0 || !s.ended && (!s.on || now.Sub(p.arrived) < settled) {
		return false
	}
	// What can only be heard too late is left out. Of a stream that is all here
	// everything is heard.
	if !s.ended && late > lateStart {
		if skip := 2 * framesIn(late); skip < len(s.waiting) {
			s.waiting = s.waiting[skip:]
		} else {
			s.restart()
			return false
		}
	}
	samples := s.waiting
	p.empty()
	s.started, s.waiting = true, nil
	// src starts by itself when it has got enough. That has been decided here.
	_ = p.src.SetJitterBuffer(max(time.Millisecond, min(p.target, timeOf(len(samples)/2))))
	p.easeUntil = now.Add(ease)
	p.feed(s, samples)
	if s.ended {
		p.src.MarkEOF()
	}
	return true
}

// keepInStep corrects the buffer when it has been too full or too empty.
func (p *player) keepInStep(s *stream, now time.Time) {
	p.unjudged = false
	if !s.on || s.ended || now.Before(p.holdUntil) {
		return
	}
	full, _ := p.inStep()
	off := p.level.add(p.buffered()+now.Sub(p.arrived)-full, now)
	switch {
	case off == 0:
		return
	case off.Abs() > maxCorrection:
		p.beginAgain(s)
		return
	case off > 0:
		s.line.skip(off)
	default:
		p.holdUntil = now.Add(-off)
	}
	p.level.reset(now.Add(off.Abs()))
}

// lookForGaps notices, when sound comes, that src has run empty since the last
// time. Part of what comes is too late then, so the stream begins again. When
// nothing comes any more it was no gap but the end: the media helper sends the
// last sound early, and says that the video has ended when its last picture is
// due.
func (p *player) lookForGaps() {
	n := p.src.Underruns()
	if n == p.underruns {
		return
	}
	p.underruns = n
	if len(p.streams) > 0 && p.streams[0].started && !p.streams[0].ended {
		p.state.Gaps++
		p.beginAgain(p.streams[0])
	}
}

// pause holds src while the picture stands still, but not the end of a stream
// that has ended.
func (p *player) pause(now time.Time) {
	hold := now.Before(p.holdUntil)
	if len(p.streams) > 0 {
		s := p.streams[0]
		hold = !s.ended && (hold || !s.on)
	}
	p.src.SetPaused(hold)
}
