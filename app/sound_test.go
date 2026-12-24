// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

package app

import (
	"bytes"
	"context"
	"encoding/hex"
	"fmt"
	"image"
	"io"
	"net"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"nimbleterminal.dev/ntmediabox"

	"nimbleterminal.dev/ntbrowser/diagnostics"
	"nimbleterminal.dev/ntbrowser/hls"
	"nimbleterminal.dev/ntbrowser/internal/hlstest"
	"nimbleterminal.dev/ntbrowser/profile"
	"nimbleterminal.dev/ntbrowser/sound"
)

// soundStub is a streamStub whose streams have sound.
type soundStub struct {
	streamStub
	silent string // why they have none after all
	none   bool   // they have no sound track
	moves  bool   // tell the real position instead of a fixed one
	only   int    // if not 0, nothing is known of the sound of later streams

	told int // the last stream whose kind of sound was told
	of   int // the stream that at is about
	at   time.Duration
	last time.Time
}

// Status can say where the sound is: a stream that has been paused falls behind.
func (d *soundStub) Status() (ntmediabox.Status, error) {
	st, err := d.streamStub.Status()
	if d.moves {
		st.Position = d.at
	}
	if n, _ := d.streams(); n > 0 && st.State == ntmediabox.Ended && d.sounds(n) && !d.over() {
		st.State = ntmediabox.Playing
	}
	return st, err
}

func (d *soundStub) AudioState() (ntmediabox.AudioState, bool) {
	n, got := d.streams()
	switch {
	case n == 0 || got == 0 || d.only != 0 && n > d.only:
		return ntmediabox.AudioState{}, false
	case d.silent != "" || d.none || d.over():
		return ntmediabox.AudioState{Reason: d.silent}, true
	}
	d.told = n
	return ntmediabox.AudioState{Rate: 48000, Channels: 2, MaxFrames: 960}, true
}

// sounds says that the n-th stream has sound.
func (d *soundStub) sounds(n int) bool {
	return d.silent == "" && !d.none && (d.only == 0 || n <= d.only)
}

// over says that all of the newest stream has arrived and that a little of it,
// which has to do for all, was heard.
func (d *soundStub) over() bool {
	d.smu.Lock()
	defer d.smu.Unlock()
	return d.plays[len(d.plays)-1].ended && d.of == len(d.plays) && d.at >= 200*time.Millisecond
}

func (d *soundStub) AudioChunk() (ntmediabox.AudioChunk, bool) {
	n, _ := d.streams()
	if n != d.told || !d.sounds(n) || d.over() || time.Since(d.last) < 20*time.Millisecond {
		return ntmediabox.AudioChunk{}, false
	}
	if d.of != n {
		d.of, d.at = n, 0
	}
	c := ntmediabox.AudioChunk{PTS: d.at, Channels: 2, Samples: slices.Repeat([]int16{int16(n)}, 2*960)}
	d.at, d.last = d.at+20*time.Millisecond, time.Now()
	return c, true
}

// speakerStub is the far end of a speaker's connection.
type speakerStub struct {
	conn net.Conn
	mu   sync.Mutex
	got  []sound.Command // chunks without their samples, but for the first
}

func (s *speakerStub) listen() {
	for r := sound.NewReader(s.conn); ; {
		c, err := r.Next()
		if err != nil {
			return
		}
		if c.Kind == sound.Chunk {
			c.Samples = []int16{c.Samples[0]}
		}
		s.mu.Lock()
		s.got = append(s.got, c)
		s.mu.Unlock()
	}
}

func (s *speakerStub) commands() []sound.Command {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.got)
}

// gain is the newest, or -1.
func (s *speakerStub) gain() float64 {
	g := -1.0
	for _, c := range s.commands() {
		if c.Kind == sound.Gain {
			g = c.Gain
		}
	}
	return g
}

