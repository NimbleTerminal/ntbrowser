// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

package sound

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"strings"
	"testing"
	"time"
)

// message frames a message made by hand.
func message(kind byte, parts ...any) []byte {
	var body bytes.Buffer
	body.WriteByte(kind)
	for _, p := range parts {
		_ = binary.Write(&body, binary.BigEndian, p)
	}
	return append(binary.BigEndian.AppendUint32(nil, uint32(body.Len())), body.Bytes()...)
}

func chunkMessage(gen, seq uint64, pts time.Duration, frames uint32, samples int) []byte {
	return message(3, gen, seq, int64(pts), frames, uint8(0), make([]int16, samples))
}

func TestReaderReads(t *testing.T) {
	r := NewReader(bytes.NewReader(bytes.Join([][]byte{
		message(1, uint16(160)),
		message(7, uint16(65535)),
		message(2, uint64(3), uint8(2)),
		message(3, uint64(3), uint64(7), int64(time.Second), uint32(2), uint8(1), []int16{1, -2, 3, -4}),
		message(4, uint64(3), uint8(1)),
		message(5, uint64(3)),
		message(6),
		message(8),
	}, nil)))
	want := []Command{
		{Kind: Setup, Delay: 160 * time.Millisecond},
		{Kind: Gain, Gain: 1},
		{Kind: OpenStream, Gen: 3, Channels: 2},
		{Kind: Chunk, Gen: 3, Channels: 2, PTS: time.Second, Samples: []int16{1, -2, 3, -4}},
		{Kind: Play, Gen: 3, On: true},
		{Kind: End, Gen: 3},
		{Kind: Cut},
		{Kind: CloseDevice},
	}
	for i, w := range want {
		got, err := r.Next()
		if err != nil {
			t.Fatalf("message %d: %v", i, err)
		}
		if show(got) != show(w) {
			t.Fatalf("message %d is %s, want %s", i, show(got), show(w))
		}
	}
	if _, err := r.Next(); !errors.Is(err, io.EOF) {
		t.Fatalf("after the last message: %v", err)
	}
}

func TestReaderRefuses(t *testing.T) {
	setup, open := message(1, uint16(160)), message(2, uint64(3), uint8(2))
	opened := append(bytes.Clone(setup), open...)
	for name, c := range map[string]struct{ before, bad []byte }{
		"no setup":                       {nil, message(7, uint16(0))},
		"a second setup":                 {setup, setup},
		"delay 401":                      {nil, message(1, uint16(401))},
		"channels 0":                     {setup, message(2, uint64(3), uint8(0))},
		"channels 3":                     {setup, message(2, uint64(3), uint8(3))},
		"the same generation again":      {opened, open},
		"an older generation":            {opened, message(2, uint64(2), uint8(2))},
		"generation 0":                   {setup, message(2, uint64(0), uint8(2))},
		"a chunk before a stream":        {setup, chunkMessage(3, 1, 0, 2, 4)},
		"a chunk of another stream":      {opened, chunkMessage(4, 1, 0, 2, 4)},
		"a chunk after the end":          {append(bytes.Clone(opened), message(5, uint64(3))...), chunkMessage(3, 1, 0, 2, 4)},
		"a chunk after a cut":            {append(bytes.Clone(opened), message(6)...), chunkMessage(3, 1, 0, 2, 4)},
		"no frames":                      {opened, chunkMessage(3, 1, 0, 0, 0)},
		"4097 frames":                    {opened, chunkMessage(3, 1, 0, 4097, 4097*2)},
		"fewer samples than it says":     {opened, chunkMessage(3, 1, 0, 2, 3)},
		"more samples than it says":      {opened, chunkMessage(3, 1, 0, 2, 5)},
		"a sequence that repeats":        {append(bytes.Clone(opened), chunkMessage(3, 5, 0, 2, 4)...), chunkMessage(3, 5, 0, 2, 4)},
		"a negative time":                {opened, chunkMessage(3, 1, -1, 2, 4)},
		"play of another stream":         {opened, message(4, uint64(4), uint8(1))},
		"play that is neither on or off": {opened, message(4, uint64(3), uint8(2))},
		"the end of another stream":      {opened, message(5, uint64(4))},
		"an unknown type":                {setup, message(9)},
		"an empty message":               {setup, []byte{0, 0, 0, 0}},
		"a cut with something in it":     {setup, message(6, uint8(0))},
		"a length of 4 GiB":              {setup, []byte{0xff, 0xff, 0xff, 0xff, 3}},
		"half a message":                 {setup, open[:7]},
	} {
		t.Run(name, func(t *testing.T) {
			r := NewReader(bytes.NewReader(append(bytes.Clone(c.before), c.bad...)))
			for {
				at := r.r.(*bytes.Reader).Len()
				_, err := r.Next()
				if err == nil {
					if at <= len(c.bad) {
						t.Fatal("accepted")
					}
					continue
				}
				if at != len(c.bad) {
					t.Fatalf("what came before it is refused: %v", err)
				}
				if errors.Is(err, io.EOF) {
					t.Fatalf("looks like an ordinary end: %v", err)
				}
				if _, again := r.Next(); again == nil || errors.Is(again, io.EOF) {
					t.Fatalf("the error is not final: %v", again)
				}
				return
			}
		})
	}
	// Numbers may be left out.
	r := NewReader(bytes.NewReader(bytes.Join([][]byte{opened, chunkMessage(3, 1, 0, 2, 4), chunkMessage(3, 9, 0, 2, 4)}, nil)))
	for range 4 {
		if _, err := r.Next(); err != nil {
			t.Fatal(err)
		}
	}
}

