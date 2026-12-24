// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

package app

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"nimbleterminal.dev/ntmediabox"

	"nimbleterminal.dev/ntbrowser/diagnostics"
	"nimbleterminal.dev/ntbrowser/hls"
	"nimbleterminal.dev/ntbrowser/internal/hlstest"
	"nimbleterminal.dev/ntbrowser/loop"
	"nimbleterminal.dev/ntbrowser/netpolicy"
	"nimbleterminal.dev/ntbrowser/profile"
)

// streamStub is a helper that plays whatever arrives, at once.
type streamStub struct {
	stubDecoder
	smu   sync.Mutex
	plays []*playedStream
	fail  string // reported in place of playing
	room  int    // bytes of a stream to take before the buffers are full; 0 is no limit
	done  <-chan struct{}
}

type playedStream struct {
	got   int
	ended bool
	err   error
}

func (d *streamStub) LoadStream(_ ntmediabox.StreamRequest, r io.Reader) error {
	p := &playedStream{}
	d.smu.Lock()
	d.plays = append(d.plays, p)
	d.smu.Unlock()
	d.mu.Lock()
	d.state = ntmediabox.Paused
	d.mu.Unlock()
	go func() {
		buf := make([]byte, 32<<10)
		for {
			n, err := r.Read(buf)
			d.smu.Lock()
			p.got += n
			p.ended, p.err = err == io.EOF, err
			d.smu.Unlock()
			if err != nil {
				return
			}
			if d.room > 0 && p.got >= d.room {
				<-d.done
				return
			}
		}
	}()
	return d.add("stream")
}

func (d *streamStub) Status() (ntmediabox.Status, error) {
	st, err := d.stubDecoder.Status()
	d.smu.Lock()
	defer d.smu.Unlock()
	if len(d.plays) == 0 {
		return st, err
	}
	switch p := d.plays[len(d.plays)-1]; {
	case d.fail != "":
		st.State, st.Err = ntmediabox.Failed, d.fail
	case p.got == 0:
		st.State = ntmediabox.Loading
	case p.ended:
		st.State = ntmediabox.Ended
	}
	return st, err
}

// streams is how many streams the helper was given, and the bytes of the last.
func (d *streamStub) streams() (n, got int) {
	d.smu.Lock()
	defer d.smu.Unlock()
	if n = len(d.plays); n > 0 {
		got = d.plays[n-1].got
	}
	return n, got
}

type streamRig struct {
	*videoRig
	d *streamStub
}

func streamModel(t *testing.T, srvURL string) *streamRig {
	t.Helper()
	d := &streamStub{done: t.Context().Done()}
	return &streamRig{videoRig: mediaModel(t, srvURL, profile.MediaStream, d), d: d}
}

func liveSite() *hlstest.Server {
	return &hlstest.Server{Target: time.Second, Length: time.Second, Window: 6, Live: true, Media: segmentBytes,
		Variants: []hlstest.Variant{{Name: "360", Bandwidth: 800000, Width: 640, Height: 360, Codecs: "avc1.4d401e,mp4a.40.2"}}}
}

func recordedSite(n int) *hlstest.Server {
	s := liveSite()
	s.Live, s.Window, s.Count = false, 0, n
	s.Target, s.Length = 10*time.Second, 10*time.Second
	return s
}

func segmentBytes(string, uint64) []byte { return make([]byte, 20<<10) }

func serve(t *testing.T, h http.Handler) string {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return srv.URL
}

// status pumps until the status line holds want.
func (r *streamRig) status(t *testing.T, want string) {
	t.Helper()
	deadline := time.After(patience)
	for !strings.Contains(statusLines(r.m), want) {
		select {
		case msg := <-r.msgs:
			r.m.Update(msg)
		case <-deadline:
			t.Fatalf("status is %q, want %q", statusLines(r.m), want)
		}
	}
}

