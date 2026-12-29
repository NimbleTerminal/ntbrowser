// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

package loop

import (
	"context"
	"html"
	"image"
	"strings"
	"testing"
	"time"

	"nimbleterminal.dev/ntbrowser/dom"
	"nimbleterminal.dev/ntbrowser/jsvm"
	"nimbleterminal.dev/ntbrowser/netpolicy"
	"nimbleterminal.dev/ntbrowser/profile"
	"nimbleterminal.dev/nthtml"
	"nimbleterminal.dev/nthtml/document"
)

func framesLoop(t *testing.T, width int) (*Loop, chanSink) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	p := externalProfile
	p.Frames = profile.FramesOrigin
	p.FrameDOM = "same-origin"
	p.FrameBudgetMillis = patientFrames
	sink := make(chanSink, 256)
	l := New(ctx, Config{Profile: p, Script: jsvm.Config{Slice: patience}, Width: width, MinFrame: time.Millisecond, PaintDeadline: patience}, sink)
	go l.Run()
	return l, sink
}

// sizeReport is a child that says how large its window is, at first and after
// each change.
const sizeReport = `<script>
const wide = matchMedia('(min-width: 700px)');
const say = what => parent.postMessage([what, innerWidth, innerHeight, wide.matches].join(' '), '*');
addEventListener('resize', () => say('size'));
wide.onchange = () => say('query');
say('size');
</script>`

func TestFrameSizeFromLayout(t *testing.T) {
	for name, c := range map[string]struct {
		width       int
		frame, want string
	}{
		"style":      {800, `style="width:100%;aspect-ratio:16/9"`, "size 800 450 true"},
		"attributes": {800, `width=640 height=360`, "size 640 360 false"},
		"neither":    {800, ``, "size 300 150 false"},
		"a class":    {800, `class=big width=640 height=360`, "size 720 200 true"},
		"cut":        {2400, `style="width:2400px;height:1500px"`, "size 1920 1200 true"},
	} {
		t.Run(name, func(t *testing.T) {
			l, sink := framesLoop(t, c.width)
			l.LoadPage(`<style>body{margin:0} .big{width:720px;height:200px}</style><iframe id=f `+c.frame+` srcdoc="`+html.EscapeString(sizeReport)+`"></iframe>
<script>addEventListener('message', e => console.log(e.data))</script>`, "https://example.test/", nil)
			waitLog(t, sink, c.want)
		})
	}
	t.Run("a change", func(t *testing.T) {
		l, sink := framesLoop(t, 800)
		l.LoadPage(`<style>body{margin:0}</style><iframe id=f style="width:100%;height:100px" srcdoc="`+html.EscapeString(sizeReport)+`"></iframe>
<script>addEventListener('message', e => console.log(e.data))</script>`, "https://example.test/", nil)
		waitLog(t, sink, "size 800 100 true")
		l.Resize(400)
		waitLog(t, sink, "size 400 100 false")
		l.Resize(900)
		waitLog(t, sink, "query 900 100 true")
	})
	t.Run("the window", func(t *testing.T) {
		l, sink := framesLoop(t, 800)
		l.SetViewport(nthtml.PaintViewport{Cols: 80, Rows: 30, CellWidth: 10, CellHeight: 20})
		l.LoadPage(`<p>hello<script>const say = () => console.log(innerWidth + 'x' + innerHeight); addEventListener('resize', say); say()</script>`, "https://example.test/", nil)
		waitLog(t, sink, "800x600")
		l.Resize(640)
		waitLog(t, sink, "640x600")
		l.SetViewport(nthtml.PaintViewport{Cols: 80, Rows: 20, CellWidth: 10, CellHeight: 20})
		waitLog(t, sink, "640x400")
	})
}

func TestFrameResizeKeepsDocument(t *testing.T) {
	l, sink := framesLoop(t, 800)
	child := `<p id=c>child</p><script>
let n = 0; setInterval(() => n++, 5);
addEventListener('resize', () => parent.postMessage([innerWidth, innerHeight, n > 0].join(' '), '*'));
</script>`
	l.LoadPage(`<iframe id=f width=300 height=150 srcdoc="`+html.EscapeString(child)+`"></iframe><script>
const f = document.getElementById('f'); let loads = 0, c;
f.addEventListener('load', () => { loads++; c = f.contentDocument.getElementById('c'); setTimeout(() => { f.width = 500; f.height = 250 }, 50) });
addEventListener('message', e => { c.textContent = 'still here'; console.log([e.data, loads, f.contentDocument.getElementById('c') === c].join(' ')) });
</script>`, "https://example.test/", nil)
	waitLog(t, sink, "500 250 true 1 true")
	loads := make(chan int, 1)
	l.post(func() { loads <- l.cfg.frameHub.loads })
	if n := <-loads; n != 2 { // the page and one child
		t.Fatalf("%d loads", n)
	}
}

func TestFrameResizeWhileRendering(t *testing.T) {
	for name, size := range map[string]func(i int) image.Point{
		"both":   func(i int) image.Point { return image.Pt(300+i, 200-i) },
		"height": func(i int) image.Point { return image.Pt(300, 150+i) },
	} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			sink := make(chanSink, 256)
			l := New(ctx, Config{Profile: testProfile, Width: 300, FrameHeight: 150, MinFrame: time.Millisecond}, sink)
			go l.Run()
			l.LoadPage(`<p style="height:900px">hello`, "https://example.test/", nil)
			const n = 50
			for i := range n {
				l.ResizeFrame(size(i))
				time.Sleep(500 * time.Microsecond)
			}
			deadline := time.After(patience)
			for {
				select {
				case m := <-sink:
					if f, ok := m.(FrameMsg); ok {
						if f.Err != nil {
							t.Fatal(f.Err)
						}
						if f.FrameImage.Bounds().Size() == size(n-1) {
							return
						}
					}
				case <-deadline:
					t.Fatal("no frame has the last size")
				}
			}
		})
	}
}

