// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

package jsvm

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/grafana/sobek"

	"nimbleterminal.dev/ntbrowser/dom"
)

// videoRig is a page with a <video> and a host that only records.
type videoRig struct {
	*testing.T
	s      *Sandbox
	h      *nopHost
	now    time.Time
	sent   []VideoCommand
	start  uint64 // the newest that the host was asked for
	refuse error
}

func newVideoRig(t *testing.T, cfg Config) *videoRig {
	t.Helper()
	tree, err := dom.Parse(strings.NewReader(`<body><div id=box><video id=v src="/live.m3u8"></video></div><button id=b>Play</button></body>`), dom.Limits{})
	if err != nil {
		t.Fatal(err)
	}
	r := &videoRig{T: t, h: &nopHost{}, now: time.UnixMilli(1_000_000)}
	cfg.Clock = func() time.Time { return r.now }
	cfg.Location = "https://site.test/page"
	cfg.Video = func(c VideoCommand) error {
		r.sent = append(r.sent, c)
		if c.Kind == VideoPlay {
			r.start = c.Start
		}
		return r.refuse
	}
	cfg.VideoSource = func(id dom.NodeID) string {
		src, _ := tree.Node(id).Attr("src")
		return src
	}
	if cfg.CanPlay == nil {
		cfg.CanPlay = func(mime string) string {
			if mime == "video/mp4" {
				return "maybe"
			}
			return ""
		}
	}
	r.s = New(cfg, tree, r.h)
	t.Cleanup(r.s.Close)
	r.eval(`var log = [], v = document.getElementById('v'), b = document.getElementById('b'), onclick;
function assert(x, m) { if (!x) throw Error(m || 'assertion failed') }
function take() { const s = log.join(' '); log = []; return s }
function play(w) { return (w || v).play().then(() => log.push('ok'), e => log.push(e.name)) }
function follow(w) {
 for (const t of ['loadstart', 'loadedmetadata', 'canplay', 'play', 'playing', 'waiting', 'timeupdate', 'seeking', 'seeked', 'pause', 'ended', 'error', 'emptied'])
  w.addEventListener(t, e => { assert(e.isTrusted && !e.bubbles && e.target === w); if (t !== 'timeupdate') log.push(t) });
}`)
	return r
}

func (r *videoRig) eval(src string) {
	r.Helper()
	if err := r.s.Eval("video.js", src); err != nil {
		r.Fatal(err)
	}
}

// want runs script tasks that are due, and compares what the page logged.
func (r *videoRig) want(log string) {
	r.Helper()
	r.turn()
	r.wantValue("take()", log)
}

func (r *videoRig) wantValue(expr, want string) {
	r.Helper()
	if got := evalString(r.T, r.s, "String("+expr+")"); got != want {
		r.Fatalf("%s = %q, want %q", expr, got, want)
	}
}

func (r *videoRig) turn() {
	for r.h.later != nil {
		fn := r.h.later
		r.h.later = nil
		fn()
	}
}

func (r *videoRig) node(id string) dom.NodeID {
	r.Helper()
	n := r.s.tree.ByID(id)
	if n == nil {
		r.Fatalf("no element %q", id)
	}
	return n.ID()
}

// press is a reader's click on an element, without its default action.
func (r *videoRig) press(id string) Press {
	r.Helper()
	p := r.s.NewPress()
	if _, err := r.s.Dispatch(Event{Type: "click", Target: r.node(id), Press: p}); err != nil {
		r.Fatal(err)
	}
	return p
}

func (r *videoRig) state(st VideoState) {
	r.Helper()
	if st.Start == 0 {
		st.Start = r.start
	}
	if err := r.s.SetVideo(r.node("v"), st); err != nil {
		r.Fatal(err)
	}
}

func (r *videoRig) kinds() []VideoKind {
	var out []VideoKind
	for _, c := range r.sent {
		out = append(out, c.Kind)
	}
	return out
}

// playing has the reader start the video and the first picture shown.
func (r *videoRig) playing() {
	r.Helper()
	r.eval(`b.onclick = () => { play() }`)
	r.press("b")
	r.state(VideoState{Phase: VideoPlaying, Width: 640, Height: 360, Duration: time.Minute})
	r.eval(`b.onclick = null`)
	r.turn()
	r.eval(`log = []`)
	r.sent = r.sent[:0:0]
}