func TestStreamPlays(t *testing.T) {
	url := serve(t, liveSite())
	r := streamModel(t, url)
	run(t, r.m, url+"/live.m3u8")
	if r.m.player == nil {
		t.Fatalf("no player; status %q", r.m.status.text)
	}
	r.status(t, "● LIVE · 360p · sound is off in this profile")
	r.pump(t, func() bool { return r.m.player.frames > 0 })
	if got := statusLines(r.m); !strings.Contains(got, "End live edge") || strings.Contains(got, "seek") {
		t.Errorf("help is %q", got)
	}
	if len(r.m.history) != 0 {
		t.Errorf("a stream is not a history entry: %v", r.m.history)
	}
	if n := dirEntries(t, r.dir); n != 0 || r.d.saw("load") {
		t.Errorf("%d files in the media directory", n)
	}
}

func TestStreamStatusLines(t *testing.T) {
	r := streamModel(t, "https://page.test")
	for _, c := range []struct {
		st   hls.State
		want string
	}{
		{hls.State{Phase: hls.Loading, Live: true}, "loading video"},
		{hls.State{Phase: hls.Playing, Live: true, Height: 360}, "● LIVE · 360p · sound is off in this profile"},
		{hls.State{Phase: hls.Playing, Live: true}, "● LIVE · sound is off in this profile"},
		{hls.State{Phase: hls.Playing, Position: 84 * time.Second, Duration: 606 * time.Second, Height: 720}, "▶ 1:24 / 10:06 · 720p · sound is off in this profile"},
		{hls.State{Phase: hls.Playing, Position: 3601 * time.Second, Duration: 7265 * time.Second}, "▶ 1:00:01 / 2:01:05 · sound is off in this profile"},
		{hls.State{Phase: hls.Paused, Position: 84 * time.Second, Duration: 606 * time.Second, Height: 720}, "⏸ 1:24 / 10:06 · 720p · sound is off in this profile"},
		{hls.State{Phase: hls.Paused, Live: true, Height: 360}, "⏸ LIVE paused · End for live"},
		{hls.State{Phase: hls.Buffering, Live: true, Height: 360}, "buffering · 360p"},
		{hls.State{Phase: hls.Buffering}, "buffering"},
		{hls.State{Phase: hls.Stalled, Live: true, Height: 360}, "stream stopped responding · retrying"},
		{hls.State{Phase: hls.Ended, Live: true}, "stream ended"},
		{hls.State{Phase: hls.Ended, Position: 606 * time.Second, Duration: 606 * time.Second, Height: 720}, "■ 10:06 / 10:06 · 720p · sound is off in this profile"},
		{hls.State{Phase: hls.Failed, Err: hls.ErrProtected}, "can't play: protected stream (DRM) can't be played"},
		{hls.State{Phase: hls.Failed, Err: errors.New("\x1b]0;owned\x07bad\u0085")}, "can't play: ]0;ownedbad"},
	} {
		r.m.player = &player{stream: &stream{}, state: c.st, playing: true, pageVolume: 1}
		if got := r.m.playerStatus(); got != c.want {
			t.Errorf("%+v:\n got %q\nwant %q", c.st, got, c.want)
		}
	}
	r.m.player.dead = true
	if got := r.m.playerStatus(); got != helperStopped {
		t.Errorf("%q", got)
	}
}

