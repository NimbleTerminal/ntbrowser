// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

package loop

import (
	"context"
	"fmt"
	"image"
	"image/color"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"nimbleterminal.dev/nthtml/document"

	"nimbleterminal.dev/ntbrowser/cookies"
	"nimbleterminal.dev/ntbrowser/dom"
	"nimbleterminal.dev/ntbrowser/jsvm"
	"nimbleterminal.dev/ntbrowser/netpolicy"
	"nimbleterminal.dev/ntbrowser/profile"
	"nimbleterminal.dev/ntbrowser/subres"
)

// posterSite serves a.png (red, 120×80), b.png (blue, 60×90) and slow.png, which
// waits for release. Any other path is an error.
type posterSite struct {
	*httptest.Server
	*hits
	asked   chan struct{} // for slow.png
	release chan struct{}
	headers chan http.Header
}

func newPosterSite(t *testing.T) *posterSite {
	s := &posterSite{hits: newHits(), asked: make(chan struct{}, 8), release: make(chan struct{}), headers: make(chan http.Header, 64)}
	a := pngBytes(t, 120, 80, posterA.(color.RGBA))
	b := pngBytes(t, 60, 90, posterB.(color.RGBA))
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.count(r)
		s.headers <- r.Header.Clone()
		switch r.URL.Path {
		case "/a.png":
			serve("image/png", a)(w, r)
		case "/b.png":
			serve("image/png", b)(w, r)
		case "/slow.png":
			s.asked <- struct{}{}
			select {
			case <-s.release:
			case <-r.Context().Done():
			}
			serve("image/png", a)(w, r)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(s.Close)
	return s
}

// posterLoop is a loop with page images, and with videos if media is on.
func posterLoop(t *testing.T, media bool, cfg subres.Config, store *cookies.Store) (*Loop, chanSink) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	p := testProfile
	p.Subresources = profile.SubAny
	if media {
		p = p.WithVideo()
	}
	p.Frames = profile.FramesOrigin
	sink := make(chanSink, 1024)
	l := New(ctx, Config{Profile: p, Width: 400, MinFrame: time.Millisecond, PaintDeadline: patience, Script: jsvm.Config{Slice: 5 * time.Second}, Subresources: cfg,
		SubresourceTransport: func(base string) subres.Transport { return posterFetcher(base, cfg, store) }}, sink)
	go l.Run()
	return l, sink
}

func posterFetcher(base string, cfg subres.Config, store *cookies.Store) *netpolicy.Fetcher {
	u, err := url.Parse(base)
	if err != nil {
		panic(err)
	}
	return netpolicy.New(netpolicy.Policy{Origin: u, AllowPrivate: true, AnyOrigin: cfg.Mode == subres.ModeAny, Cookies: store, NoDowngradeFrom: "http", MaxBody: 1 << 20, MaxInFlight: 6})
}

const bare = `<style>body{margin:0}video{display:block}</style>`

func videoSize(f FrameMsg) image.Point { return f.Result.Replaced[0].Bounds.Size() }

