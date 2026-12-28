// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

package jsvm

import (
	"cmp"
	"errors"
	"image"
	"slices"
	"time"

	"github.com/grafana/sobek"

	"nimbleterminal.dev/ntbrowser/dom"
)

// The host plays a <video>; the sandbox decides whether script may ask for it,
// and tells the page what came of it. Only the reader starts a video: play()
// works while the page handles the click of a Press, once for each Press.

// Press is one act of the reader, such as a mouse click. 0 is none.
type Press uint64

type VideoKind uint8

const (
	VideoPlay VideoKind = iota
	VideoPause
	VideoSeek
	VideoStop
	VideoSound // what the element says about its sound has changed
)

// VideoCommand is what the page wants of the host.
type VideoCommand struct {
	Kind  VideoKind
	Node  dom.NodeID
	Start uint64        // the start it is about; rises with every VideoPlay of this document
	Seq   uint64        // rises with every command of this document
	Href  string        // VideoPlay
	At    time.Duration // VideoSeek

	// VideoPlay and VideoSound: the element's muted and its volume, 0 to 1.
	Muted  bool
	Volume float64
}

type VideoPhase uint8

const (
	VideoWaiting VideoPhase = iota // for the first picture, or for data
	VideoPlaying
	VideoPaused
	// A start is over with any of these.
	VideoStopped // by the reader
	VideoEnded
	VideoFailed
	VideoDenied   // the reader said no when asked
	VideoReplaced // another video took its place
)

// VideoState is what the host tells about a start.
type VideoState struct {
	Start                        uint64
	Seq                          uint64 // the last command that it takes into account
	Phase                        VideoPhase
	Live                         bool
	Position, Duration, Buffered time.Duration // Position is the time played when Live; Buffered is what follows it
	Width, Height                int
	Reason                       string // of VideoFailed; for the console, already cleaned
	Unmute                       uint64 // rises each time the reader undoes the page's own mute; 0 for never

	// For the page's layout, not for its scripts. Natural is zero when Width and
	// Height give the shape alone, as those of a frame made to fit. Shown says
	// that the player has a picture to show in the element's place.
	Natural image.Point
	Shown   bool
}

const (
	videoTick = 250 * time.Millisecond // between two timeupdate events

	haveNothing, haveMetadata, haveCurrentData, haveEnoughData = 0, 1, 2, 4

	mediaErrNetwork, mediaErrSource = 2, 4
)

type videoFields struct {
	mediaErrorProto, timeRangesProto, videoProto *sobek.Object

	videos      map[dom.NodeID]*videoElement
	videoSeq    uint64
	videoEvents []videoEvent // for the page, in order
	videoLater  bool         // their delivery is scheduled

	presses   Press // the newest
	pressUsed bool  // it has started a video
	press     Press // the one whose click the page is handling
}

// videoElement is the state of a <video>. The zero value is one that has not
// been started.
type videoElement struct {
	start  uint64        // the start under way or playing, 0 for none
	await  uint64        // states from before this command are out of date
	pin    *sobek.Object // keeps the element's object while there is a start
	src    string        // the src attribute at the start
	hasSrc bool

	promise         *sobek.Object // of the play() calls that wait for the first picture
	resolve, reject func(any) error

	state    VideoState
	playing  bool // the opposite of paused
	shown    bool // this start has had its first picture
	resuming bool // this start goes on with a paused video
	told     bool // the page has had a play event, and no pause event since
	seeking  bool
	ended    bool
	loaded   bool // the page has had a loadstart event for this source
	ready    int  // readyState
	href     string
	err      *sobek.Object
	ticked   time.Time

	muted   *bool // nil: as the attribute says
	volume  *float64
	unmuted uint64 // the last VideoState.Unmute
}

type videoEvent struct {
	node   dom.NodeID
	object *sobek.Object // kept until the page has heard of it
	typ    string
	settle func() error // instead of an event
}

// NewPress begins an act of the reader. The one before it can no longer start
// a video.
func (s *Sandbox) NewPress() Press {
	s.presses++
	s.pressUsed = false
	return s.presses
}

// PressUsed reports whether p cannot start a video, or not any more.
func (s *Sandbox) PressUsed(p Press) bool {
	return p == 0 || p != s.presses || s.pressUsed
}

// video is the state of a <video>, made when first asked for.
func (s *Sandbox) video(n *dom.Node) *videoElement {
	v := s.videos[n.ID()]
	if v == nil {
		v = &videoElement{}
		s.videos[n.ID()] = v
	}
	return v
}

