// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

package app

import (
	"context"
	"errors"
	"fmt"
	"image"
	"io"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	tea "charm.land/bubbletea/v2"
	"nimbleterminal.dev/ntmediabox"

	"nimbleterminal.dev/ntbrowser/hls"
	"nimbleterminal.dev/ntbrowser/loop"
	"nimbleterminal.dev/ntbrowser/netpolicy"
)

// maxSegmentBytes bounds one segment; a profile's max-media-bytes may lower it.
const maxSegmentBytes = 16 << 20

type streamStateMsg struct {
	of    *stream
	state hls.State
}

// stream is an HLS session and what ties it to the player.
type stream struct {
	session *hls.Session
	bridge  *MediaBridge
	height  atomic.Int64 // of the picture, in pixels
	latest  atomic.Pointer[hls.State]
	news    chan struct{} // capacity 1: latest has changed
	cancel  context.CancelFunc
}

// mediaReach is how far a stream's requests may go. It follows the gate, not
// the navigation: a start URL and Reload may go further than the gate lets a
// playlist go. Under confirm, to says whether the reader saw the address.
func mediaReach(nav NavMode, to reach) netpolicy.MediaReach {
	switch {
	case nav == NavFree, nav == NavConfirm && to == reachAny:
		return netpolicy.ReachAny
	case nav == NavConfirm, nav == NavAllowlist:
		return netpolicy.ReachHosts
	}
	return netpolicy.ReachOrigin
}

// loadStream reads the playlist the reader opened and makes a session of it.
// Nothing more is fetched until the player starts.
func loadStream(body io.ReadCloser, from string, t *videoTarget, msg *pageLoadedMsg) {
	if t.dead {
		msg.line = helperStopped
		return
	}
	t.active.Store(true)
	defer t.active.Store(false)
	timer := time.AfterFunc(pageReadTimeout, func() { body.Close() })
	defer timer.Stop()
	list, err := io.ReadAll(io.LimitReader(body, hls.MaxPlaylistBytes+1)) // one more, for the parser to refuse
	if err != nil {
		msg.err = err
		return
	}
	if msg.stream, err = t.streams.open(hls.Response{URL: from, Body: list}); err != nil {
		msg.line = "can't play: " + err.Error()
	}
}

// streamSource makes the session for one navigation.
type streamSource struct {
	bridge *MediaBridge
	policy netpolicy.Policy
	reach  netpolicy.MediaReach
	limit  int64 // bytes of a segment
}

func (m *Model) streamSource(to reach, cookies bool) streamSource {
	s := streamSource{bridge: m.bridge, policy: m.policy, reach: mediaReach(m.nav, to), limit: maxSegmentBytes}
	if !cookies {
		s.policy.Cookies = nil
	}
	s.policy.Timeout = navTimeout
	if n := m.profile.MaxMediaBytes; n > 0 {
		s.limit = min(s.limit, n)
	}
	return s
}

func (c streamSource) open(first hls.Response) (*stream, error) {
	u, err := url.Parse(first.URL)
	if err != nil {
		return nil, err
	}
	s := &stream{bridge: c.bridge, news: make(chan struct{}, 1)}
	s.session, err = hls.New(hls.Config{
		Fetch:        fetchMedia(netpolicy.New(c.policy).ForMedia(u, c.reach)),
		Open:         func() (hls.Stream, error) { return c.bridge.openStream(s.session) },
		Play:         func(on bool) error { return c.bridge.playStream(s.session, on) },
		Notify:       s.notify,
		Height:       func() int { return int(s.height.Load()) },
		SegmentLimit: c.limit,
	}, first)
	if err != nil {
		return nil, err
	}
	return s, nil
}

// fetchMedia lets a session ask for things through the policy.
func fetchMedia(f *netpolicy.Fetcher) func(context.Context, hls.Request) (hls.Response, error) {
	return func(ctx context.Context, r hls.Request) (hls.Response, error) {
		kind := netpolicy.KindSegment
		if r.Kind == hls.PlaylistRequest {
			kind = netpolicy.KindPlaylist
		}
		body, from, err := f.Bytes(ctx, netpolicy.Request{URL: r.URL, Kind: kind, Range: netpolicy.ByteRange(r.Range), BodyLimit: r.Limit, Total: r.Total})
		if err != nil {
			return hls.Response{}, mediaError(f, r, err)
		}
		return hls.Response{URL: from, Body: body}, nil
	}
}