// A poster is an image of the page, whatever the reader may play. It gives the
// element its size, but makes it no video that could be started.
func TestPosterIsShown(t *testing.T) {
	for _, media := range []bool{false, true} {
		for _, c := range []struct {
			attrs string
			size  image.Point
			want  color.Color
		}{
			{`poster="a.png"`, image.Pt(120, 80), posterA},
			{`poster=" a.png "`, image.Pt(120, 80), posterA},
			{`poster="a.png" src="clip.mp4" tabindex=0`, image.Pt(120, 80), posterA},
			{`poster="b.png" width=30`, image.Pt(30, 45), posterB},
			{`poster="b.png" width=200 height=100`, image.Pt(200, 100), posterB},
			{`poster="b.png" width=200 height=100 style="width:100px;height:auto"`, image.Pt(100, 150), posterB},
			{`poster="b.png" style="width:100px;height:40px;object-fit:cover"`, image.Pt(100, 40), posterB},
		} {
			t.Run(fmt.Sprint(media, c.attrs), func(t *testing.T) {
				site := newPosterSite(t)
				l, sink := posterLoop(t, media, subres.Config{Mode: subres.ModeOrigin}, nil)
				l.LoadPage(bare+`<video id=v `+c.attrs+`>fallback</video>`, site.URL+"/", nil)
				f := frameWhere(t, sink, patience, func(f FrameMsg) bool {
					return f.Result != nil && len(f.Result.Replaced) == 1 && middle(t, f) == c.want
				})
				if videoSize(f) != c.size {
					t.Errorf("%v", videoSize(f))
				}
				for _, b := range f.Result.Boxes {
					if b.Text != "" {
						t.Errorf("text %q", b.Text)
					}
				}
				onLoop(l, func() {
					n := l.page.Tree.ByID("v")
					if on := media && strings.Contains(c.attrs, "src="); dom.Playable(n) != on || !strings.Contains(c.attrs, "tabindex") && dom.Focusable(n) != on {
						t.Errorf("playable %v, focusable %v", dom.Playable(n), dom.Focusable(n))
					}
				})
				if !media {
					l.ClickAt(centre(f.Result.Replaced[0].Bounds))
					noMessage(t, sink, 50*time.Millisecond, isVideo)
				}
			})
		}
	}
}

// The right picture shows in the end, whatever becomes of the address.
func TestPosterChanges(t *testing.T) {
	for _, media := range []bool{false, true} {
		t.Run(fmt.Sprint(media), func(t *testing.T) {
			site := newPosterSite(t)
			l, sink := posterLoop(t, media, subres.Config{Mode: subres.ModeOrigin}, nil)
			l.LoadPage(bare+`<video id=v src="clip.mp4" poster="a.png">fallback</video><script>const v=document.getElementById("v");for(const e of ["load","error"])v.addEventListener(e,()=>console.log("event "+e))</script>`, site.URL+"/", nil)
			shows := func(want color.Color, size image.Point) {
				t.Helper()
				frameWhere(t, sink, patience, func(f FrameMsg) bool {
					return f.Result != nil && len(f.Result.Replaced) == 1 && middle(t, f) == want && videoSize(f) == size
				})
			}
			// Without a poster, a video that can be played has its mark, and
			// another its fallback content.
			none := func() {
				t.Helper()
				if media {
					shows(marked, likelyVideo)
					return
				}
				frameWhere(t, sink, patience, func(f FrameMsg) bool { return f.Result != nil && len(f.Result.Replaced) == 0 })
			}
			run := func(js string) { l.post(func() { l.report(l.page.Sandbox.Eval("change.js", js)) }) }
			shows(posterA, image.Pt(120, 80))
			run(`v.poster="b.png"`)
			shows(posterB, image.Pt(60, 90))
			run(`v.removeAttribute("poster")`)
			none()
			run(`v.setAttribute("poster","b.png")`)
			shows(posterB, image.Pt(60, 90))
			run(`v.poster="missing.png"`)
			none()
			run(`v.poster="slow.png"`)
			<-site.asked
			run(`v.poster="b.png"`) // before the other has arrived
			shows(posterB, image.Pt(60, 90))
			close(site.release)
			run(`setTimeout(()=>console.log([v.poster.split("/").pop(),v.videoWidth,v.videoHeight,v.readyState].join()),100)`)
			var f FrameMsg
			waitFor(t, sink, func(m tea.Msg) bool {
				if frame, ok := m.(FrameMsg); ok && frame.Result != nil {
					f = frame
				}
				log, ok := m.(LogMsg)
				if ok && log.Line != "b.png,0,0,0" {
					t.Errorf("%q", log.Line)
				}
				return ok
			})
			if f.Result != nil && middle(t, f) != posterB {
				t.Errorf("then %v", middle(t, f))
			}
			for _, path := range []string{"/a.png", "/b.png", "/slow.png", "/missing.png"} {
				if n := site.get(path); n != 1 {
					t.Errorf("%d requests for %s", n, path)
				}
			}
		})
	}
}

