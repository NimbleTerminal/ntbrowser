// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

package app

import (
	"context"
	"image"
	"io"
	"net"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"nimbleterminal.dev/ntmediabox"

	"nimbleterminal.dev/ntbrowser/cookies"
	"nimbleterminal.dev/ntbrowser/jsvm"
	"nimbleterminal.dev/ntbrowser/loop"
	"nimbleterminal.dev/ntbrowser/profile"
)

// liveRig is the whole browser without a terminal: the model, a page's loop
// with its scripts and iframes, and a media helper that only pretends. Commands
// run as Bubble Tea runs them, each in its own goroutine.
type liveRig struct {
	t    *testing.T
	m    *Model
	d    *streamStub
	of   *soundStub // the same helper, for its sound
	stub *speakerStub
	dir  string
	end  net.Conn // the helper's
	msgs chan tea.Msg
	ctx  context.Context
	logs []string // the page's console, and its iframes'
	acts int      // console lines and video commands so far
	seen string   // every status line so far

	hold func(tea.Msg) bool // messages that have to wait, in held, for release
	held []tea.Msg
}

func (r *liveRig) release() {
	held := r.held
	r.hold, r.held = nil, nil
	for _, msg := range held {
		r.update(msg)
	}
}

// livePatience is short: whatever these pages do takes milliseconds.
const livePatience = 20 * time.Second

// liveProfile is glynx's, with streams, on servers of this machine.
func liveProfile() profile.Profile {
	p, _ := profile.Builtin("glynx")
	p = p.WithStream()
	p.PrivateNetwork = true
	return p
}

func live(t *testing.T, p profile.Profile, start string, config ...func(*loop.Config)) *liveRig {
	t.Helper()
	return liveWith(t, p, start, nil, config...)
}

// liveSound is live with a speaker, which streams are heard from.
func liveSound(t *testing.T, p profile.Profile, start string, config ...func(*loop.Config)) *liveRig {
	t.Helper()
	conn, stub := newSpeakerStub(t)
	r := liveWith(t, p, start, conn, config...)
	r.stub = stub
	return r
}

func liveWith(t *testing.T, p profile.Profile, start string, speaker io.ReadWriteCloser, config ...func(*loop.Config)) *liveRig {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	r := &liveRig{t: t, ctx: ctx, dir: t.TempDir(), msgs: make(chan tea.Msg, 4096), of: &soundStub{streamStub: streamStub{done: ctx.Done()}}}
	r.d = &r.of.streamStub
	send := func(msg tea.Msg) {
		select {
		case r.msgs <- msg:
		case <-ctx.Done():
		}
	}
	cfg := loop.Config{Profile: p, Width: 640, MinFrame: 5 * time.Millisecond, Script: jsvm.Config{Slice: 250 * time.Millisecond}}
	for _, f := range config {
		f(&cfg)
	}
	l := loop.New(ctx, cfg, sinkFunc(send))
	go l.Run()
	opts := Options{Start: start, Glynx: true, ProgramStatus: true, Cookies: cookies.New()}
	if speaker == nil {
		opts.SoundError = "ntbrowser-sound is missing"
	}
	r.m = New(l, p, opts)
	a, b := net.Pipe()
	r.end = b
	t.Cleanup(func() { a.Close(); b.Close() })
	go ntmediabox.Serve(b, func(string) (ntmediabox.Decoder, error) { return r.of, nil })
	bridge, err := NewMediaBridge(a, send, nil, NewSpeaker(speaker, 0, send))
	if err != nil {
		t.Fatal(err)
	}
	r.m.SetMedia(bridge, r.dir)
	r.update(tea.WindowSizeMsg{Width: 80, Height: 24})
	r.start(r.m.Init())
	r.until("the page", func() bool { return r.m.current != nil && r.m.frameInputReady() })
	return r
}

type sinkFunc func(tea.Msg)

func (f sinkFunc) Send(m tea.Msg) { f(m) }

func (r *liveRig) start(cmd tea.Cmd) {
	if cmd == nil {
		return
	}
	go func() {
		msg := cmd()
		if v := reflect.ValueOf(msg); msg != nil && v.Kind() == reflect.Slice && v.Type().Elem() == reflect.TypeFor[tea.Cmd]() {
			sequence := !strings.Contains(v.Type().Name(), "Batch")
			for i := range v.Len() {
				one, _ := v.Index(i).Interface().(tea.Cmd)
				if one == nil {
					continue
				}
				if sequence {
					r.post(one())
				} else {
					r.start(one)
				}
			}
			return
		}
		r.post(msg)
	}()
}

