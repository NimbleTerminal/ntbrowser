// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

package app

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	"io"
	"math"
	"os"
	"path/filepath"
	"sync/atomic"
	"time"

	tea "charm.land/bubbletea/v2"
	"nimbleterminal.dev/ntmediabox"
	"nimbleterminal.dev/ntpicture"

	"nimbleterminal.dev/ntbrowser/content"
	"nimbleterminal.dev/ntbrowser/hls"
	"nimbleterminal.dev/ntbrowser/jsvm"
	"nimbleterminal.dev/ntbrowser/loop"
	"nimbleterminal.dev/ntbrowser/sound"
)

const (
	helperStopped      = "media helper stopped; restart ntbrowser"
	scriptMediaBlocked = "page tried to start a video · blocked"
	seekStep           = 5 * time.Second
	progressEvery      = 250 * time.Millisecond
)

type (
	videoFrameMsg    struct{}
	videoStatusMsg   struct{ status ntmediabox.Status }
	videoDeadMsg     struct{}
	videoProgressMsg struct{ bytes int64 }
)

// MediaBridge turns a media helper's connection into Bubble Tea messages.
// Frames are latest-wins: a slow terminal drops frames, it does not queue them.
type MediaBridge struct {
	client        *ntmediabox.Client
	send          func(tea.Msg)
	latest        atomic.Pointer[ntmediabox.Frame]
	status        atomic.Pointer[ntmediabox.Status]
	statusPending atomic.Bool
	pending       atomic.Bool
	audio         atomic.Pointer[ntmediabox.AudioState]
	audioPending  atomic.Bool
	dead          atomic.Bool
	feed          streamFeed
	speaker       *sound.Speaker // nil: streams are silent
}

// What the UI is told of. Each kind waits at most once, for the newest.
type bridgeNews int

const (
	newStatus bridgeNews = iota
	newFrame
	newSound
)

// NewMediaBridge starts talking to the helper on conn. UI delivery is kept
// off the protocol reader so a blocked UI cannot stall helper I/O. The sound of
// streams goes to the speaker, which the bridge closes; without one no sound is
// even decoded.
func NewMediaBridge(conn io.ReadWriteCloser, send func(tea.Msg), kill func(), speaker *sound.Speaker) (*MediaBridge, error) {
	b := &MediaBridge{send: send, speaker: speaker}
	notifications := make(chan bridgeNews, 3) // one of each kind at most
	opts := ntmediabox.ClientOptions{
		OnStatus: func(s ntmediabox.Status) {
			// The speaker first: a session that hears of a stream's end opens the
			// next one, and that must not cut off what is left of this one.
			b.speaker.Status(s)
			b.feedStatus(s)
			b.status.Store(&s)
			if b.statusPending.CompareAndSwap(false, true) {
				notifications <- newStatus
			}
		},
		OnFrame: func(frame ntmediabox.Frame) {
			b.latest.Store(&frame)
			if b.pending.CompareAndSwap(false, true) {
				notifications <- newFrame
			}
		},
		OnKill: kill,
	}
	kind := ntmediabox.KindVideo
	if speaker != nil {
		kind = ntmediabox.KindAV
		opts.OnAudio = speaker.Chunk
		var sounding uint64
		opts.OnAudioState = func(st ntmediabox.AudioState) {
			speaker.Announce(st)
			if st.Channels > 0 {
				sounding = st.Gen
			} else if st.Gen == sounding && st.Reason == "" {
				return // it has come to its end, which the reader need not know
			}
			b.audio.Store(&st)
			if b.audioPending.CompareAndSwap(false, true) {
				notifications <- newSound
			}
		}
	}
	b.client = ntmediabox.NewClientWithOptions(conn, opts)
	if err := b.client.Handshake(kind); err != nil {
		b.client.Close()
		_ = speaker.Close()
		return nil, err
	}
	go func() {
		for {
			select {
			case news := <-notifications:
				switch news {
				case newStatus:
					b.statusPending.Store(false)
					if s := b.status.Swap(nil); s != nil {
						send(videoStatusMsg{*s})
					}
				case newFrame:
					send(videoFrameMsg{})
				case newSound:
					b.audioPending.Store(false)
					if st := b.audio.Swap(nil); st != nil {
						send(streamSoundMsg{*st})
					}
				}
			case <-b.client.Dead():
				return
			}
		}
	}()
	go func() {
		<-b.client.Dead()
		b.dead.Store(true)
		_ = b.speaker.Close() // no sound will come any more
		send(videoDeadMsg{})
	}()
	return b, nil
}