// The picture of the player takes the poster's place until the reader stops it.
// Of a file, only the shape is known: the page's width stays.
func TestPosterGivesWayToThePicture(t *testing.T) {
	site := newPosterSite(t)
	l, sink := posterLoop(t, true, subres.Config{Mode: subres.ModeOrigin}, nil)
	l.LoadPage(bare+`<video id=v src="clip.mp4" poster="a.png"></video>`, site.URL+"/", nil)
	shows := func(want color.Color, size image.Point) {
		t.Helper()
		frameWhere(t, sink, patience, func(f FrameMsg) bool {
			return f.Result != nil && len(f.Result.Replaced) == 1 && middle(t, f) == want && videoSize(f) == size
		})
	}
	shows(posterA, image.Pt(120, 80))
	for _, c := range []struct {
		natural, frame, want image.Point
	}{
		{image.Point{}, image.Pt(32, 18), image.Pt(120, 68)},
		{image.Pt(200, 200), image.Pt(20, 20), image.Pt(200, 200)},
	} {
		press(t, l, "v")
		m := waitVideo(t, sink)
		st := playing(m)
		st.Phase, st.Shown, st.Natural, st.Width, st.Height = jsvm.VideoWaiting, false, image.Point{}, 0, 0
		l.SetVideo(m.Target, st) // nothing to show yet: the poster stays
		st = playing(m)
		st.Natural, st.Width, st.Height = c.natural, c.frame.X, c.frame.Y
		l.SetVideo(m.Target, st)
		shows(white, c.want)
		st.Phase = jsvm.VideoStopped
		l.SetVideo(m.Target, st)
		shows(posterA, c.want)
	}
	// Another source has its own size.
	l.post(func() { l.report(l.page.Sandbox.Eval("change.js", `document.getElementById("v").src="other.mp4"`)) })
	shows(posterA, image.Pt(120, 80))
}

// A poster holds up what an image of the page would, and no more: the load
// event waits for it, the first frame does not.
func TestSlowPoster(t *testing.T) {
	for _, tag := range []string{`<img src="slow.png">`, `<video poster="slow.png"></video>`} {
		t.Run(tag, func(t *testing.T) {
			site := newPosterSite(t)
			l, sink := posterLoop(t, false, subres.Config{Mode: subres.ModeOrigin}, nil)
			l.LoadPage(bare+tag+`<script>addEventListener("load",()=>console.log("complete"))</script>`, site.URL+"/", nil)
			<-site.asked
			nextFrame(t, sink)
			isDone := func(m tea.Msg) bool { log, ok := m.(LogMsg); return ok && log.Line == "complete" }
			noMessage(t, sink, 50*time.Millisecond, isDone)
			close(site.release)
			waitFor(t, sink, isDone)
		})
	}
}

func TestPosterOfThePageBefore(t *testing.T) {
	site := newPosterSite(t)
	l, sink := posterLoop(t, true, subres.Config{Mode: subres.ModeOrigin}, nil)
	l.LoadPage(bare+`<video poster="slow.png"></video>`, site.URL+"/", nil)
	<-site.asked
	l.LoadPage(bare+`<video id=v src="clip.mp4"></video><p>next</p>`, site.URL+"/next", nil)
	close(site.release)
	frameWhere(t, sink, patience, func(f FrameMsg) bool {
		return f.Result != nil && len(f.Result.Replaced) == 1 && f.Result.Replaced[0].ID == "v" && middle(t, f) == marked
	})
	noMessage(t, sink, 100*time.Millisecond, func(m tea.Msg) bool {
		f, ok := m.(FrameMsg)
		return ok && f.Result != nil && middle(t, f) != marked
	})
}