func TestPlayNeedsAPress(t *testing.T) {
	key := func(k string) func(*videoRig) {
		return func(r *videoRig) {
			r.eval(`addEventListener('keydown', () => { play() })`)
			if _, err := r.s.Dispatch(Event{Type: "keydown", Key: k, Press: r.s.NewPress()}); err != nil {
				r.Fatal(err)
			}
		}
	}
	refused := map[string]func(*videoRig){
		"load": func(r *videoRig) { r.eval(`play()`) },
		"timer": func(r *videoRig) {
			r.eval(`var timer = () => { play() }`)
			fn, _ := sobek.AssertFunction(r.s.vm.Get("timer"))
			if err := r.s.Run(func(*sobek.Runtime) error { _, err := fn(sobek.Undefined()); return err }); err != nil {
				r.Fatal(err)
			}
		},
		"message": func(r *videoRig) {
			r.eval(`addEventListener('message', () => { play() }); dispatchEvent(new MessageEvent('message'))`)
		},
		"script click": func(r *videoRig) {
			r.eval(`b.onclick = () => { play() }; b.dispatchEvent(new MouseEvent('click'))`)
		},
		"later turn": func(r *videoRig) {
			r.eval(`var settle; b.onclick = () => { new Promise(f => settle = f).then(() => play()) }`)
			r.press("b")
			r.eval(`settle()`)
		},
		"no press": func(r *videoRig) {
			r.eval(`b.onclick = () => { play() }`)
			if _, err := r.s.Dispatch(Event{Type: "click", Target: r.node("b")}); err != nil {
				r.Fatal(err)
			}
		},
		"old press": func(r *videoRig) {
			r.eval(`b.onclick = () => { play() }`)
			p := r.s.NewPress()
			r.s.NewPress()
			if _, err := r.s.Dispatch(Event{Type: "click", Target: r.node("b"), Press: p}); err != nil {
				r.Fatal(err)
			}
		},
		"after an interrupt": func(r *videoRig) {
			r.eval(`b.onclick = () => { for (;;); }`)
			if _, err := r.s.Dispatch(Event{Type: "click", Target: r.node("b"), Press: r.s.NewPress()}); err == nil {
				r.Fatal("the watchdog did not interrupt the click")
			}
			r.eval(`play()`)
		},
		"after a panic": func(r *videoRig) {
			r.eval(`b.onclick = () => { v.canPlayType('panic') }`)
			if _, err := r.s.Dispatch(Event{Type: "click", Target: r.node("b"), Press: r.s.NewPress()}); err == nil {
				r.Fatal("the click did not fail")
			}
			r.eval(`play()`)
		},
	}
	for _, k := range []string{"Tab", "Shift+Tab", "Escape", "ArrowUp", "ArrowDown", "ArrowLeft", "ArrowRight", "PageUp", "PageDown", "j", "k", "Enter", " "} {
		refused["key "+k] = key(k)
	}
	for name, act := range refused {
		t.Run(name, func(t *testing.T) {
			r := newVideoRig(t, Config{Slice: 100 * time.Millisecond, CanPlay: func(mime string) string {
				if mime == "panic" {
					panic("the host failed")
				}
				return ""
			}})
			act(r)
			r.want("NotAllowedError")
			if len(r.sent) != 0 {
				t.Fatalf("sent %+v", r.sent)
			}
			r.wantValue("v.paused", "true")
		})
	}
	for name, handler := range map[string]string{
		"directly":     `play()`,
		"in a promise": `Promise.resolve().then(() => {}).then(() => play())`,
	} {
		t.Run(name, func(t *testing.T) {
			r := newVideoRig(t, Config{})
			r.eval(`b.onclick = () => { ` + handler + ` }`)
			p := r.press("b")
			if len(r.sent) != 1 || r.sent[0].Kind != VideoPlay || r.sent[0].Node != r.node("v") || r.sent[0].Href != "/live.m3u8" || r.sent[0].Start == 0 {
				t.Fatalf("sent %+v", r.sent)
			}
			if !r.s.PressUsed(p) {
				t.Fatal("the press can start another video")
			}
			r.want("")
		})
	}
	t.Run("one press, one video", func(t *testing.T) {
		r := newVideoRig(t, Config{})
		r.eval(`var w = document.createElement('video'); w.src = '/other.mp4'; document.body.appendChild(w);
b.onclick = () => { play(); play(w); play(w) }`)
		r.press("b")
		r.want("NotAllowedError NotAllowedError")
		if len(r.sent) != 1 || r.sent[0].Node != r.node("v") {
			t.Fatalf("sent %+v", r.sent)
		}
	})
}