// SetMedia connects the helper, when the profile opened video.
func (m *Model) SetMedia(b *MediaBridge, dir string) { m.bridge, m.mediaDir = b, dir }

// Cleanup removes everything the session wrote. Call it after the program ends.
func (m *Model) Cleanup() {
	if m.navCancel != nil {
		m.navCancel()
	}
	if m.videoCancel != nil {
		m.videoCancel()
	}
	if m.player != nil && m.player.stream != nil {
		m.player.stream.stop()
	}
	if m.bridge != nil {
		m.bridge.client.Close()
		_ = m.bridge.speaker.Close()
	}
	if m.mediaDir == "" {
		return
	}
	// By name, not RemoveAll: under landlock the process cannot open the
	// directory's parent. For the same reason the empty directory may stay.
	entries, _ := os.ReadDir(m.mediaDir)
	for _, e := range entries {
		os.Remove(filepath.Join(m.mediaDir, e.Name()))
	}
	os.Remove(m.mediaDir)
}

// videoTarget is what load needs to download a video or to open a stream.
type videoTarget struct {
	only     bool // nothing but media will do
	streams  streamSource
	dir      string
	cap      int64
	active   *atomic.Bool
	dead     bool
	progress func(int64)
}

// videoTarget is nil without a helper. active is set while the media arrives.
func (m *Model) videoTarget(to reach, cookies bool, active *atomic.Bool) *videoTarget {
	b := m.bridge
	if b == nil {
		return nil
	}
	return &videoTarget{streams: m.streamSource(to, cookies), dir: m.mediaDir, cap: m.profile.MaxMediaBytes, active: active, dead: b.dead.Load(), progress: func(n int64) { b.send(videoProgressMsg{n}) }}
}

func randomName() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

// download streams a video into the media directory under a random name. It
// leaves no file behind unless it succeeds.
func download(ctx context.Context, body io.Reader, n *content.Node, t *videoTarget, msg *pageLoadedMsg) {
	if t.dead {
		msg.line = helperStopped
		return
	}
	if n.Size > t.cap {
		msg.line = describe(n, "over the media limit")
		return
	}
	t.active.Store(true)
	defer t.active.Store(false)
	name, err := randomName()
	if err != nil {
		msg.err = err
		return
	}
	path := filepath.Join(t.dir, name)
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		msg.err = err
		return
	}
	done := false
	defer func() {
		f.Close()
		if !done {
			os.Remove(path)
		}
	}()
	var got int64
	last := time.Now()
	buf := make([]byte, 64<<10)
	for {
		if err := ctx.Err(); err != nil {
			msg.err = err
			return
		}
		r, rerr := body.Read(buf)
		got += int64(r)
		if got > t.cap {
			msg.line = describe(&content.Node{MIME: n.MIME, Size: got}, "over the media limit")
			return
		}
		if _, err := f.Write(buf[:r]); err != nil {
			msg.err = err
			return
		}
		if t.progress != nil && time.Since(last) > progressEvery {
			last = time.Now()
			t.progress(got)
		}
		if errors.Is(rerr, io.EOF) {
			break
		}
		if rerr != nil {
			msg.err = rerr
			return
		}
	}
	done = true
	msg.video = name
}

// player is a video playing in the page's place. It is an overlay, not a
// history entry; the page keeps running beneath it.
type player struct {
	pic     *ntpicture.Picture
	name    string    // of the file, or
	stream  *stream   // in its place
	state   hls.State // of the stream
	status  ntmediabox.Status
	sound   ntmediabox.AudioState // of the stream, once the helper knows
	playing bool
	dead    bool
	frames  int
	waiting bool // a frame arrived while pic was busy; the bridge has the newest
	sized   image.Point

	where          videoPlace
	enlarged       bool            // from its place on the page to the whole window, for a while
	keys           bool            // the video has the keys, not the page around it
	pressed        bool            // the mouse, on the video
	place, visible image.Rectangle // of a video in its box, in cells of the window
	cells          image.Point     // that the picture was given there

	// For the <video> of a page or an iframe (element_video.go).
	element *loop.VideoMsg // its start, with the newest command obeyed; nil for a link
	shape   image.Point    // of the first frame, from its arrival on
	seeks   int            // asked of the stream
	seekTo  *time.Duration // in the file, once the helper has done the last one
	told    jsvm.VideoState
	toldAt  time.Time

	// What the page says about the sound; false and 1 for a link.
	pageMuted  bool
	pageVolume float64
	unmute     uint64 // Model.unmutes when the reader last undid that; 0 for never
}

