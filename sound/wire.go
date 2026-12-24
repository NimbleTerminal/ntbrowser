// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

// Package sound passes the sound of a playing stream to ntbrowser-sound, the
// confined helper that alone may reach the sound system. Speaker is ntbrowser's
// end of the connection and Reader the helper's.
//
// Messages are framed as ntmediabox does it: a length (u32), which counts the
// type, the type (u8), and the content, all big endian.
package sound

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"time"
	"unicode/utf8"

	"nimbleterminal.dev/ntmediabox"
)

const (
	// Lead is how early the media helper sends sound.
	Lead = 500 * time.Millisecond
	// DefaultDelay is how long after its picture has left the media helper
	// sound is heard, which is about when the terminal shows that picture.
	DefaultDelay = 160 * time.Millisecond
	// MaxDelay is the longest such delay.
	MaxDelay = 400 * time.Millisecond
)

// Phase is what the helper is doing.
type Phase uint8

const (
	Idle    Phase = iota // no device is open
	Playing              // a device is open
	Failed               // it cannot play, or not now
)

func (p Phase) String() string {
	switch p {
	case Idle:
		return "idle"
	case Playing:
		return "playing"
	}
	return "failed"
}

// State is what the helper tells about itself.
type State struct {
	Phase  Phase
	Reason string        // of Failed
	Delay  time.Duration // the device's own
	Gaps   int
}

// Kind is the type of a message to the helper.
type Kind uint8

const (
	Setup       Kind = iota + 1 // first and once
	OpenStream                  // a stream with sound begins
	Chunk                       // some of its sound
	Play                        // whether it runs or is held
	End                         // it was played to its end, and what is left may be heard
	Cut                         // drop everything
	Gain                        // the volume
	CloseDevice                 // drop everything, and let go of the device
)

// Command is a message to the helper. Which fields count depends on Kind.
type Command struct {
	Kind     Kind
	Delay    time.Duration // Setup: how long after its picture sound is heard
	Gen      uint64        // OpenStream, Chunk, Play, End
	Channels int           // OpenStream, Chunk
	PTS      time.Duration // Chunk: on the clock of ntmediabox.Status.Position
	Samples  []int16       // Chunk: interleaved, 48 kHz, valid until the next call of Next
	On       bool          // Play
	Gain     float64       // Gain: 0 to 1
}

const (
	chunkHeader     = ntmediabox.AudioHeaderBytes
	maxChunkBytes   = ntmediabox.MaxAudioChunkFrames * ntmediabox.MaxAudioChannels * 2
	maxCommandBytes = 1 + chunkHeader + maxChunkBytes
	stateHeader     = 1 + 2 + 4 // phase, delay, gaps
	maxReasonBytes  = 1024
	stateMessage    = 1
	fullGain        = math.MaxUint16
)

// contentBytes is how long the content of each message is, but for Chunk.
var contentBytes = map[Kind]int{Setup: 2, OpenStream: 9, Play: 9, End: 8, Cut: 0, Gain: 2, CloseDevice: 0}

var errProtocol = errors.New("sound: protocol violation")

// frame makes a message with room for n bytes of content.
func frame(kind byte, n int) []byte {
	b := make([]byte, 5, 5+n)
	binary.BigEndian.PutUint32(b, uint32(1+n))
	b[4] = kind
	return b
}

func setupMessage(delay time.Duration) []byte {
	delay = max(0, min(MaxDelay, delay))
	return binary.BigEndian.AppendUint16(frame(byte(Setup), 2), uint16(delay/time.Millisecond))
}

func openMessage(gen uint64, channels int) []byte {
	return append(binary.BigEndian.AppendUint64(frame(byte(OpenStream), 9), gen), byte(channels))
}

// soundMessage has the layout of ntmediabox's own sound message.
func soundMessage(c ntmediabox.AudioChunk) []byte {
	b := frame(byte(Chunk), chunkHeader+2*len(c.Samples))
	b = binary.BigEndian.AppendUint64(b, c.Gen)
	b = binary.BigEndian.AppendUint64(b, c.Seq)
	b = binary.BigEndian.AppendUint64(b, uint64(c.PTS))
	b = binary.BigEndian.AppendUint32(b, uint32(len(c.Samples)/c.Channels))
	var flags byte
	if c.Discontinuity {
		flags = 1
	}
	b = append(b, flags)
	for _, v := range c.Samples {
		b = binary.BigEndian.AppendUint16(b, uint16(v))
	}
	return b
}

func playMessage(gen uint64, on bool) []byte {
	b := binary.BigEndian.AppendUint64(frame(byte(Play), 9), gen)
	if on {
		return append(b, 1)
	}
	return append(b, 0)
}

func endMessage(gen uint64) []byte {
	return binary.BigEndian.AppendUint64(frame(byte(End), 8), gen)
}

func gainMessage(gain uint16) []byte {
	return binary.BigEndian.AppendUint16(frame(byte(Gain), 2), gain)
}

// Reader reads what a Speaker sends. It takes nothing on trust.
type Reader struct {
	r    io.Reader
	err  error
	body []byte

	setup    bool
	gen      uint64 // the newest stream
	open     bool   // it takes sound
	channels int
	seq      uint64
	samples  []int16
}

func NewReader(r io.Reader) *Reader { return &Reader{r: r} }