func TestRestartNeedsAPress(t *testing.T) {
	paused := func(r *videoRig) { r.state(VideoState{Phase: VideoPaused}) }
	for name, act := range map[string]func(*videoRig){
		"the reader's pause": paused,
		"a script's pause":   func(r *videoRig) { r.eval(`v.pause()`) },
		"both, the reader first": func(r *videoRig) {
			paused(r)
			r.eval(`v.pause()`)
		},
		"both, the script first": func(r *videoRig) {
			r.eval(`v.pause()`)
			paused(r)
		},
		"a new src": func(r *videoRig) { r.eval(`v.src = '/next.m3u8'`) },
		"load()":    func(r *videoRig) { r.eval(`v.load()`) },
		"Esc":       func(r *videoRig) { r.state(VideoState{Phase: VideoStopped}) },
		"the end":   func(r *videoRig) { r.state(VideoState{Phase: VideoEnded}) },
	} {
		t.Run(name, func(t *testing.T) {
			r := newVideoRig(t, Config{})
			r.playing()
			start := r.sent
			act(r)
			r.turn()
			r.eval(`log = []; play()`)
			r.want("NotAllowedError")
			if slices.Contains(r.kinds(), VideoPlay) {
				t.Fatalf("sent %+v after %+v", r.sent, start)
			}
			r.wantValue("v.paused", "true")
			r.eval(`b.onclick = () => { play() }`)
			r.press("b")
			if kinds := r.kinds(); len(kinds) == 0 || kinds[len(kinds)-1] != VideoPlay {
				t.Fatalf("a new press did not start it: %+v", r.sent)
			}
			r.state(VideoState{Phase: VideoPlaying})
			r.want("ok")
		})
	}
}

func TestPlaySettles(t *testing.T) {
	phase := func(p VideoPhase) func(*videoRig) {
		return func(r *videoRig) { r.state(VideoState{Phase: p, Reason: "status 404 from other.test"}) }
	}
	for name, c := range map[string]struct {
		act  func(*videoRig)
		want string
		stop bool // the host is told
		code string
	}{
		"first picture":   {act: phase(VideoPlaying), want: "ok"},
		"Esc at a prompt": {act: phase(VideoDenied), want: "NotAllowedError"},
		"not a video":     {act: phase(VideoFailed), want: "NotSupportedError", code: "4"},
		"another start":   {act: phase(VideoReplaced), want: "AbortError"},
		"Esc":             {act: phase(VideoStopped), want: "AbortError"},
		"pause()":         {act: func(r *videoRig) { r.eval(`v.pause()`) }, want: "AbortError", stop: true},
		"load()":          {act: func(r *videoRig) { r.eval(`v.load()`) }, want: "AbortError", stop: true},
		"a new src":       {act: func(r *videoRig) { r.eval(`v.setAttribute('src', '/next.m3u8')`) }, want: "AbortError", stop: true},
		"no src":          {act: func(r *videoRig) { r.eval(`v.removeAttribute('src')`) }, want: "AbortError", stop: true},
		"removal": {act: func(r *videoRig) {
			r.eval(`v.remove()`)
			r.s.CheckVideo()
		}, want: "AbortError", stop: true},
		"already over": {act: func(r *videoRig) { r.state(VideoState{Phase: VideoPlaying}); r.state(VideoState{Phase: VideoEnded}) }, want: "ok"},
		// The states between may have been skipped: these can only follow a picture.
		"over at once":   {act: phase(VideoEnded), want: "ok"},
		"paused at once": {act: phase(VideoPaused), want: "ok"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newVideoRig(t, Config{})
			r.eval(`b.onclick = () => { play() }`)
			r.press("b")
			r.want("")
			r.wantValue("v.paused", "false")
			r.wantValue("v.error", "null")
			r.sent = r.sent[:1:1]
			c.act(r)
			r.want(c.want)
			if got := r.kinds()[1:]; c.stop != slices.Equal(got, []VideoKind{VideoStop}) || !c.stop && len(got) != 0 {
				t.Fatalf("sent %+v", r.sent)
			}
			code := "null"
			if c.code != "" {
				code = c.code
				if len(r.h.lines) != 1 || !strings.Contains(r.h.lines[0], "status 404 from other.test") {
					t.Fatalf("the console says %q", r.h.lines)
				}
				r.wantValue("v.error.message.includes('other.test')", "false")
				r.wantValue("v.error.MEDIA_ERR_SRC_NOT_SUPPORTED", "4")
			}
			r.wantValue("v.error && v.error.code", code)
		})
	}
	for name, change := range map[string]func(*videoRig, *Config){
		"the host refuses":  func(r *videoRig, _ *Config) { r.refuse = errors.New("media=off") },
		"no source":         func(r *videoRig, _ *Config) { r.eval(`v.removeAttribute('src')`) },
		"no video possible": func(r *videoRig, cfg *Config) { cfg.Video = nil },
	} {
		t.Run(name, func(t *testing.T) {
			r := newVideoRig(t, Config{})
			change(r, &r.s.cfg)
			r.eval(`follow(v); b.onclick = () => { play() }`)
			r.press("b")
			r.want("NotSupportedError error")
			r.wantValue("v.error.code", "4")
			r.wantValue("v.paused", "true")
		})
	}
	t.Run("while it plays", func(t *testing.T) {
		r := newVideoRig(t, Config{})
		r.playing()
		r.eval(`play()`)
		r.want("ok")
		if len(r.sent) != 0 {
			t.Fatalf("sent %+v", r.sent)
		}
	})
	t.Run("while it starts", func(t *testing.T) {
		r := newVideoRig(t, Config{})
		r.eval(`b.onclick = () => { play() }`)
		r.press("b")
		r.eval(`play()`)
		r.want("")
		r.state(VideoState{Phase: VideoPlaying})
		r.want("ok ok")
		if len(r.sent) != 1 {
			t.Fatalf("sent %+v", r.sent)
		}
	})
}