// maxVideoPixels bounds a frame; the terminal enlarges it to the picture's
// size. The picture compresses one frame at a time on one core, which has to
// take less than a frame's time: 1920×1080 came to 18 to 21 frames per second,
// this to 24 of the video's 25.
const maxVideoPixels = 1600 * 900

// videoArea is the size of the player's picture on screen, in pixels. A
// terminal that has yet to answer, or draws with glyphs, has cells of 10×20.
func (m *Model) videoArea() image.Point {
	g := m.player.pic.RasterGeometry()
	w, h := 10, 20
	if g.Mode != ntpicture.PictureGlyph {
		w, h = m.player.pic.CellPixelSize()
	}
	if m.player.awaiting() { // which can only be smaller
		g.Cells = image.Pt(m.cols, m.viewRows())
	}
	return image.Pt(g.Cells.X*w, g.Cells.Y*h)
}

// framePixels is the size of the frames to ask for. With pixels to draw, it is
// the picture's own choice within maxVideoPixels, so that nothing scales them
// on the way.
func (m *Model) framePixels() image.Point {
	px := m.videoArea()
	if g := m.player.pic.RasterGeometry(); g.Mode != ntpicture.PictureGlyph {
		px = g.Pixels
	} else if n := px.X * px.Y; n > maxVideoPixels {
		scale := math.Sqrt(maxVideoPixels / float64(n))
		px = image.Pt(int(float64(px.X)*scale), int(float64(px.Y)*scale))
	}
	return image.Pt(min(max(px.X, 1), ntmediabox.MaxFrameSide), min(max(px.Y, 1), ntmediabox.MaxFrameSide))
}

// sendSize tells the stream how large the picture is, for its choice of a
// quality, and the helper how large the frames are to be.
func (m *Model) sendSize() {
	if m.player == nil {
		return
	}
	if s := m.player.stream; s != nil {
		s.height.Store(int64(pictureHeight(m.videoArea())))
	}
	if m.player.awaiting() {
		return // the helper sends no frame before it knows a size
	}
	if px := m.framePixels(); px != m.player.sized {
		m.player.sized = px
		m.command(m.bridge.client.Resize(px.X, px.Y))
	}
}

// command discards the result of a helper command on purpose. A command
// fails only when the helper is gone, and its death already reaches the
// reader through videoDeadMsg ("media helper stopped").
func (m *Model) command(error) {}

// openPlayer puts p on the page, or in its place.
func (m *Model) openPlayer(p *player) tea.Cmd {
	closing := m.endPlayer(jsvm.VideoReplaced) // never two
	opts := m.pictureOptions()
	opts.Render.MaxRasterPixels = maxVideoPixels
	p.pic = ntpicture.New(opts)
	p.playing, p.dead = true, m.bridge.dead.Load()
	m.player = p
	p.pageVolume = 1
	if p.element != nil {
		p.pageMuted, p.pageVolume = p.element.Muted, p.element.Volume
	}
	m.sendGain()
	m.clearStatus()
	if p.element != nil && m.viewer != nil && m.cssPainted {
		p.keys = true
		return tea.Batch(closing, p.pic.Init(), m.awaitBox())
	}
	return tea.Batch(closing, p.pic.Init(), m.fillWindow())
}

func (m *Model) startPlayer(name string, element *loop.VideoMsg) tea.Cmd {
	cmd := m.openPlayer(&player{name: name, element: element})
	m.command(m.bridge.client.OpenMedia(ntmediabox.OpenRequest{
		Name:   name,
		Limits: ntmediabox.Limits{MaxFileBytes: m.profile.MaxMediaBytes},
	}))
	m.command(m.bridge.client.Play())
	return cmd
}

// closePlayer stops playback, and removes the file or ends the stream.
func (m *Model) closePlayer() tea.Cmd { return m.endPlayer(jsvm.VideoStopped) }

// endPlayer is closePlayer with what the page is to hear of it.
func (m *Model) endPlayer(phase jsvm.VideoPhase) tea.Cmd {
	if m.player == nil {
		return nil
	}
	p := m.player
	m.tellElement(phase)
	m.player = nil
	if p.stream != nil {
		p.stream.stop()
	}
	m.command(m.bridge.client.Stop())
	m.bridge.speaker.Stop(m.bridge.client.Gen())
	m.removeDownload(p.name)
	return p.pic.Close()
}

// removeDownload deletes a video from the media directory, if there is one.
func (m *Model) removeDownload(name string) {
	if name != "" {
		os.Remove(filepath.Join(m.mediaDir, name))
	}
}