func TestStreamKeys(t *testing.T) {
	t.Run("live", func(t *testing.T) {
		url := serve(t, liveSite())
		r := streamModel(t, url)
		run(t, r.m, url+"/live.m3u8")
		r.status(t, "● LIVE")
		press(r.m, tea.KeyPressMsg{Code: tea.KeySpace, Text: " "})
		r.status(t, "⏸ LIVE paused · End for live")
		if got := statusLines(r.m); !strings.Contains(got, "Space resume · End live edge") {
			t.Errorf("help is %q", got)
		}
		r.pump(t, func() bool { return r.d.saw("pause") }) // the helper hears of it a little later
		press(r.m, tea.KeyPressMsg{Code: tea.KeyEnd})
		r.status(t, "● LIVE")
		press(r.m, tea.KeyPressMsg{Code: tea.KeySpace, Text: " "}) // End has resumed, so this is a pause again
		r.status(t, "⏸ LIVE paused")
		press(r.m, tea.KeyPressMsg{Code: tea.KeySpace, Text: " "})
		r.status(t, "● LIVE")
	})
	t.Run("recording", func(t *testing.T) {
		url := serve(t, recordedSite(12))
		r := streamModel(t, url)
		r.d.room = 50 << 10
		run(t, r.m, url+"/live.m3u8")
		r.status(t, "▶ 0:00 / 2:00 · 360p")
		if got := statusLines(r.m); !strings.Contains(got, "seek") || strings.Contains(got, "End live") {
			t.Errorf("help is %q", got)
		}
		press(r.m, tea.KeyPressMsg{Code: tea.KeyRight})
		r.status(t, "▶ 0:10 / 2:00")
		press(r.m, tea.KeyPressMsg{Code: tea.KeySpace, Text: " "})
		r.status(t, "⏸ 0:10 / 2:00")
		if got := statusLines(r.m); !strings.Contains(got, "Space resume · ←→ seek") {
			t.Errorf("help is %q", got)
		}
		press(r.m, tea.KeyPressMsg{Code: tea.KeyEnd}) // there is no live edge
		press(r.m, tea.KeyPressMsg{Code: tea.KeySpace, Text: " "})
		r.status(t, "▶ 0:10 / 2:00")
		press(r.m, tea.KeyPressMsg{Code: tea.KeyLeft})
		r.status(t, "▶ 0:00 / 2:00")
		if n, _ := r.d.streams(); n != 3 {
			t.Errorf("%d streams, want one more for each step", n)
		}
		for _, op := range r.d.ops {
			if strings.HasPrefix(op, "seek") {
				t.Errorf("a pipe cannot %s", op)
			}
		}
	})
}

// Nothing may be asked for once the picture is gone.
func TestStreamStopsWithThePlayer(t *testing.T) {
	for name, stop := range map[string]func(*testing.T, *streamRig, string){
		"esc": func(t *testing.T, r *streamRig, _ string) {
			r.m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
			if r.m.player != nil {
				t.Error("still there")
			}
		},
		"quit":    func(_ *testing.T, r *streamRig, _ string) { r.m.Update(tea.KeyPressMsg{Code: 'q', Text: "q"}) },
		"ctrl+c":  func(_ *testing.T, r *streamRig, _ string) { r.m.Update(tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl}) },
		"cleanup": func(_ *testing.T, r *streamRig, _ string) { r.m.Cleanup() },
		"a new address": func(t *testing.T, r *streamRig, url string) {
			if cmd := r.m.admit(loop.NavigateMsg{Href: url + "/other"}); cmd == nil || r.m.player != nil {
				t.Error("the player outlives its page")
			}
		},
		"another stream": func(t *testing.T, r *streamRig, url string) {
			first := r.m.player
			run(t, r.m, url+"/none.m3u8")
			if r.m.player == first {
				t.Error("still there")
			}
		},
		"helper death": func(t *testing.T, r *streamRig, _ string) {
			r.end.Close()
			r.status(t, helperStopped)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			srv := liveSite()
			url := serve(t, srv)
			r := streamModel(t, url)
			r.m.current = mustURL(t, url+"/")
			run(t, r.m, url+"/live.m3u8")
			r.status(t, "● LIVE")
			stop(t, r, url)
			time.Sleep(200 * time.Millisecond) // what was under way
			before := len(srv.Requests("/v/")) + len(srv.Requests("/s/"))
			time.Sleep(2500 * time.Millisecond) // more than two refreshes
			if n := len(srv.Requests("/v/")) + len(srv.Requests("/s/")) - before; n != 0 {
				t.Errorf("%d requests afterwards", n)
			}
		})
	}
}