func TestDefaultStart(t *testing.T) {
	r := newVideoRig(t, Config{})
	r.eval(`follow(v)`)
	if err := r.s.StartVideo(r.node("v"), 0); err != nil || len(r.sent) != 0 {
		t.Fatalf("no press: %v, sent %+v", err, r.sent)
	}
	p := r.press("v")
	for range 2 {
		if err := r.s.StartVideo(r.node("v"), p); err != nil {
			t.Fatal(err)
		}
	}
	if len(r.sent) != 1 || r.sent[0].Kind != VideoPlay || r.sent[0].Href != "/live.m3u8" {
		t.Fatalf("sent %+v", r.sent)
	}
	r.state(VideoState{Phase: VideoPlaying})
	r.want("loadstart loadedmetadata canplay play playing")

	r = newVideoRig(t, Config{})
	r.eval(`v.onclick = () => { play() }`)
	if err := r.s.StartVideo(r.node("v"), r.press("v")); err != nil || len(r.sent) != 1 {
		t.Fatalf("after play(): %v, sent %+v", err, r.sent)
	}

	r = newVideoRig(t, Config{Slice: 20 * time.Millisecond, Strikes: 1})
	if err := r.s.Eval("loop.js", `for (;;);`); err == nil {
		t.Fatal("the loop ended")
	}
	if err := r.s.StartVideo(r.node("v"), r.s.NewPress()); !errors.Is(err, ErrDisabled) || len(r.sent) != 0 {
		t.Fatalf("scripts stopped: %v, sent %+v", err, r.sent)
	}
}