// order says what came, in short: streams are numbered from 1, chunks in a row
// and what does not matter here are left out.
func (s *speakerStub) order() string {
	var out []string
	streams := map[uint64]int{}
	for _, c := range s.commands() {
		if c.Kind == sound.OpenStream {
			streams[c.Gen] = len(streams) + 1
		}
		word := ""
		switch c.Kind {
		case sound.OpenStream:
			word = fmt.Sprintf("open %d", streams[c.Gen])
		case sound.Chunk:
			word = fmt.Sprintf("sound %d", streams[c.Gen])
		case sound.End:
			word = fmt.Sprintf("end %d", streams[c.Gen])
		case sound.Cut:
			word = "cut"
		case sound.CloseDevice:
			word = "close"
		default:
			continue
		}
		if len(out) == 0 || out[len(out)-1] != word {
			out = append(out, word)
		}
	}
	return strings.Join(out, ", ")
}

type soundRig struct {
	*videoRig
	d    *soundStub
	stub *speakerStub
}

func soundModel(t *testing.T, srvURL string) *soundRig {
	t.Helper()
	conn, stub := newSpeakerStub(t)
	d := &soundStub{streamStub: streamStub{done: t.Context().Done()}}
	r := &soundRig{videoRig: mediaModelWith(t, srvURL, profile.MediaStream, d, conn), d: d, stub: stub}
	r.m.profile.Sound = profile.SoundOn
	return r
}

// newSpeakerStub is a speaker's connection and what it hears.
func newSpeakerStub(t *testing.T) (net.Conn, *speakerStub) {
	a, b := net.Pipe()
	t.Cleanup(func() { a.Close(); b.Close() })
	stub := &speakerStub{conn: b}
	go stub.listen()
	return a, stub
}

func (r *soundRig) hears(t *testing.T, want string) {
	t.Helper()
	deadline := time.Now().Add(patience)
	for !strings.HasSuffix(r.stub.order(), want) {
		if time.Now().After(deadline) {
			t.Fatalf("the speaker heard %q, want it to end in %q", r.stub.order(), want)
		}
		select {
		case msg := <-r.msgs:
			r.m.Update(msg)
		case <-time.After(5 * time.Millisecond):
		}
	}
}

func TestBridgePassesSoundOn(t *testing.T) {
	url := serve(t, recordedSite(12))
	r := soundModel(t, url)
	r.d.room = 50 << 10
	r.m.current = mustURL(t, url+"/")
	run(t, r.m, url+"/live.m3u8")
	r.hears(t, "open 1, sound 1")
	r.pump(t, func() bool { return r.m.player.sound.Channels == 2 })

	press(r.m, tea.KeyPressMsg{Code: tea.KeySpace, Text: " "})
	r.pump(t, func() bool { return r.d.saw("pause") })
	r.pump(t, func() bool {
		var on []bool
		for _, c := range r.stub.commands() {
			if c.Kind == sound.Play {
				on = append(on, c.On)
			}
		}
		return len(on) > 0
	})

	r.m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	r.hears(t, "close")
	n := len(r.stub.commands())
	time.Sleep(150 * time.Millisecond)
	if got := r.stub.commands(); len(got) != n {
		t.Errorf("after the player has closed: %+v", got[n:])
	}

	run(t, r.m, url+"/live.m3u8")
	r.hears(t, "close, open 2, sound 2")
	streams := map[uint64]int16{}
	for _, c := range r.stub.commands() {
		switch c.Kind {
		case sound.OpenStream:
			streams[c.Gen] = int16(len(streams) + 1)
		case sound.Chunk:
			if c.Samples[0] != streams[c.Gen] {
				t.Fatalf("sound of another stream: %+v", c)
			}
		}
	}
}

func TestStreamWithoutSound(t *testing.T) {
	url := serve(t, liveSite())
	r := soundModel(t, url)
	r.d.silent = "this sound cannot be decoded"
	run(t, r.m, url+"/live.m3u8")
	r.pump(t, func() bool { return r.m.player.sound.Reason == r.d.silent && r.m.player.frames > 0 })
	if got := r.stub.order(); got != "" {
		t.Errorf("the speaker heard %q", got)
	}
}