// A playlist that comes too late starts nothing.
func TestStreamCancelledWhileLoading(t *testing.T) {
	for name, leave := range map[string]func(*streamRig, string){
		"esc":             func(r *streamRig, _ string) { press(r.m, tea.KeyPressMsg{Code: tea.KeyEscape}) },
		"esc, unanswered": func(r *streamRig, _ string) { press(r.m, tea.KeyPressMsg{Code: tea.KeyEscape}) },
		"another link":    func(r *streamRig, url string) { r.m.admit(loop.NavigateMsg{Href: url + "/other"}) },
		"the same twice":  func(r *streamRig, url string) { r.m.admit(loop.NavigateMsg{Href: url + "/live.m3u8"}) },
	} {
		t.Run(name, func(t *testing.T) {
			srv := liveSite()
			began, release := make(chan struct{}), make(chan struct{})
			srv.Answer = func(w http.ResponseWriter, r *http.Request) bool {
				if r.URL.Path != "/live.m3u8" {
					return false
				}
				w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
				io.WriteString(w, "#EXTM3U\n")
				if name != "esc, unanswered" {
					w.(http.Flusher).Flush()
				}
				close(began)
				select {
				case <-release:
					io.WriteString(w, "#EXT-X-STREAM-INF:BANDWIDTH=1\n/v/360.m3u8\n")
				case <-r.Context().Done():
				}
				return true
			}
			url := serve(t, srv)
			r := streamModel(t, url)
			r.m.current = mustURL(t, url+"/")
			cmd := r.m.navigate(url+"/live.m3u8", pushNew, reachAny, byReader)
			done := make(chan tea.Msg, 1)
			go func() { done <- cmd() }()
			<-began
			for name != "esc, unanswered" && !r.m.downloading.Load() {
				time.Sleep(time.Millisecond)
			}
			leave(r, url)
			close(release)
			r.m.Update(<-done)
			if name == "the same twice" { // the second click is ignored, not the first
				r.status(t, "● LIVE")
				return
			}
			if r.m.player != nil || len(srv.Requests("/v/")) != 0 {
				t.Errorf("player %v, requests %v", r.m.player, srv.Requests("/v/"))
			}
		})
	}
}

// A session that was let go must not take the helper from the next video.
func TestReleasedSessionCannotReachTheHelper(t *testing.T) {
	url := serve(t, liveSite())
	r := streamModel(t, url)
	run(t, r.m, url+"/live.m3u8")
	r.status(t, "● LIVE")
	old := r.m.player.stream.session
	r.m.closePlayer()
	gen := r.m.bridge.client.Gen()
	if s, err := r.m.bridge.openStream(old); err == nil || s != nil {
		t.Error("opened a stream")
	}
	if err := r.m.bridge.playStream(old, true); err == nil {
		t.Error("started playback")
	}
	if r.m.bridge.client.Gen() != gen {
		t.Error("the helper heard of it")
	}
}

// ownerStub stands for a session.
type ownerStub struct {
	mu  sync.Mutex
	got []hls.Status
}

func (o *ownerStub) Status(st hls.Status) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.got = append(o.got, st)
}

// take returns what came since the last call.
func (o *ownerStub) take() []hls.Status {
	o.mu.Lock()
	defer o.mu.Unlock()
	got := o.got
	o.got = nil
	return got
}

func TestBridgeFeedsOnlyTheOwner(t *testing.T) {
	r := streamModel(t, "https://page.test")
	b := r.m.bridge
	var a, z ownerStub
	next := func() uint64 { return b.client.Gen() + 1 }
	says := func(gen uint64, st ntmediabox.State) {
		b.feedStatus(ntmediabox.Status{Gen: gen, State: st, Position: time.Duration(gen)})
	}

	b.attach(&a)
	early := next()
	says(early, ntmediabox.Failed) // the helper may answer before openStream returns
	first, err := b.openStream(&a)
	if err != nil {
		t.Fatal(err)
	}
	if got := a.take(); len(got) == 0 || got[0].Stream != first || got[0].Err == "" {
		t.Fatalf("lost what came early: %+v", got)
	}
	says(next()+5, ntmediabox.Failed) // a generation that is not the next stream's
	second, err := b.openStream(&a)
	if err != nil {
		t.Fatal(err)
	}
	for _, st := range a.take() {
		if st.Stream == second && st.Err != "" {
			t.Fatalf("passed on for the wrong stream: %+v", st)
		}
	}
	says(early, ntmediabox.Ended) // the first stream's, late
	for _, st := range a.take() {
		if st.Ended {
			t.Errorf("the old stream's end passed for the new one's: %+v", st)
		}
	}

	b.attach(&z)
	b.release(&a) // late: another session has the helper by now
	if _, err := b.openStream(&z); err != nil {
		t.Errorf("a stranger released it: %v", err)
	}
	b.release(&z)
	if _, err := b.openStream(&z); err == nil {
		t.Error("released, and still opens")
	}
}