func TestVideoEvents(t *testing.T) {
	r := newVideoRig(t, Config{})
	r.eval(`follow(v); v.onplay = e => log.push('onplay'); b.onclick = () => { play() }`)
	r.press("b")
	r.want("loadstart")
	r.state(VideoState{})
	r.want("")
	r.state(VideoState{Phase: VideoPlaying, Duration: time.Minute})
	r.want("loadedmetadata canplay play onplay playing ok")
	r.eval(`v.onplay = null`)
	r.state(VideoState{Phase: VideoWaiting, Position: time.Second, Duration: time.Minute})
	r.want("waiting")
	r.wantValue("v.paused", "false")
	r.state(VideoState{Phase: VideoPlaying, Position: 2 * time.Second, Duration: time.Minute})
	r.want("canplay playing")

	// The reader's Space, which the page hears of but did not ask for.
	r.state(VideoState{Phase: VideoPaused})
	r.want("pause")
	r.wantValue("v.paused", "true")
	r.state(VideoState{Phase: VideoPlaying})
	r.want("play playing")
	r.wantValue("v.paused", "false")

	r.state(VideoState{Phase: VideoStopped})
	r.want("pause")
	r.wantValue("v.paused + ' ' + v.getAttribute('src')", "true /live.m3u8")
	r.eval(`v.load()`)
	r.want("emptied")

	r.press("b")
	r.state(VideoState{Phase: VideoPlaying})
	r.want("loadstart loadedmetadata canplay play playing ok")
	r.state(VideoState{Phase: VideoEnded})
	r.want("pause ended")
	r.wantValue("v.ended + ' ' + v.paused", "true true")
	r.press("b")
	r.wantValue("v.ended", "false")
	r.state(VideoState{Phase: VideoPlaying})
	r.want("canplay play playing ok") // the same video: nothing is loaded anew
	r.state(VideoState{Phase: VideoFailed, Reason: "the stream ended early"})
	r.want("pause error")
	r.wantValue("v.error.code", "2")

	ticks := 0
	r = newVideoRig(t, Config{})
	r.eval(`var ticks = 0; v.ontimeupdate = () => ticks++`)
	r.playing()
	r.eval(`ticks = 0`)
	for i := range 20 {
		r.now = r.now.Add(50 * time.Millisecond)
		r.state(VideoState{Phase: VideoPlaying, Position: time.Duration(i+1) * 50 * time.Millisecond})
	}
	if ticks = int(evalNumber(r, "ticks")); ticks < 3 || ticks > 4 {
		t.Fatalf("%d timeupdate events in a second", ticks)
	}
}

func evalNumber(r *videoRig, expr string) (f float64) {
	r.Helper()
	if err := r.s.Run(func(vm *sobek.Runtime) error {
		v, err := vm.RunString(expr)
		if err == nil {
			f = v.ToFloat()
		}
		return err
	}); err != nil {
		r.Fatal(err)
	}
	return f
}