// mediaError tells what will never be allowed from what may work next time,
// and says it to the reader: a host is named, so that it can be allowed.
func mediaError(f *netpolicy.Fetcher, r hls.Request, err error) error {
	var host *netpolicy.HostError
	if errors.As(err, &host) {
		return fmt.Errorf("%w: %s", hls.ErrRefused, host.Host)
	}
	if errors.Is(err, netpolicy.ErrTooLarge) {
		what := "a segment"
		if r.Kind == hls.PlaylistRequest {
			what = "a playlist"
		}
		return fmt.Errorf("%w: %s over %s", hls.ErrRefused, what, humanSize(r.Limit))
	}
	if !errors.Is(err, netpolicy.ErrDenied) {
		return err
	}
	reason := strings.TrimPrefix(err.Error(), netpolicy.ErrDenied.Error()+": ")
	if u, perr := url.Parse(r.URL); perr != nil || f.Allowed(u) != nil {
		return fmt.Errorf("%w: %s", hls.ErrRefused, reason)
	}
	return errors.New(reason)
}

// notify is the session's: the newest state wins, and nothing waits for the UI.
func (s *stream) notify(st hls.State) {
	s.latest.Store(&st)
	select {
	case s.news <- struct{}{}:
	default:
	}
}

func (s *stream) start() {
	ctx, cancel := context.WithCancel(context.Background())
	s.cancel = cancel
	s.bridge.attach(s.session)
	go func() {
		defer close(s.news) // only Run calls notify
		defer cancel()
		_ = s.session.Run(ctx) // the reader hears of it through notify
	}()
	go func() {
		for range s.news {
			s.bridge.send(streamStateMsg{s, *s.latest.Load()})
		}
	}()
}

// stop ends every request, and what the session still tells the helper.
func (s *stream) stop() {
	s.cancel()
	s.bridge.release(s.session)
}

// streamOwner is a session, as far as the bridge is concerned.
type streamOwner interface{ Status(hls.Status) }

// streamFeed is the part of a MediaBridge that serves the one session that
// may use the helper.
type streamFeed struct {
	// commands is held while a session tells the helper something, so that
	// nothing of it can follow its release. mu guards the rest, and is never
	// held while talking to the helper: the protocol reader needs it.
	commands sync.Mutex
	mu       sync.Mutex
	owner    streamOwner
	stream   hls.Stream
	gen      uint64
	early    *ntmediabox.Status // of a stream that openStream has yet to note
}

// attach makes s the one session that may use the helper.
func (b *MediaBridge) attach(s streamOwner) { b.own(s) }

func (b *MediaBridge) release(s streamOwner) {
	b.feed.commands.Lock()
	defer b.feed.commands.Unlock()
	if b.owns(s) {
		b.own(nil)
	}
}

func (b *MediaBridge) own(s streamOwner) {
	b.feed.mu.Lock()
	defer b.feed.mu.Unlock()
	b.feed.owner, b.feed.stream, b.feed.early, b.feed.gen = s, nil, nil, b.client.Gen()
}

func (b *MediaBridge) owns(s streamOwner) bool {
	b.feed.mu.Lock()
	defer b.feed.mu.Unlock()
	return b.feed.owner == s
}

// openStream gives the session a new stream in place of whatever plays.
func (b *MediaBridge) openStream(s streamOwner) (hls.Stream, error) {
	b.feed.commands.Lock()
	defer b.feed.commands.Unlock()
	if !b.owns(s) {
		return nil, ntmediabox.ErrStreamClosed
	}
	st, err := b.client.OpenStream(ntmediabox.StreamRequest{})
	if err != nil {
		return nil, err
	}
	b.speaker.Open(st.Gen())
	b.feed.mu.Lock()
	defer b.feed.mu.Unlock()
	b.feed.stream, b.feed.gen = st, st.Gen()
	if e := b.feed.early; e != nil && e.Gen == b.feed.gen {
		s.Status(streamStatus(st, *e))
	}
	b.feed.early = nil
	return st, nil
}