func TestStreamStatusFromHelper(t *testing.T) {
	s := &ntmediabox.Stream{}
	for st, want := range map[ntmediabox.State]hls.Status{
		ntmediabox.Idle:      {Stream: s, Loading: true},
		ntmediabox.Loading:   {Stream: s, Loading: true},
		ntmediabox.Playing:   {Stream: s},
		ntmediabox.Paused:    {Stream: s},
		ntmediabox.Buffering: {Stream: s, Buffering: true},
		ntmediabox.Ended:     {Stream: s, Ended: true},
		ntmediabox.Failed:    {Stream: s, Err: "the media helper gave no reason"},
	} {
		want.Position = time.Second
		if got := streamStatus(s, ntmediabox.Status{State: st, Position: time.Second}); got != want {
			t.Errorf("%v: %+v, want %+v", st, got, want)
		}
	}
	if got := streamStatus(s, ntmediabox.Status{State: ntmediabox.Failed, Err: "why"}); got.Err != "why" {
		t.Errorf("%+v", got)
	}
}

// The page beneath goes on, and may go elsewhere; the reader's stream stays.
func TestScriptNavigationLeavesTheStream(t *testing.T) {
	url := serve(t, liveSite())
	r := streamModel(t, url)
	onPage(t, r.videoRig, url+"/page", profile.ScriptNavOrigin)
	run(t, r.m, url+"/live.m3u8")
	r.status(t, "● LIVE")
	r.m.documentNav, r.m.documentSeq = 1, r.m.navSeq
	if scriptLocation(r.m, url+"/other") == nil || r.m.player == nil {
		t.Fatalf("player %v, status %q", r.m.player, r.m.status.text)
	}
	old := &stream{}
	r.m.Update(streamStateMsg{old, hls.State{Phase: hls.Failed, Err: errors.New("another's")}})
	if r.m.player.state.Phase == hls.Failed {
		t.Error("took another stream's state for its own")
	}
}

func TestSlowPlaylistTimesOut(t *testing.T) {
	defer func(d time.Duration) { pageReadTimeout = d }(pageReadTimeout)
	pageReadTimeout = 200 * time.Millisecond
	url := serve(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/x-mpegURL")
		for r.Context().Err() == nil {
			io.WriteString(w, "#EXTM3U\n")
			w.(http.Flusher).Flush()
			time.Sleep(10 * time.Millisecond)
		}
	}))
	r := streamModel(t, url)
	began := time.Now()
	run(t, r.m, url+"/slow.m3u8")
	if took := time.Since(began); r.m.player != nil || !strings.Contains(r.m.status.text, "load failed") || took > patience/2 {
		t.Errorf("after %v: %q", took, r.m.status.text)
	}
}

func TestMediaErrors(t *testing.T) {
	f := netpolicy.New(netpolicy.Policy{}).ForMedia(mustURL(t, "https://cdn.test/live.m3u8"), netpolicy.ReachAny)
	for _, c := range []struct {
		url   string
		err   error
		want  string
		final bool
	}{
		{"https://cdn.test/a.ts", fmt.Errorf("%w: status 404", netpolicy.ErrDenied), "status 404", false},
		{"https://cdn.test/a.ts", io.ErrUnexpectedEOF, "unexpected EOF", false},
		{"http://cdn.test/a.ts", fmt.Errorf("%w: mixed content", netpolicy.ErrDenied), "not allowed by this profile: mixed content", true},
		{"https://10.0.0.1/a.ts", fmt.Errorf("%w: literal address", netpolicy.ErrDenied), "not allowed by this profile: literal address", true},
		{"https://cdn.test/hop", fmt.Errorf("Get: %w", &netpolicy.HostError{Host: "ads.test"}), "not allowed by this profile: ads.test", true},
		{"https://cdn.test/a.ts", netpolicy.ErrTooLarge, "not allowed by this profile: a segment over 1 KB", true},
	} {
		got := mediaError(f, hls.Request{URL: c.url, Kind: hls.SegmentRequest, Limit: 1 << 10}, c.err)
		if got.Error() != c.want || errors.Is(got, hls.ErrRefused) != c.final {
			t.Errorf("%s, %v: %q", c.url, c.err, got)
		}
	}
}