// Whatever keeps an <img> from being fetched or shown keeps a poster from it.
func TestPosterHasTheLimitsOfAnImage(t *testing.T) {
	for name, c := range map[string]struct {
		cfg     subres.Config
		other   bool // site
		first   string
		warning string
		asked   bool
	}{
		"none are fetched":   {cfg: subres.Config{Mode: subres.ModeOff}},
		"of another site":    {cfg: subres.Config{Mode: subres.ModeOrigin}, other: true, warning: "not allowlisted"},
		"one image too many": {cfg: subres.Config{Mode: subres.ModeAny, MaxImages: 1}, first: "b.png", warning: "more than 1 images"},
		"too many pixels":    {cfg: subres.Config{Mode: subres.ModeAny, MaxImagePixels: 120*80 - 1}, warning: "pixel budget", asked: true},
		"too many bytes":     {cfg: subres.Config{Mode: subres.ModeAny, MaxImageBytes: 50}, warning: "over 50 bytes", asked: true},
	} {
		t.Run(name, func(t *testing.T) {
			site := newPosterSite(t)
			l, sink := posterLoop(t, true, c.cfg, nil)
			page, base := bare+`<video poster="`+site.URL+`/a.png" src="clip.mp4"></video>`, site.URL+"/"
			if c.other {
				base = "http://other.test/"
			}
			if c.first != "" {
				page = `<img src="` + c.first + `">` + page
			}
			l.LoadPage(page, base, nil)
			f := frameWhere(t, sink, patience, func(f FrameMsg) bool {
				return f.Result != nil && len(f.Result.Replaced) == 1 && (c.warning == "" || strings.Contains(strings.Join(f.Warnings, "\n"), c.warning))
			})
			if middle(t, f) != marked || videoSize(f) != likelyVideo {
				t.Errorf("%v, %v", middle(t, f), videoSize(f))
			}
			if got := site.get("/a.png"); (got == 1) != c.asked {
				t.Errorf("%d requests", got)
			}
		})
	}
}

// A page that is too much with its images shows without them, posters included.
func TestTooManyPosters(t *testing.T) {
	site := newPosterSite(t)
	cfg := subres.Config{Mode: subres.ModeOrigin}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	sink := make(chanSink, 512)
	l := New(ctx, Config{Profile: testProfile, Width: 400, MinFrame: time.Millisecond, RenderLimit: document.Limits{Height: 3000, LayoutHeight: 3000}, Subresources: cfg,
		SubresourceTransport: func(base string) subres.Transport { return posterFetcher(base, cfg, nil) }}, sink)
	go l.Run()
	l.LoadPage(bare+strings.Repeat(`<video poster="a.png"></video>`, 60)+`<p>the end`, site.URL+"/", nil)
	f := frameWhere(t, sink, patience, func(f FrameMsg) bool {
		return strings.Contains(strings.Join(f.Warnings, "\n"), "rendered without them")
	})
	if f.Err != nil || f.Result == nil || len(f.Result.Replaced) != 0 {
		t.Errorf("%v", f.Err)
	}
}

// posterRealms runs a test in a page and in a sandboxed iframe of it. The page
// is at site.URL, and the store holds a cookie for that. log waits for a line of
// the document's console.
func posterRealms(t *testing.T, site *posterSite, page string, test func(t *testing.T, framed bool, log func(prefix string) string)) {
	for _, framed := range []bool{false, true} {
		t.Run(fmt.Sprintf("framed=%v", framed), func(t *testing.T) {
			store, page := cookies.New(), page
			store.SetDocument(site.URL+"/", "session=1")
			cfg := subres.Config{Mode: subres.ModeAny}
			l, sink := posterLoop(t, true, cfg, store)
			if framed {
				page = frameOf("f", `sandbox="allow-scripts"`, page)
			}
			l.LoadPage(page, site.URL+"/", posterFetcher(site.URL+"/", cfg, store))
			test(t, framed, func(prefix string) (line string) {
				t.Helper()
				waitFor(t, sink, func(m tea.Msg) bool {
					log, ok := m.(LogMsg)
					if ok && strings.Contains(log.Line, "Error") {
						t.Fatal(log.Line)
					}
					_, line, ok = strings.Cut(log.Line, prefix)
					return ok
				})
				return line
			})
		})
	}
}