func (b *MediaBridge) playStream(s streamOwner, on bool) error {
	b.feed.commands.Lock()
	defer b.feed.commands.Unlock()
	if !b.owns(s) {
		return ntmediabox.ErrStreamClosed
	}
	if on {
		return b.client.Play()
	}
	return b.client.Pause()
}

// feedStatus passes the helper's status to the session it is about. It runs on
// the protocol reader, so it goes around the UI and must not block.
func (b *MediaBridge) feedStatus(st ntmediabox.Status) {
	b.feed.mu.Lock()
	defer b.feed.mu.Unlock()
	switch {
	case b.feed.owner == nil:
	case st.Gen > b.feed.gen:
		b.feed.early = &st
	case st.Gen == b.feed.gen && b.feed.stream != nil:
		b.feed.owner.Status(streamStatus(b.feed.stream, st))
	}
}

func streamStatus(of hls.Stream, st ntmediabox.Status) hls.Status {
	out := hls.Status{
		Stream:    of,
		Position:  st.Position,
		Loading:   st.State == ntmediabox.Idle || st.State == ntmediabox.Loading,
		Buffering: st.State == ntmediabox.Buffering,
		Ended:     st.State == ntmediabox.Ended,
	}
	if st.State == ntmediabox.Failed {
		if out.Err = st.Err; out.Err == "" {
			out.Err = "the media helper gave no reason"
		}
	}
	return out
}

// pictureHeight is how tall the picture is in an area of the terminal, for
// choosing a quality. In a narrow pane most of the height stays empty; nearly
// every stream is 16:9.
func pictureHeight(area image.Point) int { return min(area.Y, area.X*9/16) }

// startStream plays a stream in the page's place.
func (m *Model) startStream(s *stream, element *loop.VideoMsg) tea.Cmd {
	cmd := m.openPlayer(&player{stream: s, element: element})
	s.start()
	return cmd
}

// streamKey handles the keys that differ from a file's.
func (m *Model) streamKey(key string) {
	p := m.player
	s := p.stream.session
	switch key {
	case "left":
		s.Step(-seekStep)
	case "right":
		s.Step(seekStep)
	case "end":
		if p.state.Live {
			p.playing = true
			s.Live()
		}
	}
}

// streamStatus is the status line while a stream plays, but for its sound;
// heard is false when that does not matter now.
func (p *player) streamStatus() (line string, heard bool) {
	st, height := p.state, ""
	if st.Height > 0 {
		height = fmt.Sprintf(" · %dp", st.Height)
	}
	mark := "▶"
	switch st.Phase {
	case hls.Loading:
		return "loading video", false
	case hls.Buffering:
		return "buffering" + height, false
	case hls.Stalled:
		return "stream stopped responding · retrying", false
	case hls.Failed:
		return clean("can't play: " + st.Err.Error()), false
	case hls.Paused:
		mark = "⏸"
		if st.Live {
			return "⏸ LIVE paused · End for live", false
		}
	case hls.Ended:
		mark = "■"
		if st.Live {
			return "stream ended", false
		}
	}
	if st.Live {
		return "● LIVE" + height, true
	}
	return mark + " " + clock(st.Position) + " / " + clock(st.Duration) + height, true
}

// playerHelp is the key line while a video plays.
func (m *Model) playerHelp() string {
	p := m.player
	space, move := "Space pause", "←→ seek"
	if !p.playing {
		space = "Space resume"
	}
	if p.stream != nil && p.state.Live {
		move = "End live edge"
	}
	if m.canSound() {
		mute := "m mute"
		if m.volume.muted || p.mutedByPage() {
			mute = "m unmute"
		}
		space += " · " + mute + " · -/= volume"
	}
	return space + " · " + move + " · Esc back · ^C quit"
}