func TestStreamFailures(t *testing.T) {
	playlist := func(tags string) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/x-mpegURL")
			io.WriteString(w, tags)
		})
	}
	const media = "#EXTM3U\n#EXT-X-TARGETDURATION:2\n"
	for name, c := range map[string]struct {
		h    http.Handler
		want string
	}{
		"not a playlist": {playlist("hello"), "can't play: not an HLS playlist"},
		"protected":      {playlist(media + "#EXT-X-KEY:METHOD=SAMPLE-AES,URI=\"skd://x\",KEYFORMAT=\"com.apple.streamingkeydelivery\"\n#EXTINF:2,\na.ts\n"), "can't play: protected stream (DRM) can't be played"},
		"audio only":     {playlist("#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=64000,CODECS=\"mp4a.40.2\"\na.m3u8\n"), "can't play: audio-only stream · not supported yet"},
		"too large":      {playlist("#EXTM3U\n" + strings.Repeat("#", hls.MaxPlaylistBytes)), "can't play: the playlist is over a limit"},
	} {
		t.Run(name, func(t *testing.T) {
			url := serve(t, c.h)
			r := streamModel(t, url)
			r.m.current = mustURL(t, url+"/")
			run(t, r.m, url+"/x.m3u8")
			if r.m.player != nil || !strings.HasPrefix(r.m.status.text, c.want) || r.m.current.Path != "/" {
				t.Errorf("player %v, status %q", r.m.player, r.m.status.text)
			}
		})
	}
	t.Run("hostile text", func(t *testing.T) {
		url := serve(t, playlist(media+"#EXT-X-KEY:METHOD=\x1b]0;owned\x07\u009b31m,URI=\"\x1b[2J\"\n#EXTINF:2,\n\x1b[31m.ts\n"))
		r := streamModel(t, url)
		run(t, r.m, url+"/x.m3u8")
		if r.m.status.text == "" || strings.ContainsFunc(r.m.status.text, unsafeRune) {
			t.Errorf("status %q", r.m.status.text)
		}
	})
	t.Run("helper failure", func(t *testing.T) {
		url := serve(t, liveSite())
		r := streamModel(t, url)
		r.d.fail = "no \x1b[31mdecoder"
		run(t, r.m, url+"/live.m3u8")
		r.status(t, "can't play: no decoder")
	})
	t.Run("helper without streams", func(t *testing.T) { // it says so before the host has noted the stream
		url := serve(t, liveSite())
		r := mediaModel(t, url, profile.MediaStream, &stubDecoder{})
		run(t, r.m, url+"/live.m3u8")
		r.pump(t, func() bool {
			return strings.Contains(statusLines(r.m), "can't play: this media decoder does not play streams")
		})
	})
	t.Run("no helper", func(t *testing.T) {
		url := serve(t, liveSite())
		r := streamModel(t, url)
		r.end.Close()
		r.pump(t, r.m.bridge.dead.Load)
		run(t, r.m, url+"/live.m3u8")
		if r.m.player != nil || r.m.status.text != helperStopped {
			t.Errorf("status %q", r.m.status.text)
		}
	})
	t.Run("off", func(t *testing.T) {
		url := serve(t, liveSite())
		r := videoModel(t, url)
		run(t, r.m, url+"/live.m3u8")
		if r.m.player != nil || r.m.status.text != "stream is off in this profile" {
			t.Errorf("status %q", r.m.status.text)
		}
	})
}