func TestVideoProperties(t *testing.T) {
	r := newVideoRig(t, Config{})
	r.eval(`follow(v); var e = 0;
assert(v instanceof HTMLVideoElement && v instanceof HTMLMediaElement && v instanceof HTMLElement);
assert(document.createElement('video') instanceof HTMLVideoElement);
for (const make of [() => new HTMLVideoElement, () => new HTMLMediaElement, () => new MediaError, () => new TimeRanges])
 try { make() } catch (x) { if (x instanceof TypeError) e++ }
assert(e === 4);
assert(HTMLMediaElement.HAVE_ENOUGH_DATA === 4 && v.HAVE_FUTURE_DATA === 3 && v.HAVE_NOTHING === 0);
assert(HTMLMediaElement.NETWORK_NO_SOURCE === 3 && v.NETWORK_EMPTY === 0 && MediaError.MEDIA_ERR_NETWORK === 2);
assert(v.paused && !v.ended && !v.seeking && v.error === null && v.readyState === 0 && v.networkState === 1);
assert(document.createElement('video').networkState === 0);
assert(v.src === 'https://site.test/live.m3u8' && v.currentSrc === '' && v.currentTime === 0 && Number.isNaN(v.duration));
assert(v.videoWidth === 0 && v.videoHeight === 0 && v.buffered.length === 0 && v.seekable.length === 0);
assert(v.canPlayType('video/mp4') === 'maybe' && v.canPlayType('application/vnd.apple.mpegurl') === '');
assert(!v.autoplay && !v.loop && !v.controls && !v.playsInline && !v.muted && v.volume === 1 && v.playbackRate === 1);
v.autoplay = v.loop = v.controls = v.playsInline = v.muted = true; v.volume = .5; v.playbackRate = 2;
assert(v.hasAttribute('autoplay') && v.hasAttribute('loop') && v.hasAttribute('controls') && v.hasAttribute('playsinline'));
assert(v.muted && !v.hasAttribute('muted') && v.volume === .5 && v.playbackRate === 1);
v.volume = 0; e = ''; try { v.volume = 2 } catch (x) { e = x.name } assert(e === 'IndexSizeError' && v.volume === 0);
v.poster = '/p.png'; v.preload = 'none'; assert(v.poster === 'https://site.test/p.png' && v.preload === 'none');
e = ''; try { HTMLMediaElement.prototype.play.call(b) } catch (x) { e = x.name } assert(e === 'TypeError');
v.currentTime = 30; assert(v.currentTime === 0);`)
	if len(r.sent) != 0 {
		t.Fatalf("reading and setting sent %+v", r.sent)
	}
	r.eval(`b.onclick = () => { play() }`)
	r.press("b")
	r.wantValue("v.videoWidth + ' ' + v.readyState + ' ' + v.networkState + ' ' + v.currentSrc", "0 0 2 https://site.test/live.m3u8")
	r.state(VideoState{Phase: VideoPlaying, Width: 1280, Height: 720, Duration: 90 * time.Second, Position: 10 * time.Second, Buffered: 20 * time.Second})
	r.want("loadstart loadedmetadata canplay play playing ok")
	r.eval(`assert(v.readyState >= 3 && !v.paused && v.videoWidth === 1280 && v.videoHeight === 720 && v.duration === 90 && v.currentTime === 10);
assert(v.seekable.length === 1 && v.seekable.start(0) === 0 && v.seekable.end(0) === 90);
assert(v.buffered.length === 1 && v.buffered.start(0) === 10 && v.buffered.end(0) === 30);
e = ''; try { v.buffered.end(1) } catch (x) { e = x.name } assert(e === 'IndexSizeError');`)

	// A seek counts at once; a state from before it must not undo it.
	r.sent = r.sent[:1:1]
	r.eval(`v.currentTime = 30; assert(v.currentTime === 30 && v.seeking)`)
	if len(r.sent) != 2 || r.sent[1].Kind != VideoSeek || r.sent[1].At != 30*time.Second || r.sent[1].Start != r.sent[0].Start {
		t.Fatalf("sent %+v", r.sent)
	}
	r.want("seeking")
	r.state(VideoState{Phase: VideoPlaying, Duration: 90 * time.Second, Position: 11 * time.Second})
	r.want("")
	r.wantValue("v.currentTime + ' ' + v.seeking", "30 true")
	r.state(VideoState{Phase: VideoPlaying, Duration: 90 * time.Second, Position: 30 * time.Second, Seq: r.sent[1].Seq})
	r.want("seeked")
	r.wantValue("v.currentTime + ' ' + v.seeking", "30 false")
	r.eval(`v.currentTime = 1e9; v.currentTime = -5`)
	if n := len(r.sent); r.sent[n-2].At != 90*time.Second || r.sent[n-1].At != 0 {
		t.Fatalf("sent %+v", r.sent)
	}
	r.eval(`e = ''; try { v.currentTime = NaN } catch (x) { e = x.name } assert(e === 'TypeError')`)

	r.state(VideoState{Phase: VideoPlaying, Seq: r.sent[len(r.sent)-1].Seq})
	r.want("seeking seeked")

	// So does a pause.
	r.playing()
	r.eval(`v.pause(); v.pause(); assert(v.paused)`)
	if kinds := r.kinds(); !slices.Equal(kinds, []VideoKind{VideoPause}) {
		t.Fatalf("sent %+v", r.sent)
	}
	seq := r.sent[0].Seq
	r.want("pause")
	r.state(VideoState{Phase: VideoPlaying, Start: r.sent[0].Start})
	r.want("")
	r.state(VideoState{Phase: VideoPaused, Start: r.sent[0].Start, Seq: seq})
	r.want("")
	r.state(VideoState{Phase: VideoPlaying, Start: r.sent[0].Start, Seq: seq})
	r.want("play playing")

	r = newVideoRig(t, Config{})
	r.playing()
	r.state(VideoState{Phase: VideoPlaying, Start: 1, Live: true, Position: 5 * time.Second})
	r.eval(`assert(v.duration === Infinity && v.seekable.length === 0 && v.currentTime === 5); v.currentTime = 1; assert(v.currentTime === 5)`)
	r.state(VideoState{Phase: VideoPlaying, Start: 1, Live: true, Position: 6 * time.Second})
	r.wantValue("v.currentTime", "6")
	if len(r.sent) != 0 {
		t.Fatalf("sent %+v", r.sent)
	}
}