// A length is not a reason to allocate.
func TestReaderAllocatesLittle(t *testing.T) {
	in := append(message(1, uint16(0)), 0x7f, 0xff, 0xff, 0xff, 3)
	if n := testing.AllocsPerRun(100, func() {
		r := NewReader(bytes.NewReader(in))
		_, _ = r.Next()
		if _, err := r.Next(); err == nil {
			t.Error("accepted")
		}
	}); n > 20 {
		t.Fatalf("%v allocations", n)
	}
}

func TestStateRoundTrip(t *testing.T) {
	for _, st := range []State{
		{},
		{Phase: Playing, Delay: 58 * time.Millisecond, Gaps: 3},
		{Phase: Failed, Reason: "no sound device"},
	} {
		var b bytes.Buffer
		if err := WriteState(&b, st); err != nil {
			t.Fatal(err)
		}
		got, err := readState(&b)
		if err != nil || got != st {
			t.Fatalf("%+v came back as %+v, %v", st, got, err)
		}
	}
	var b bytes.Buffer
	if err := WriteState(&b, State{Phase: Failed, Reason: strings.Repeat("ä", 2000), Delay: time.Hour, Gaps: 1 << 40}); err != nil {
		t.Fatal(err)
	}
	got, err := readState(&b)
	if err != nil || len(got.Reason) != 1024 || strings.Trim(got.Reason, "ä") != "" {
		t.Fatalf("a long reason came back with %d bytes, %v", len(got.Reason), err)
	}
	for name, bad := range map[string][]byte{
		"unknown phase":              message(1, uint8(3), uint16(0), uint32(0)),
		"a reason of 1025 bytes":     message(1, uint8(2), uint16(0), uint32(0), bytes.Repeat([]byte("a"), 1025)),
		"a reason without a failure": message(1, uint8(1), uint16(0), uint32(0), []byte("a")),
		"another type":               message(2, uint8(0), uint16(0), uint32(0)),
		"too short":                  message(1, uint8(0)),
		"empty":                      {0, 0, 0, 0},
		"huge":                       {0xff, 0xff, 0xff, 0xff, 1},
	} {
		if _, err := readState(bytes.NewReader(bad)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func FuzzReader(f *testing.F) {
	f.Add(bytes.Join([][]byte{message(1, uint16(160)), message(2, uint64(3), uint8(2)), chunkMessage(3, 1, 0, 2, 4), message(5, uint64(3))}, nil))
	f.Add(bytes.Join([][]byte{message(1, uint16(0)), message(7, uint16(9)), message(6), message(8)}, nil))
	f.Fuzz(func(t *testing.T, in []byte) {
		r := NewReader(bytes.NewReader(in))
		for n := 0; ; n++ {
			c, err := r.Next()
			if err != nil {
				return
			}
			if n > len(in) {
				t.Fatal("more messages than bytes")
			}
			if n == 0 != (c.Kind == Setup) {
				t.Fatalf("message %d is %s", n, show(c))
			}
			if c.Kind == Chunk && (c.PTS < 0 || c.Channels < 1 || c.Channels > 2 || len(c.Samples) == 0 || len(c.Samples)%c.Channels != 0 || len(c.Samples) > 4096*2) {
				t.Fatalf("chunk %s", show(c))
			}
			if c.Gain < 0 || c.Gain > 1 || c.Delay > MaxDelay {
				t.Fatalf("%s", show(c))
			}
		}
	})
}

func FuzzSpeakerState(f *testing.F) {
	f.Add(message(1, uint8(1), uint16(58), uint32(3)))
	f.Add(message(1, uint8(2), uint16(0), uint32(0), []byte("no sound device")))
	f.Fuzz(func(t *testing.T, in []byte) {
		st, err := readState(bytes.NewReader(in))
		if err != nil {
			return
		}
		var b bytes.Buffer
		if err := WriteState(&b, st); err != nil {
			t.Fatal(err)
		}
		if again, err := readState(&b); err != nil || again != st {
			t.Fatalf("%+v came back as %+v, %v", st, again, err)
		}
	})
}