func TestScriptCannotStartStream(t *testing.T) {
	for name, start := range map[string]func(*Model, string) tea.Cmd{
		"form submission": scriptSubmit,
		"location":        scriptLocation,
	} {
		for _, path := range []string{"/live.m3u8", "/hop"} {
			t.Run(name+" "+path, func(t *testing.T) {
				srv := liveSite()
				srv.Answer = func(w http.ResponseWriter, r *http.Request) bool {
					if r.URL.Path == "/hop" {
						http.Redirect(w, r, "/live.m3u8", http.StatusFound)
						return true
					}
					return false
				}
				url := serve(t, srv)
				r := streamModel(t, url)
				onPage(t, r.videoRig, url+"/page", profile.ScriptNavOrigin)
				cmd := start(r.m, url+path)
				if cmd == nil {
					t.Fatalf("the navigation itself was refused: %q", r.m.status.text)
				}
				drain(t, r.m, cmd)
				if n, _ := r.d.streams(); r.m.player != nil || n != 0 || len(srv.Requests("/v/")) != 0 {
					t.Error("script started a stream")
				}
				if r.m.status.text != scriptMediaBlocked {
					t.Errorf("status %q", r.m.status.text)
				}
			})
		}
	}
}

func TestStreamReach(t *testing.T) {
	for _, c := range []struct {
		nav  NavMode
		to   reach
		want netpolicy.MediaReach
	}{
		{NavFree, reachAny, netpolicy.ReachAny},
		{NavConfirm, reachAny, netpolicy.ReachAny}, // typed at the start, or confirmed
		{NavConfirm, reachAllowed, netpolicy.ReachHosts},
		{NavConfirm, reachOrigin, netpolicy.ReachHosts},
		{NavAllowlist, reachAny, netpolicy.ReachHosts}, // a start URL may be anywhere; its segments may not
		{NavAllowlist, reachAllowed, netpolicy.ReachHosts},
		{NavOff, reachAny, netpolicy.ReachOrigin},
		{"", reachAny, netpolicy.ReachOrigin},
	} {
		if got := mediaReach(c.nav, c.to); got != c.want {
			t.Errorf("%s, %d: %d, want %d", c.nav, c.to, got, c.want)
		}
	}

	if src := streamModel(t, "https://page.test").m.streamSource(reachAny, true); src.policy.Timeout != navTimeout || src.limit != maxSegmentBytes {
		t.Errorf("timeout %v, limit %d", src.policy.Timeout, src.limit)
	}

	cdn := liveSite()
	cdn.Variants = nil
	cdnURL := strings.Replace(serve(t, cdn), "127.0.0.1", "localhost", 1)
	for name, c := range map[string]struct {
		nav   NavMode
		hosts []string
		want  string
	}{
		"free":              {NavFree, nil, "● LIVE"},
		"allowed":           {NavAllowlist, []string{"localhost"}, "● LIVE"},
		"not allowed":       {NavAllowlist, []string{"cdn.test"}, "can't play: not allowed by this profile: localhost"},
		"off, as the start": {NavOff, []string{"localhost"}, "can't play: not allowed by this profile: localhost"},
	} {
		t.Run(name, func(t *testing.T) {
			srv := liveSite()
			srv.Variants = nil
			srv.Address = func(_ string, seq uint64) string { return fmt.Sprintf("%s/s/only/%d.ts", cdnURL, seq) }
			url := serve(t, srv)
			r := streamModel(t, url)
			r.m.nav, r.m.policy.AllowHosts = c.nav, c.hosts
			r.m.start = url + "/live.m3u8"
			drain(t, r.m, r.m.navigate(r.m.start, pushNew, reachAny, byReader))
			r.status(t, c.want)
		})
	}
}

func TestStreamSegmentLimit(t *testing.T) {
	srv := liveSite()
	url := serve(t, srv)
	r := streamModel(t, url)
	r.m.profile.MaxMediaBytes = 10 << 10
	srv.Variants[0].Bandwidth = 1000 // it lies
	run(t, r.m, url+"/live.m3u8")
	r.status(t, "can't play: not allowed by this profile: a segment over 10 KB")
}