func (s *Sandbox) inDocument(n *dom.Node) bool {
	return n != nil && s.tree.ComposedRoot(n) == s.tree.Root()
}

// StartVideo is the default action of a press on a <video>. It does nothing
// when the page's own play() used the press. With ErrDisabled the page has no
// scripts any more, and the host may start the video itself.
func (s *Sandbox) StartVideo(node dom.NodeID, p Press) error {
	if s.disabled {
		return ErrDisabled
	}
	n := s.tree.Node(node)
	if !s.inDocument(n) || s.PressUsed(p) {
		return nil
	}
	if v := s.video(n); v.start == 0 || !v.playing {
		s.startVideo(n, v)
	}
	return nil
}

// startVideo asks the host, and reports whether it took the request. Its caller
// has seen to it that the reader wants this.
func (s *Sandbox) startVideo(n *dom.Node, v *videoElement) bool {
	href := ""
	if s.cfg.Video != nil && s.cfg.VideoSource != nil {
		href = s.cfg.VideoSource(n.ID())
	}
	err := errors.New("no source that can be played")
	if href != "" {
		s.pressUsed = true
		s.videoSeq++
		// The attribute is what an element begins with. Once the host has been
		// told, only the property changes it.
		muted := isMuted(n, v)
		v.muted = &muted
		err = s.cfg.Video(VideoCommand{Kind: VideoPlay, Node: n.ID(), Start: s.videoSeq, Seq: s.videoSeq, Href: href, Muted: muted, Volume: volumeOf(v)})
	}
	if err != nil {
		if v.start == 0 {
			s.host.Log("warn", "video: "+err.Error())
			s.failVideo(n.ID(), v, mediaErrSource)
		}
		return false
	}
	v.resuming = v.start != 0
	v.start, v.await = s.videoSeq, 0
	v.src, v.hasSrc = n.Attr("src")
	v.pin = s.wrap(n).(*sobek.Object)
	v.href, v.err = s.imageURL(href), nil
	v.playing, v.shown, v.ended = true, false, false
	if !v.loaded {
		v.loaded = true
		s.videoEvent(n.ID(), v, "loadstart")
	}
	return true
}

// videoCommand sends one about the current start.
func (s *Sandbox) videoCommand(node dom.NodeID, v *videoElement, kind VideoKind, at time.Duration) {
	s.videoSeq++
	v.await = s.videoSeq
	if s.cfg.Video != nil {
		_ = s.cfg.Video(VideoCommand{Kind: kind, Node: node, Start: v.start, Seq: s.videoSeq, At: at})
	}
}

// setSound changes what the element says about its sound, where not nil, and
// passes a change on. The host's states have nothing to do with it, so none is
// out of date.
func (s *Sandbox) setSound(n *dom.Node, v *videoElement, muted *bool, volume *float64) {
	wasMuted, was := isMuted(n, v), volumeOf(v)
	v.muted, v.volume = cmp.Or(muted, v.muted), cmp.Or(volume, v.volume)
	if isMuted(n, v) == wasMuted && volumeOf(v) == was {
		return
	}
	s.videoEvent(n.ID(), v, "volumechange")
	if v.start != 0 && s.cfg.Video != nil {
		s.videoSeq++
		_ = s.cfg.Video(VideoCommand{Kind: VideoSound, Node: n.ID(), Start: v.start, Seq: s.videoSeq, Muted: isMuted(n, v), Volume: volumeOf(v)})
	}
}

func (s *Sandbox) pauseVideo(node dom.NodeID, v *videoElement) {
	switch {
	case v.start == 0 || !v.playing:
	case !v.shown && !v.resuming:
		s.stopVideo(node, v)
	default:
		s.videoCommand(node, v, VideoPause, 0)
		v.shown = true
		s.videoPaused(node, v)
		s.settleVideo(v, "AbortError")
	}
}

// stopVideo ends a start on the page's behalf.
func (s *Sandbox) stopVideo(node dom.NodeID, v *videoElement) {
	if v.start == 0 {
		return
	}
	s.videoCommand(node, v, VideoStop, 0)
	s.settleVideo(v, "AbortError")
	s.endVideo(v, haveMetadata)
}

// resetVideo is load(), which a new src also means. Nothing is fetched.
func (s *Sandbox) resetVideo(node dom.NodeID, v *videoElement) {
	s.stopVideo(node, v)
	if v.loaded || v.err != nil {
		s.videoEvent(node, v, "emptied")
	}
	*v = videoElement{muted: v.muted, volume: v.volume, unmuted: v.unmuted}
	if n := s.tree.Node(node); n != nil {
		s.tree.ForgetVideoShape(n)
	}
}