func TestFrameResizeNeverWaits(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sink := make(chanSink, 256)
	l := New(ctx, Config{Profile: testProfile, Width: 300, FrameHeight: 150, Inbox: 4}, sink)
	l.LoadPage(`<p>hello`, "https://example.test/", nil)
	for l.tryPost(func() {}) {
	}
	done := make(chan struct{})
	go func() {
		for i := range 100 {
			l.ResizeFrame(image.Pt(400+i, 100+i))
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("a resize waits for the iframe")
	}
	go l.Run()
	deadline := time.After(patience)
	for {
		select {
		case m := <-sink:
			if f, ok := m.(FrameMsg); ok && f.FrameImage != nil && f.FrameImage.Bounds().Size() == image.Pt(499, 199) {
				return
			}
		case <-deadline:
			t.Fatal("the last size was lost")
		}
	}
}

func TestChildLimits(t *testing.T) {
	table := Config{
		DOMLimits:   dom.Limits{Nodes: 2000, Depth: 32, TotalBytes: 256 << 10},
		RenderLimit: document.Limits{Bytes: 512 << 10, Nodes: 2500, Depth: 40, Rules: 2048, Pixels: 1920 * 1200, Height: 16384, LayoutHeight: 16384},
		Script:      jsvm.Config{Slice: 250 * time.Millisecond, MaxListeners: 512},
	}
	same := func(t *testing.T, got, want Config) {
		t.Helper()
		if got.DOMLimits != want.DOMLimits || got.RenderLimit != want.RenderLimit || got.Script.Slice != want.Script.Slice || got.Script.MaxListeners != want.Script.MaxListeners {
			t.Fatalf("got\n%+v\n%+v\n%v %d\nwant\n%+v\n%+v\n%v %d", got.DOMLimits, got.RenderLimit, got.Script.Slice, got.Script.MaxListeners, want.DOMLimits, want.RenderLimit, want.Script.Slice, want.Script.MaxListeners)
		}
	}
	large := Config{
		DOMLimits:   dom.Limits{Nodes: 8000, Depth: 48, TotalBytes: 4 << 20},
		RenderLimit: document.MaxLimits,
		Script:      jsvm.Config{Slice: time.Second, MaxListeners: 8192},
	}
	same(t, childLimits(large), table)
	same(t, childLimits(childLimits(large)), table) // an iframe in an iframe

	zero := table
	zero.Script.Slice = 50 * time.Millisecond // the default of a page
	same(t, childLimits(Config{}), zero)

	small := large
	small.DOMLimits = dom.Limits{Nodes: 1000, Depth: 20, TotalBytes: 100 << 10}
	small.RenderLimit = document.Limits{Bytes: 200 << 10, Nodes: 1500, Depth: 30, Rules: 100, Pixels: 640 * 480, Height: 1000, LayoutHeight: 2000}
	small.Script = jsvm.Config{Slice: 50 * time.Millisecond, MaxListeners: 10}
	same(t, childLimits(small), small)

	// The renderer takes whatever the tree takes, also when only its own limit
	// is low.
	low := large
	low.RenderLimit.Nodes, low.RenderLimit.Depth, low.RenderLimit.Bytes = 1000, 20, 128<<10
	got := childLimits(low)
	if got.DOMLimits.Nodes >= got.RenderLimit.Nodes || got.DOMLimits.Depth >= got.RenderLimit.Depth || got.DOMLimits.TotalBytes > got.RenderLimit.Bytes {
		t.Fatalf("tree %+v, renderer %+v", got.DOMLimits, got.RenderLimit)
	}

	styled := large
	styled.DOMLimits.ExternalStyleBytes = 4 << 20
	if got := New(t.Context(), childLimits(styled), make(chanSink, 1)).cfg; got.DOMLimits.ExternalStyleBytes != 256<<10 {
		t.Fatalf("stylesheets may have %d bytes", got.DOMLimits.ExternalStyleBytes)
	}
}

func TestFrameAcceptsWhatItsTreeAccepts(t *testing.T) {
	cfg := childLimits(Config{Profile: testProfile, MinFrame: time.Millisecond})
	cfg.Width, cfg.FrameHeight = 1920, 1200
	sink := make(chanSink, 256)
	l := New(t.Context(), cfg, sink)
	go l.Run()
	page := func(depth, spans int) string {
		return strings.Repeat("<div>", depth) + strings.Repeat("</div>", depth) + "<p>" + strings.Repeat("<i>x</i>", spans)
	}
	// The largest page that the tree takes.
	fits := func(src string) bool {
		_, err := dom.Parse(strings.NewReader(src), cfg.DOMLimits)
		return err == nil
	}
	depth, spans := 1, 1
	for fits(page(depth+1, 1)) {
		depth++
	}
	for step := 1024; step > 0; step /= 2 {
		for fits(page(depth, spans+step)) {
			spans += step
		}
	}
	if depth < 28 || spans < 950 {
		t.Fatalf("the tree takes only depth %d and %d elements", depth, spans)
	}
	l.LoadPage(page(depth, spans), "https://example.test/", netpolicy.New(netpolicy.Policy{}))
	deadline := time.After(patience)
	for {
		select {
		case m := <-sink:
			switch m := m.(type) {
			case LogMsg:
				t.Fatal(m.Line)
			case FrameMsg:
				if m.Err != nil {
					t.Fatal(m.Err)
				}
				return
			}
		case <-deadline:
			t.Fatal("no frame")
		}
	}
}