// What is left of a stream that has ended is still heard. Anything else cuts it.
func TestBridgeOrder(t *testing.T) {
	t.Run("another quality", func(t *testing.T) {
		srv := liveSite()
		srv.Variants = append(srv.Variants, hlstest.Variant{Name: "1080", Bandwidth: 5_000_000, Width: 1920, Height: 1080, Codecs: "avc1.640028,mp4a.40.2"})
		url := serve(t, srv)
		r := soundModel(t, url)
		kittyPlayer(t, r.videoRig, url+"/live.m3u8", 200, 56+2, image.Pt(17, 33))
		r.hears(t, "open 1, sound 1, end 1, open 2, sound 2")
		if strings.Contains(r.stub.order(), "cut") {
			t.Error(r.stub.order())
		}
	})
	t.Run("the next stream at once", func(t *testing.T) {
		r := soundModel(t, "https://page.test")
		r.d.only = 1
		owner := &hastyOwner{b: r.m.bridge}
		owner.b.attach(owner)
		s, err := owner.b.openStream(owner)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.Write(t.Context(), []byte("segment")); err != nil {
			t.Fatal(err)
		}
		r.hears(t, "open 1, sound 1")
		if err := s.End(); err != nil {
			t.Fatal(err)
		}
		r.hears(t, "sound 1, end 1")
	})
	// The old sound stops with the step, not when the new sound is there.
	t.Run("a step to what is not known yet", func(t *testing.T) {
		url := serve(t, recordedSite(12))
		r := soundModel(t, url)
		r.d.room, r.d.only = 50<<10, 1
		run(t, r.m, url+"/live.m3u8")
		r.hears(t, "open 1, sound 1")
		press(r.m, tea.KeyPressMsg{Code: tea.KeyRight})
		r.hears(t, "sound 1, cut")
	})
	for name, tc := range map[string]struct {
		do   func(t *testing.T, r *soundRig, url string)
		want string
	}{
		"a step":        {func(_ *testing.T, r *soundRig, _ string) { press(r.m, tea.KeyPressMsg{Code: tea.KeyRight}) }, "sound 1, cut, open 2, sound 2"},
		"esc":           {func(_ *testing.T, r *soundRig, _ string) { r.m.Update(tea.KeyPressMsg{Code: tea.KeyEscape}) }, "sound 1, close"},
		"another video": {func(t *testing.T, r *soundRig, url string) { run(t, r.m, url+"/live.m3u8") }, "sound 1, close, open 2, sound 2"},
	} {
		t.Run(name, func(t *testing.T) {
			url := serve(t, recordedSite(12))
			r := soundModel(t, url)
			r.d.room = 50 << 10
			r.m.current = mustURL(t, url+"/")
			run(t, r.m, url+"/live.m3u8")
			r.hears(t, "open 1, sound 1")
			tc.do(t, r, url)
			r.hears(t, tc.want)
		})
	}
	t.Run("the live edge", func(t *testing.T) {
		url := serve(t, liveSite())
		r := soundModel(t, url)
		r.d.moves = true
		run(t, r.m, url+"/live.m3u8")
		r.hears(t, "open 1, sound 1")
		press(r.m, tea.KeyPressMsg{Code: tea.KeySpace, Text: " "})
		r.pump(t, func() bool { return r.d.saw("pause") })
		time.Sleep(3 * time.Second) // the live edge moves on
		press(r.m, tea.KeyPressMsg{Code: tea.KeyEnd})
		r.hears(t, "cut, open 2, sound 2")
	})
}

// hastyOwner is a session that has opened the next stream before it has even
// been told all about the end of the last one.
type hastyOwner struct{ b *MediaBridge }

func (o *hastyOwner) Status(st hls.Status) {
	if st.Ended {
		o.b.speaker.Open(o.b.client.Gen() + 1) // as openStream does
	}
}

// firstPicture opens a stream and says how long its first picture takes.
func (r *soundRig) firstPicture(t *testing.T, url string) time.Duration {
	t.Helper()
	start := time.Now()
	run(t, r.m, url+"/live.m3u8")
	r.pump(t, func() bool { return r.m.player.frames > 0 })
	return time.Since(start)
}