func TestStaleVideoState(t *testing.T) {
	r := newVideoRig(t, Config{})
	r.playing()
	old := uint64(1)
	r.eval(`v.src = '/next.m3u8'`)
	r.turn()
	r.eval(`follow(v); b.onclick = () => { play() }`)
	r.press("b")
	r.want("loadstart")
	for _, phase := range []VideoPhase{VideoPlaying, VideoEnded, VideoFailed, VideoStopped, VideoDenied} {
		if err := r.s.SetVideo(r.node("v"), VideoState{Start: old, Phase: phase, Width: 1}); err != nil {
			t.Fatal(err)
		}
	}
	r.want("")
	r.wantValue("v.videoWidth + ' ' + v.paused", "0 false")
	if err := r.s.SetVideo(99999, VideoState{Start: old}); err != nil {
		t.Fatal(err)
	}
	r.state(VideoState{Phase: VideoStopped})
	r.want("AbortError")
	r.state(VideoState{Phase: VideoPlaying}) // the start is over
	r.want("")
}

func TestVideoListenersCannotLoop(t *testing.T) {
	r := newVideoRig(t, Config{})
	r.eval(`for (const t of ['pause', 'ended', 'error']) v.addEventListener(t, () => { log.push(t); play() })`)
	r.playing()
	r.state(VideoState{Phase: VideoPaused})
	r.want("pause NotAllowedError")
	r.state(VideoState{Phase: VideoPlaying})
	r.state(VideoState{Phase: VideoEnded})
	r.want("pause NotAllowedError ended NotAllowedError")
	r.playing()
	r.state(VideoState{Phase: VideoFailed})
	r.want("pause NotAllowedError error NotAllowedError")
	if len(r.sent) != 0 {
		t.Fatalf("sent %+v", r.sent)
	}

	r = newVideoRig(t, Config{})
	r.playing()
	r.eval(`v.addEventListener('waiting', () => v.remove())`)
	id, start := r.node("v"), r.start
	r.state(VideoState{Start: start, Phase: VideoWaiting})
	r.s.CheckVideo()
	r.s.CheckVideo()
	if err := r.s.SetVideo(id, VideoState{Start: start, Phase: VideoWaiting}); err != nil {
		t.Fatal(err)
	}
	if kinds := r.kinds(); !slices.Equal(kinds, []VideoKind{VideoStop}) {
		t.Fatalf("sent %+v", r.sent)
	}
	// Moving it in the document is no removal.
	r = newVideoRig(t, Config{})
	r.playing()
	r.eval(`document.body.insertBefore(v, b)`)
	r.s.CheckVideo()
	if len(r.sent) != 0 {
		t.Fatalf("sent %+v", r.sent)
	}
}

// A page that no longer holds its video still hears of it, and one that has
// been removed can be dropped.
func TestVideoLifetime(t *testing.T) {
	r := newVideoRig(t, Config{})
	r.eval(`b.onclick = () => { v.play().then(() => log.push('ok')); v = null }`)
	r.press("b")
	r.s.collectNow()
	r.state(VideoState{Phase: VideoPlaying})
	r.want("ok")
	id := r.node("v")
	r.eval(`document.getElementById('box').remove()`)
	r.s.CheckVideo()
	r.turn()
	for range 5 {
		r.s.collectNow()
	}
	if r.s.tree.Node(id) != nil || len(r.s.videos) != 0 {
		t.Fatal("a removed video is kept")
	}
}

// A turn of events is short, so that the reader's next page does not wait for
// all listeners of this one.
func TestVideoEventsTakeTurns(t *testing.T) {
	r := newVideoRig(t, Config{Slice: patience})
	// Each listener takes a whole turn, on a fast machine and a slow one.
	if err := r.s.vm.Set("wholeTurn", func() { time.Sleep(videoEventsTurn) }); err != nil {
		t.Fatal(err)
	}
	r.eval(`const all = [];
for (let i = 0; i < 4; i++) { const e = document.createElement('video'); all.push(e);
 e.addEventListener('volumechange', () => { log.push(i); wholeTurn(); if (i === 0) { all[0].muted = false } }) }
all.forEach(e => { e.muted = true })`)
	turns := 0
	for ; r.h.later != nil; turns++ {
		fn := r.h.later
		r.h.later = nil
		fn()
	}
	if turns != 5 {
		t.Errorf("%d turns", turns)
	}
	r.wantValue("take()", "0 1 2 3 0")
}
