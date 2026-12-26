// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

package loop

import (
	"context"
	"fmt"
	"image"
	"runtime"
	"runtime/metrics"
	"strings"
	"testing"
	"time"

	"nimbleterminal.dev/ntbrowser/jsvm"
	"nimbleterminal.dev/ntbrowser/profile"
)

// Four iframes of the largest size (jsvm.MaxFrameSize) that repaint all the
// time, the page's own band and a player's frames fit ntbrowser's heap budget,
// measured and judged as the heap guard does: what is allocated during a
// collection counts, the more the slower the machine, so the heap may be over
// the budget for less than the grace. Under the race detector a slow machine
// paints so slowly that pictures miss their deadline and garbage piles up, which
// says nothing about the program: task test runs this one without it.
func TestFourLargeFramesFitTheBudget(t *testing.T) {
	if raceDetector {
		t.Skip("measures memory, which the race detector changes")
	}
	const budget, grace, repaints = 256 << 20, time.Second, 8
	size := jsvm.MaxFrameSize
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	p := testProfile
	p.Frames = profile.FramesOrigin
	sink := make(chanSink, 4096)
	guard := make(chan string, 1)
	go func() {
		for {
			select {
			case m := <-sink:
				if log, ok := m.(LogMsg); ok && strings.Contains(log.Line, "scripting disabled") {
					select {
					case guard <- log.Line:
					default:
					}
				}
			case <-ctx.Done():
				return
			}
		}
	}()
	l := New(ctx, Config{Profile: p, PaintDeadline: patience, Width: size.X, Script: jsvm.Config{Slice: 5 * time.Second, HeapBudget: budget, HeapGrace: grace}}, sink)
	go l.Run()
	child := `<style>body{margin:0}</style>` + strings.Repeat("<p>Some text of a page, which takes room for its glyphs and its layout</p>", 300) + `<script>let n = 0;
setInterval(() => { document.body.style.background = n++ % 2 ? '#123' : '#321' }, 16)</script>`
	var page strings.Builder
	page.WriteString(`<style>body{margin:0}iframe{border:0;display:block}</style>`)
	for i := range 4 {
		page.WriteString(strings.Replace(frameOf(fmt.Sprint("f", i), "", child), "width:360px;height:260px", fmt.Sprintf("width:%dpx;height:%dpx", size.X, size.Y), 1))
	}
	l.LoadPage(page.String(), "https://example.test/", nil)

	go func() { // as the player: one frame on screen, one on its way there, one arriving
		var frames [3]*image.RGBA
		for i := 0; ctx.Err() == nil; i++ {
			frames[i%3] = image.NewRGBA(image.Rect(0, 0, 1600, 900))
			time.Sleep(33 * time.Millisecond)
		}
		runtime.KeepAlive(frames)
	}()

	sample := []metrics.Sample{{Name: "/memory/classes/heap/objects:bytes"}}
	var shown [4]map[uint64]bool // the pictures of each iframe that the page has shown
	for i := range shown {
		shown[i] = map[uint64]bool{}
	}
	var most uint64
	var over time.Time // since when the heap has been over the budget
	// This is a lot of work for a slow machine, so patience is for each picture.
	pictures := 0
	for deadline := time.Now().Add(patience); ; time.Sleep(5 * time.Millisecond) {
		runtime.GC()
		metrics.Read(sample)
		heap := sample[0].Value.Uint64()
		most = max(most, heap)
		if heap <= budget {
			over = time.Time{}
		} else if over.IsZero() {
			over = time.Now()
		} else if time.Since(over) >= grace {
			t.Errorf("%d MiB of heap, over the budget of %d MiB for %v", heap>>20, budget>>20, grace)
		}
		select {
		case line := <-guard: // no more pictures come
			t.Error(line)
		default:
		}
		done := true
		onLoop(l, func() {
			for i := range 4 {
				if n := l.page.Tree.ByID(fmt.Sprint("f", i)); n != nil {
					if f, ok := l.page.displayedFrames[n.ID()]; ok && f.image.Bounds().Size() == size {
						shown[i][f.generation] = true
					}
				}
				done = done && len(shown[i]) >= repaints
			}
		})
		if done && over.IsZero() || t.Failed() {
			break
		}
		if n := len(shown[0]) + len(shown[1]) + len(shown[2]) + len(shown[3]); n > pictures {
			pictures = n
			deadline = time.Now().Add(patience)
		}
		if time.Now().After(deadline) {
			t.Fatalf("no new picture for %v; shown: %d %d %d %d", patience, len(shown[0]), len(shown[1]), len(shown[2]), len(shown[3]))
		}
	}
	t.Logf("at most %d MiB", most>>20)
}

// An iframe's document paints no pictures that its page, being slower, would
// never show.
func TestFrameWaitsForItsPage(t *testing.T) {
	child := `<div id=d>x</div><script>let n = 0; const draw = () => { document.getElementById('d').textContent = n++; requestAnimationFrame(draw) }; draw()</script>`
	slow := strings.Repeat("<p>Some text of a page, which takes a while to lay out</p>", 500)
	l, _ := framesLoop(t, 400)
	l.LoadPage(frameOf("f", "", child)+slow, "https://example.test/", nil)
	const frames = 6
	var page, inside [2]uint64
	count := func(i int) {
		onLoop(l, func() {
			if d := inner(l, "f"); d != nil {
				page[i], inside[i] = l.gen.Load(), d.gen.Load()
			}
		})
	}
	started := time.Now()
	for count(0); inside[0] == 0; count(0) {
		if time.Sleep(time.Millisecond); time.Since(started) > patience {
			t.Fatal("no frame in the iframe")
		}
	}
	started = time.Now()
	for count(1); page[1] < page[0]+frames; count(1) {
		if time.Sleep(time.Millisecond); time.Since(started) > patience {
			t.Fatal("the page does not follow")
		}
	}
	made, shown, waited := inside[1]-inside[0], page[1]-page[0], uint64(time.Since(started)/unseenFor)
	t.Logf("%d pictures for %d frames of the page in %v", made, shown, time.Since(started))
	if made > shown+waited+2 {
		t.Errorf("%d pictures for %d frames of the page", made, shown)
	}
}

// The wait ends by itself when no page takes the picture.
func TestFrameWaitEnds(t *testing.T) {
	l := &Loop{unseen: time.Now()}
	if wait := l.frameWait(); wait <= 0 || wait > unseenFor {
		t.Errorf("waits %v", wait)
	}
	l.unseen = time.Now().Add(-unseenFor)
	if wait := l.frameWait(); wait > 0 {
		t.Errorf("still waits %v", wait)
	}
}