func TestSpeakerDiesWhilePlaying(t *testing.T) {
	url := serve(t, liveSite())
	r := soundModel(t, url)
	r.m.current = mustURL(t, url+"/")
	var log bytes.Buffer
	rec := diagnostics.New(&log)
	r.m.policy.Trace = rec
	before := r.firstPicture(t, url)
	r.hears(t, "open 1, sound 1")
	r.stub.conn.Close()

	told, pictures, deadline := 0, 0, time.After(patience)
	for told == 0 || pictures < 10 {
		select {
		case msg := <-r.msgs:
			switch v := msg.(type) {
			case speakerMsg:
				told++
				if v.state.Phase != sound.Failed || v.state.Reason != "ntbrowser-sound stopped" {
					t.Errorf("%+v", v.state)
				}
			case videoFrameMsg:
				if told > 0 {
					pictures++
				}
			}
			r.m.Update(msg)
		case <-deadline:
			t.Fatalf("told %d times, %d pictures", told, pictures)
		}
	}
	if told != 1 || r.m.speaker.Phase != sound.Failed {
		t.Errorf("told %d times, %+v", told, r.m.speaker)
	}
	r.m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	after := r.firstPicture(t, url)
	t.Logf("the first picture took %s, and %s without the speaker", before, after)
	if after > before+300*time.Millisecond {
		t.Errorf("the first picture took %s, and %s without the speaker", before, after)
	}
	r.m.closePlayer()
	if err := rec.Close(); err != nil {
		t.Fatal(err)
	}
	if got := log.String(); strings.Count(got, `"sound"`) != 1 || !strings.Contains(got, "ntbrowser-sound stopped") {
		t.Errorf("the diagnostics say %s", got)
	}
}

// With sound off, the media helper gets the bytes it always got. These were
// written down with the version before there was any sound.
func TestSoundOffBytes(t *testing.T) {
	const was = "0000000601766964656f000000190f000000000000000100000000000000000000000000000000000000101000000000000000017365676d656e74000000010300000009060000028000000168000000010400000009110000000000000001000000090700000000000000020000002902000000000000000300000000000000000000000000000000000000000000000000000466696c6500000000010300000011050000000000000004000000003b9aca00"
	if got := hex.EncodeToString(bridgeBytes(t, nil)); got != was {
		t.Errorf("got  %s\nwant %s", got, was)
	}
	a, b := net.Pipe()
	defer b.Close()
	go func() { _, _ = io.Copy(io.Discard, b) }()
	// And with sound, only the kind of session differs.
	got, want := bridgeBytes(t, NewSpeaker(a, 0, func(tea.Msg) {})), bridgeBytes(t, nil)
	if !bytes.Contains(got, []byte(ntmediabox.KindAV)) || !bytes.HasSuffix(got, want[len("....."+ntmediabox.KindVideo):]) {
		t.Errorf("with sound:\n%x\nwithout:\n%x", got, want)
	}
}

// bridgeBytes is what a helper gets for a stream and for a file.
func bridgeBytes(t *testing.T, speaker *sound.Speaker) []byte {
	t.Helper()
	a, b := net.Pipe()
	all := make(chan []byte)
	go func() {
		got, _ := io.ReadAll(b)
		all <- got
	}()
	bridge, err := NewMediaBridge(a, func(tea.Msg) {}, nil, speaker)
	if err != nil {
		t.Fatal(err)
	}
	var owner ownerStub
	bridge.attach(&owner)
	s, err := bridge.openStream(&owner)
	if err != nil {
		t.Fatal(err)
	}
	for _, err := range []error{
		func() error { _, err := s.Write(context.Background(), []byte("segment")); return err }(),
		bridge.playStream(&owner, true),
		bridge.client.Resize(640, 360),
		bridge.playStream(&owner, false),
		s.End(),
		bridge.client.Stop(),
		bridge.client.OpenMedia(ntmediabox.OpenRequest{Name: "file"}),
		bridge.client.Play(),
		bridge.client.Seek(time.Second),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	bridge.client.Close()
	return <-all
}