// setPlaying pauses the player or goes on.
func (m *Model) setPlaying(on bool) {
	p, c := m.player, m.bridge.client
	p.playing = on
	switch {
	case p.stream != nil:
		p.stream.session.Pause(!on)
	case on:
		m.command(c.Play())
	default:
		m.command(c.Pause())
	}
}

// playerKey handles a key while a video plays; ctrl+c and q still quit.
func (m *Model) playerKey(k tea.KeyPressMsg) (handled bool, cmd tea.Cmd) {
	p := m.player
	switch k.String() {
	case "ctrl+c", "q":
		return false, nil
	case "esc":
		if m.current == nil { // a video start URL: no page beneath
			return true, m.quit()
		}
		if p.enlarged {
			return true, m.enlarge(false)
		}
		return true, m.closePlayer()
	case "enter":
		if p.enlarged {
			return true, m.enlarge(false)
		}
	case "space":
		m.setPlaying(!p.playing)
	default:
		if !m.soundKey(k.String()) {
			m.moveKey(k.String())
		}
	}
	return true, nil
}

// moveKey goes to another place in the video.
func (m *Model) moveKey(key string) {
	p, c := m.player, m.bridge.client
	if p.stream != nil {
		m.streamKey(key)
		return
	}
	switch key {
	case "left":
		p.seekTo = nil
		m.command(c.Seek(max(p.status.Position-seekStep, 0)))
	case "right":
		p.seekTo = nil
		m.command(c.Seek(min(p.status.Position+seekStep, p.status.Duration)))
	}
}

// onVideo handles the helper's messages.
func (m *Model) onVideo(msg tea.Msg) tea.Cmd {
	switch v := msg.(type) {
	case videoProgressMsg:
		m.setStatus(statusPlain, "downloading · "+humanSize(v.bytes))
	case videoDeadMsg:
		if m.player != nil {
			m.player.dead = true
			if m.player.stream != nil {
				m.player.stream.stop()
			}
		}
	case streamStateMsg:
		if m.player != nil && m.player.stream == v.of {
			m.player.state = v.state
		}
	case streamSoundMsg:
		if m.player != nil && v.state.Gen == m.bridge.client.Gen() {
			m.player.sound = v.state
		}
	case videoStatusMsg:
		if m.player != nil && v.status.Gen == m.bridge.client.Gen() {
			m.player.status = v.status
			m.seekFile()
		}
	case videoFrameMsg:
		m.bridge.pending.Store(false)
		if m.player == nil {
			m.bridge.latest.Store(nil)
			return nil
		}
		p := m.player
		p.waiting = true
		if frame := m.bridge.latest.Load(); p.shape == (image.Point{}) && frame != nil && frame.Gen == m.bridge.client.Gen() {
			p.shape = frame.Image.Rect.Size()
			return tea.Batch(m.showFrame(), m.reportElement())
		}
		return m.showFrame()
	}
	return m.reportElement()
}

// showFrame gives the picture the newest frame that waits, once it has shown
// the one before. A picture drops what it is preparing for anything newer, and
// a large one takes longer to prepare than the next frame takes to arrive:
// without the wait, nothing would be seen until the video paused. A video that
// nobody sees leaves its frames where they are.
func (m *Model) showFrame() tea.Cmd {
	p := m.player
	if !p.waiting || p.pic.Status().Busy || p.inline() && p.visible.Empty() {
		return nil
	}
	p.waiting = false
	frame := m.bridge.latest.Swap(nil)
	if frame == nil || frame.Gen != m.bridge.client.Gen() {
		return nil
	}
	p.frames++
	m.sendSize()
	return p.pic.SetImageImmutable(frame.Image)
}

func clock(d time.Duration) string {
	s := int(d / time.Second)
	if s >= 3600 {
		return fmt.Sprintf("%d:%02d:%02d", s/3600, s/60%60, s%60)
	}
	return fmt.Sprintf("%d:%02d", s/60, s%60)
}

// playerStatus is the status line while a video plays.
func (m *Model) playerStatus() string {
	p := m.player
	switch {
	case p.dead:
		return helperStopped
	case p.stream != nil:
		line, heard := p.streamStatus()
		if heard {
			line = m.withSound(line)
		}
		return line
	case p.status.State == ntmediabox.Failed:
		return clean("can't play: " + p.status.Err)
	case p.status.State == ntmediabox.Loading || p.status.State == ntmediabox.Buffering || p.status.Duration == 0:
		return "loading video"
	}
	mark := "▶"
	if !p.playing {
		mark = "⏸"
	}
	return m.withSound(mark + " " + clock(p.status.Position) + " / " + clock(p.status.Duration))
}