// Next returns the next message. Every error is final. It is io.EOF when the
// connection was closed between two messages.
func (r *Reader) Next() (Command, error) {
	if r.err != nil {
		return Command{}, r.err
	}
	c, err := r.next()
	if err != nil {
		r.err = err
		return Command{}, err
	}
	return c, nil
}

func (r *Reader) next() (Command, error) {
	body, err := readMessage(r.r, maxCommandBytes, &r.body)
	if err != nil {
		return Command{}, err
	}
	c := Command{Kind: Kind(body[0])}
	body = body[1:]
	bad := func(what string) (Command, error) {
		return Command{}, fmt.Errorf("%w: %s", errProtocol, what)
	}
	if (c.Kind == Setup) == r.setup {
		return bad("setup comes first and once")
	}
	if want, fixed := contentBytes[c.Kind]; fixed && len(body) != want || !fixed && (c.Kind != Chunk || len(body) < chunkHeader) {
		return bad("type or length")
	}
	switch c.Kind {
	case OpenStream, Chunk, Play, End:
		c.Gen = binary.BigEndian.Uint64(body)
		if c.Kind == OpenStream {
			if c.Gen <= r.gen {
				return bad("a stream that is not new")
			}
		} else if !r.open || c.Gen != r.gen {
			return bad("a stream that is not open")
		}
	}
	switch c.Kind {
	case Setup:
		c.Delay = time.Duration(binary.BigEndian.Uint16(body)) * time.Millisecond
		if c.Delay > MaxDelay {
			return bad("delay")
		}
		r.setup = true
	case OpenStream:
		c.Channels = int(body[8])
		if c.Channels < 1 || c.Channels > ntmediabox.MaxAudioChannels {
			return bad("channels")
		}
		r.gen, r.open, r.channels, r.seq = c.Gen, true, c.Channels, 0
	case Chunk:
		seq, at := binary.BigEndian.Uint64(body[8:]), time.Duration(binary.BigEndian.Uint64(body[16:]))
		frames, samples := binary.BigEndian.Uint32(body[24:]), body[chunkHeader:]
		if frames < 1 || frames > ntmediabox.MaxAudioChunkFrames || len(samples) != int(frames)*r.channels*2 {
			return bad("length of a chunk")
		}
		if seq <= r.seq || at < 0 {
			return bad("sequence or time of a chunk")
		}
		r.seq = seq
		r.samples = r.samples[:0]
		for i := 0; i < len(samples); i += 2 {
			r.samples = append(r.samples, int16(binary.BigEndian.Uint16(samples[i:])))
		}
		c.Channels, c.PTS, c.Samples = r.channels, at, r.samples
	case Play:
		if body[8] > 1 {
			return bad("play")
		}
		c.On = body[8] == 1
	case End, Cut, CloseDevice:
		r.open = false
	case Gain:
		c.Gain = float64(binary.BigEndian.Uint16(body)) / fullGain
	}
	return c, nil
}

// readMessage reads a message of at most limit bytes, the type included, into
// *buf, which grows as needed.
func readMessage(r io.Reader, limit int, buf *[]byte) ([]byte, error) {
	var h [4]byte
	if _, err := io.ReadFull(r, h[:]); err != nil {
		return nil, err
	}
	n := binary.BigEndian.Uint32(h[:])
	if n < 1 || n > uint32(limit) {
		return nil, fmt.Errorf("%w: a message of %d bytes", errProtocol, n)
	}
	if cap(*buf) < int(n) {
		*buf = make([]byte, n)
	}
	body := (*buf)[:n]
	if _, err := io.ReadFull(r, body); err != nil {
		if errors.Is(err, io.EOF) {
			err = io.ErrUnexpectedEOF
		}
		return nil, err
	}
	return body, nil
}

// WriteState sends the helper's state, in one write.
func WriteState(w io.Writer, st State) error {
	reason := st.Reason
	if st.Phase != Failed {
		reason = ""
	}
	if len(reason) > maxReasonBytes {
		reason = reason[:maxReasonBytes]
		for len(reason) > 0 && !utf8.ValidString(reason[max(0, len(reason)-utf8.UTFMax):]) {
			reason = reason[:len(reason)-1]
		}
	}
	b := append(frame(stateMessage, stateHeader+len(reason)), byte(st.Phase))
	b = binary.BigEndian.AppendUint16(b, uint16(max(0, min(math.MaxUint16, st.Delay/time.Millisecond))))
	b = binary.BigEndian.AppendUint32(b, uint32(max(0, min(math.MaxUint32, st.Gaps))))
	_, err := w.Write(append(b, reason...))
	return err
}

func readState(r io.Reader) (State, error) {
	var buf []byte
	body, err := readMessage(r, 1+stateHeader+maxReasonBytes, &buf)
	if err != nil {
		return State{}, err
	}
	if body[0] != stateMessage || len(body) < 1+stateHeader {
		return State{}, errProtocol
	}
	st := State{
		Phase:  Phase(body[1]),
		Delay:  time.Duration(binary.BigEndian.Uint16(body[2:])) * time.Millisecond,
		Gaps:   int(binary.BigEndian.Uint32(body[4:])),
		Reason: string(body[1+stateHeader:]),
	}
	if st.Phase > Failed || st.Phase != Failed && st.Reason != "" {
		return State{}, errProtocol
	}
	return st, nil
}