// encrypt makes srv's segments need the key at /s/key.
func encrypt(t *testing.T, srv *hlstest.Server, key []byte) {
	t.Helper()
	block, err := aes.NewCipher(key)
	if err != nil {
		t.Fatal(err)
	}
	plain := append(make([]byte, 16<<10), bytes.Repeat([]byte{16}, 16)...)
	srv.Head = "#EXT-X-KEY:METHOD=AES-128,URI=\"/s/key\",IV=0x000102030405060708090a0b0c0d0e0f\n"
	srv.Media = func(string, uint64) []byte {
		out := make([]byte, len(plain))
		cipher.NewCBCEncrypter(block, []byte{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15}).CryptBlocks(out, plain)
		return out
	}
	srv.Answer = func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path == "/s/key" {
			_, _ = w.Write(key)
			return true
		}
		return false
	}
}

// The key is the one secret a stream has.
func TestStreamKeyIsNotRecorded(t *testing.T) {
	key := []byte("\x11\x92\x23\xa4\x35\xb6\x47\xc8\x59\xda\x6b\xec\x7d\xfe\x8f\x10")
	srv := liveSite()
	encrypt(t, srv, key)
	url := serve(t, srv)
	r := streamModel(t, url)
	var log bytes.Buffer
	rec := diagnostics.New(&log)
	r.m.policy.Trace = rec
	run(t, r.m, url+"/live.m3u8")
	r.status(t, "● LIVE")
	if _, got := r.d.streams(); got%(16<<10) != 0 {
		t.Errorf("%d bytes: not decrypted", got)
	}
	r.m.closePlayer()
	time.Sleep(200 * time.Millisecond)
	if err := rec.Close(); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(log.String(), "/key") {
		t.Fatal("the request itself should be there")
	}
	for name, secret := range map[string]string{"raw": string(key), "hex": hex.EncodeToString(key), "base64": base64.StdEncoding.EncodeToString(key)} {
		if strings.Contains(strings.ToLower(log.String()), strings.ToLower(secret)) {
			t.Errorf("the key is in the diagnostics (%s)", name)
		}
	}
}

// The quality follows the size on screen. The size of the frames would hold it
// where it is.
func TestQualityFollowsTheWindow(t *testing.T) {
	srv := liveSite()
	srv.Variants = append(srv.Variants, hlstest.Variant{Name: "1080", Bandwidth: 5_000_000, Width: 1920, Height: 1080, Codecs: "avc1.640028,mp4a.40.2"})
	url := serve(t, srv)
	r := streamModel(t, url)
	kittyPlayer(t, r.videoRig, url+"/live.m3u8", 200, 56+2, image.Pt(17, 33))
	s, frames := r.m.player.stream, r.m.player.sized
	if got := s.height.Load(); got != 1848 || frames.Y >= 1080 {
		t.Errorf("height %d, frames %v", got, frames)
	}
	r.status(t, "360p")
	r.status(t, "1080p")
	r.m.Update(tea.WindowSizeMsg{Width: 180, Height: 50 + 2}) // much the same shape
	if got := s.height.Load(); got != 1650 || r.m.player.sized.X*r.m.player.sized.Y < maxVideoPixels*98/100 {
		t.Errorf("then height %d, frames %v", got, r.m.player.sized)
	}
}

func TestPictureHeight(t *testing.T) {
	for area, want := range map[image.Point]int{
		{X: 2000, Y: 960}:  960, // the usual: wider than the video
		{X: 800, Y: 2000}:  450, // a narrow pane: most of it stays empty
		{X: 1920, Y: 1080}: 1080,
	} {
		if got := pictureHeight(area); got != want {
			t.Errorf("%v: %d, want %d", area, got, want)
		}
	}
	url := serve(t, liveSite())
	r := streamModel(t, url)
	run(t, r.m, url+"/live.m3u8")
	before := r.m.player.stream.height.Load()
	if px := r.m.videoArea(); before != int64(pictureHeight(px)) || before == 0 {
		t.Errorf("height %d for %v", before, px)
	}
	r.status(t, "● LIVE")
	r.m.Update(tea.WindowSizeMsg{Width: 40, Height: 24})
	r.pump(t, func() bool { return r.m.player.stream.height.Load() != before })
}