// Page script learns of a poster what it learns of any image that it shows: how
// large it is, by the layout. The video says nothing of it.
func TestPosterTellsNoMoreThanAnImage(t *testing.T) {
	own, other := newPosterSite(t), newPosterSite(t)
	for name, at := range map[string]string{"own site": own.URL, "another site": other.URL} {
		t.Run(name, func(t *testing.T) {
			posterRealms(t, own, bare+`<video id=v poster="`+at+`/a.png"></video><img id=i src="`+at+`/b.png"><script>
const v=document.getElementById("v"), i=document.getElementById("i"), heard=[];
for (const e of ["load","error","loadstart","loadedmetadata","loadeddata","durationchange","resize","canplay","emptied"]) v.addEventListener(e, () => heard.push(e));
const size = n => { const r = n.getBoundingClientRect(); return r.width+"x"+r.height };
const both = new ResizeObserver(() => { if (size(v)==="120x80" && size(i)==="60x90") setTimeout(() => console.log("knows "+[size(v), size(i), i.naturalWidth, v.videoWidth, v.videoHeight, v.readyState, v.duration, heard.length].join()), 50) });
both.observe(v); both.observe(i);
</script>`, func(t *testing.T, _ bool, log func(string) string) {
				if got := log("knows "); got != "120x80,60x90,60,0,0,0,NaN,0" {
					t.Error(got)
				}
			})
		})
	}
}

// A poster is asked for as an <img> is: with the cookies of the page's own site,
// with none in an iframe, and never with a word of who asks.
func TestPosterIsAskedForAsAnImage(t *testing.T) {
	own, other := newPosterSite(t), newPosterSite(t)
	for name, site := range map[string]*posterSite{"own site": own, "another site": other} {
		t.Run(name, func(t *testing.T) {
			posterRealms(t, own, bare+`<video poster="`+site.URL+`/a.png"></video><img src="`+site.URL+`/b.png">`, func(t *testing.T, framed bool, _ func(string) string) {
				a, b := <-site.headers, <-site.headers
				if fmt.Sprint(a) != fmt.Sprint(b) {
					t.Errorf("one was asked for with %v, the other with %v", a, b)
				}
				if want := site == own && !framed; (a.Get("Cookie") == "session=1") != want || !want && a.Get("Cookie") != "" {
					t.Errorf("cookie %q", a.Get("Cookie"))
				}
			})
		})
	}
}

// The most videos that a page can hold, with the most images, take a frame no
// longer than as many <img>, and half of them about half as long.
func TestMostPostersInTime(t *testing.T) {
	if raceDetector {
		t.Skip("measures time, which the race detector changes")
	}
	big := pngBytes(t, 500, 500, posterA.(color.RGBA)) // 64 of them are all the pixels that a page may have
	srv := httptest.NewServer(http.HandlerFunc(serve("image/png", big)))
	defer srv.Close()
	most := dom.DefaultLimits.Nodes - 10
	frame := func(tag string, n int) time.Duration {
		l, sink := posterLoop(t, true, subres.Config{Mode: subres.ModeAny}, nil)
		var page strings.Builder
		page.WriteString(bare + `<style>video,img{display:inline-block;width:4px;height:4px}</style>`)
		for i := range n {
			fmt.Fprintf(&page, tag, i%64)
		}
		l.LoadPage(page.String(), srv.URL+"/", nil)
		waitFor(t, sink, func(m tea.Msg) bool { _, ok := m.(documentLoadedMsg); return ok })
		frameWhere(t, sink, patience, func(f FrameMsg) bool {
			if f.Err != nil {
				t.Fatal(f.Err)
			}
			if f.Result == nil {
				return false
			}
			img, err := f.Result.Paint(context.Background(), image.Rect(0, 0, 4, 4), 1)
			return err == nil && img.At(2, 2) == posterA
		})
		best := time.Hour
		for range 2 {
			onLoop(l, func() { l.page.Tree.MarkDirty(); l.scheduleFrame() })
			start := time.Now()
			nextFrame(t, sink)
			best = min(best, time.Since(start))
		}
		return best
	}
	images, all, half := frame(`<img src="/%d.png">`, most), frame(`<video poster="/%d.png"></video>`, most), frame(`<video poster="/%d.png"></video>`, most/2)
	t.Logf("a frame of %d images %v, of as many videos %v, of half %v", most, images, all, half)
	const slack = 50 * time.Millisecond
	if all > 3*half+slack || all > 3*images+slack {
		t.Error("too slow")
	}
}