func (r *liveRig) post(msg tea.Msg) {
	if msg == nil {
		return
	}
	select {
	case r.msgs <- msg:
	case <-r.ctx.Done():
	}
}

func (r *liveRig) update(msg tea.Msg) {
	if r.hold != nil && r.hold(msg) {
		r.held = append(r.held, msg)
		return
	}
	if log, ok := msg.(loop.LogMsg); ok {
		r.logs = append(r.logs, log.Line)
		r.acts++
	}
	if _, ok := msg.(loop.VideoMsg); ok {
		r.acts++
	}
	_, cmd := r.m.Update(msg)
	r.start(cmd)
	line, _, _ := strings.Cut(ansi.Strip(statusLines(r.m)), "\n")
	if line = strings.TrimSpace(line); !strings.HasSuffix(r.seen, "\n"+line) {
		r.seen += "\n" + line
	}
}

// until runs the browser until done.
func (r *liveRig) until(what string, done func() bool) {
	r.t.Helper()
	deadline := time.After(livePatience)
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	for !done() {
		select {
		case msg := <-r.msgs:
			r.update(msg)
		case <-tick.C:
		case <-deadline:
			r.t.Fatalf("timed out waiting for %s: status %q, console %q", what, statusLines(r.m), r.logs)
		}
	}
}

// log waits for a console line of the page or of an iframe, and takes it away.
func (r *liveRig) log(line string) {
	r.t.Helper()
	at := -1
	r.until("console line "+line, func() bool {
		at = slices.IndexFunc(r.logs, func(l string) bool { return strings.TrimPrefix(l, "iframe: ") == line })
		return at >= 0
	})
	r.logs = slices.Delete(r.logs, at, at+1)
}

// idle runs the browser for a while.
func (r *liveRig) idle(d time.Duration) {
	for end := time.After(d); ; {
		select {
		case msg := <-r.msgs:
			r.update(msg)
		case <-end:
			return
		}
	}
}

func (r *liveRig) key(k tea.KeyPressMsg) { r.update(k) }

// cellOf is the cell in the middle of an element of the top page.
func (r *liveRig) cellOf(id string) (cell image.Point, area image.Rectangle, ok bool) {
	if !r.m.frameInputReady() {
		return
	}
	box, found := r.m.viewer.Result().AnchorBounds(id)
	if !found || box.Empty() {
		return
	}
	middle := box.Min.Add(box.Size().Div(2))
	for y := range r.m.viewRows() {
		for x := range r.m.cols {
			if a, on := r.m.viewer.CellToDocument(image.Pt(x, y)); on && middle.In(a) {
				return image.Pt(x, y), a, true
			}
		}
	}
	return
}

// click presses and releases the mouse on an element of the top page. In an
// iframe that is whatever lies in its middle.
func (r *liveRig) click(id string) {
	r.t.Helper()
	r.act(id, func(cell image.Point, _ image.Rectangle) bool {
		if r.m.overlay() {
			return false
		}
		r.update(tea.MouseClickMsg{X: cell.X, Y: cell.Y, Button: tea.MouseLeft})
		r.update(tea.MouseReleaseMsg{X: cell.X, Y: cell.Y, Button: tea.MouseLeft})
		return true
	})
}

// beneath clicks an element that a video covers, as when the click was already
// on its way when the video came.
func (r *liveRig) beneath(id string) {
	r.t.Helper()
	r.act(id, func(_ image.Point, area image.Rectangle) bool {
		r.m.loop.ClickAtFrame(r.m.gen, area)
		return true
	})
}

// act clicks as a reader does: again, if the page was being repainted and
// nothing came of it.
func (r *liveRig) act(id string, click func(image.Point, image.Rectangle) bool) {
	r.t.Helper()
	before, again := r.acts, time.Time{}
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	deadline := time.After(livePatience)
	for r.acts == before {
		if cell, area, ok := r.cellOf(id); ok && time.Now().After(again) && click(cell, area) {
			again = time.Now().Add(200 * time.Millisecond)
		}
		select {
		case msg := <-r.msgs:
			r.update(msg)
		case <-tick.C:
		case <-deadline:
			r.t.Fatalf("nothing came of clicks on %s: status %q, regions %v", id, statusLines(r.m), r.m.frameRegions)
		}
	}
}

func (r *liveRig) playing() {
	r.t.Helper()
	r.until("a picture", func() bool { return r.m.player != nil && r.m.player.frames > 0 })
}