// VideoStart is the element's start that is under way, 0 for none.
func (s *Sandbox) VideoStart(node dom.NodeID) uint64 {
	if v := s.videos[node]; v != nil {
		return v.start
	}
	return 0
}

func (s *Sandbox) seekVideo(node dom.NodeID, v *videoElement, to time.Duration) {
	if v.start == 0 || !v.shown || v.state.Live {
		return
	}
	to = max(0, to)
	if v.state.Duration > 0 {
		to = min(to, v.state.Duration)
	}
	s.videoCommand(node, v, VideoSeek, to)
	v.state.Position = to
	if !v.seeking {
		v.seeking = true
		s.videoEvent(node, v, "seeking")
	}
}

// endVideo leaves the element ready for another start.
func (s *Sandbox) endVideo(v *videoElement, ready int) {
	v.start, v.await, v.pin = 0, 0, nil
	v.playing, v.shown, v.resuming, v.told, v.seeking = false, false, false, false, false
	v.ready = min(v.ready, ready)
}

func (s *Sandbox) failVideo(node dom.NodeID, v *videoElement, code int) {
	v.err = s.mediaError(code)
	s.videoEvent(node, v, "error")
	s.endVideo(v, haveNothing)
	v.loaded = false
}

// videoPaused tells the page that a video it saw playing no longer does.
func (s *Sandbox) videoPaused(node dom.NodeID, v *videoElement) {
	v.playing = false
	if v.told {
		v.told = false
		s.videoEvent(node, v, "timeupdate")
		s.videoEvent(node, v, "pause")
	}
}

// settleVideo settles what play() returned, once the events before it are out.
func (s *Sandbox) settleVideo(v *videoElement, refusal string) {
	if v.promise == nil {
		return
	}
	resolve, reject := v.resolve, v.reject
	v.promise, v.resolve, v.reject = nil, nil, nil
	s.queueVideo(videoEvent{settle: func() error {
		if refusal == "" {
			return resolve(sobek.Undefined())
		}
		return reject(s.eventException(refusal, videoRefusals[refusal]))
	}})
}

var videoRefusals = map[string]string{
	"NotAllowedError":   "only the reader's click can start a video",
	"AbortError":        "the start was given up",
	"NotSupportedError": "the video cannot be played",
}

// videoEvent has an event fired once the running script has returned. One that
// is already on its way is not repeated, so a script cannot pile them up.
func (s *Sandbox) videoEvent(node dom.NodeID, v *videoElement, typ string) {
	if slices.ContainsFunc(s.videoEvents, func(e videoEvent) bool { return e.node == node && e.typ == typ }) {
		return
	}
	object := v.pin
	if object == nil {
		object = s.wrap(s.tree.Node(node)).(*sobek.Object)
	}
	s.queueVideo(videoEvent{node: node, object: object, typ: typ})
}

func (s *Sandbox) queueVideo(e videoEvent) {
	s.videoEvents = append(s.videoEvents, e)
	s.videoEventsLater()
}

func (s *Sandbox) videoEventsLater() {
	if !s.videoLater {
		s.videoLater = true
		s.host.Later(0, func() {
			s.videoLater = false
			s.fireVideoEvents()
		})
	}
}

// videoEventsTurn is how long one turn goes on to another event. Each may take
// a whole slice, and the reader's next page waits meanwhile.
const videoEventsTurn = 20 * time.Millisecond

// fireVideoEvents delivers what is queued now; what the listeners cause comes
// in another turn. Each event is an entry of its own, and none carries a press.
func (s *Sandbox) fireVideoEvents() {
	began := time.Now()
	for n := len(s.videoEvents); n > 0 && time.Since(began) < videoEventsTurn; n-- {
		if s.disabled {
			s.videoEvents = nil
			return
		}
		e := s.videoEvents[0]
		s.videoEvents = slices.Delete(s.videoEvents, 0, 1) // and forget its element
		var err error
		if e.settle != nil {
			err = s.Run(func(*sobek.Runtime) error { return e.settle() })
		} else {
			_, err = s.Dispatch(Event{Type: e.typ, Target: e.node, NoBubble: true, AllowDetached: true, NonCancelable: true})
		}
		if err != nil {
			s.host.Log("error", err.Error())
		}
	}
	if len(s.videoEvents) > 0 {
		s.videoEventsLater()
	}
}

// CheckVideo stops a video whose element has left the document or has another
// src. The loop calls it when a turn is over.
func (s *Sandbox) CheckVideo() {
	for id, v := range s.videos {
		if v.start == 0 {
			continue
		}
		n := s.tree.Node(id)
		if !s.inDocument(n) {
			if n != nil {
				s.videoPaused(id, v)
			}
			s.stopVideo(id, v)
		} else if src, ok := n.Attr("src"); src != v.src || ok != v.hasSrc {
			s.resetVideo(id, v)
		}
	}
}

// SetVideo tells the page how its video does. States of an earlier start, of an
// element that has gone, and from before the page's last command are dropped.
func (s *Sandbox) SetVideo(node dom.NodeID, st VideoState) error {
	if s.disabled {
		return ErrDisabled
	}
	v, n := s.videos[node], s.tree.Node(node)
	if v == nil || v.start == 0 || st.Start != v.start || n == nil {
		return nil
	}
	if st.Unmute > v.unmuted { // an act of the reader's, whatever the page has asked for since
		v.unmuted = st.Unmute
		muted, volume := false, volumeOf(v)
		if volume == 0 {
			volume = 1
		}
		s.setSound(n, v, &muted, &volume)
	}
	over := st.Phase >= VideoStopped
	if !over && st.Seq < v.await {
		return nil
	}
	was := v.state.Phase
	if st.Phase == VideoPlaying || st.Phase == VideoPaused || st.Phase == VideoEnded {
		// The host tells only its newest state, so one that can only follow a
		// picture stands for the picture as well.
		s.videoShown(node, v, st, was)
	}
	if !over {
		s.videoMoved(node, v, st)
	}
	switch st.Phase {
	case VideoWaiting:
		if v.shown {
			v.ready = haveCurrentData
			s.videoPlays(node, v)
			if was != VideoWaiting {
				s.videoEvent(node, v, "waiting")
			}
		}
	case VideoPaused:
		s.videoPaused(node, v)
	case VideoStopped, VideoReplaced:
		s.videoPaused(node, v)
		s.settleVideo(v, "AbortError")
		s.endVideo(v, haveMetadata)
	case VideoEnded:
		if v.state.Duration > 0 {
			v.state.Position = v.state.Duration
		}
		s.videoPaused(node, v)
		s.videoEvent(node, v, "ended")
		s.endVideo(v, haveCurrentData)
		v.ended = true
	case VideoDenied:
		s.settleVideo(v, "NotAllowedError")
		s.endVideo(v, haveNothing)
		v.loaded = false
	case VideoFailed:
		code := mediaErrSource
		if v.ready > haveNothing {
			code = mediaErrNetwork
		}
		s.host.Log("error", "video: "+st.Reason)
		s.videoPaused(node, v)
		s.settleVideo(v, "NotSupportedError")
		s.failVideo(node, v, code)
	}
	v.state.Phase = st.Phase
	s.fireVideoEvents()
	return nil
}

// videoShown handles a state in which there is a picture.
func (s *Sandbox) videoShown(node dom.NodeID, v *videoElement, st VideoState, was VideoPhase) {
	if v.ready == haveNothing {
		v.state.Width, v.state.Height, v.state.Duration, v.state.Live = st.Width, st.Height, st.Duration, st.Live
		s.videoEvent(node, v, "durationchange")
		s.videoEvent(node, v, "loadedmetadata")
		s.videoEvent(node, v, "loadeddata")
	}
	if v.ready <= haveCurrentData {
		s.videoEvent(node, v, "canplay")
	}
	v.ready = haveEnoughData
	first := !v.shown
	v.shown = true
	if first || st.Phase == VideoPlaying {
		s.videoPlays(node, v)
		if first || was != VideoPlaying {
			s.videoEvent(node, v, "playing")
		}
	}
	s.settleVideo(v, "")
	if v.seeking {
		v.seeking = false
		s.videoEvent(node, v, "seeked")
	}
}

func (s *Sandbox) videoPlays(node dom.NodeID, v *videoElement) {
	v.playing = true
	if !v.told {
		v.told = true
		s.videoEvent(node, v, "play")
	}
}

// videoMoved takes over the figures of a state.
func (s *Sandbox) videoMoved(node dom.NodeID, v *videoElement, st VideoState) {
	if v.ready > haveNothing && (st.Duration != v.state.Duration || st.Live != v.state.Live) {
		s.videoEvent(node, v, "durationchange")
	}
	moved := st.Position != v.state.Position
	v.state = st
	if now := s.cfg.Clock(); moved && now.Sub(v.ticked) >= videoTick {
		v.ticked = now
		s.videoEvent(node, v, "timeupdate")
	}
}
