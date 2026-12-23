// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

package jsvm

import (
	"math"
	"strings"
	"time"

	"github.com/grafana/sobek"

	"nimbleterminal.dev/ntbrowser/dom"
)

func (s *Sandbox) videoNode(v sobek.Value) *dom.Node {
	n := s.node(v)
	if n.Tag() != "video" {
		panic(s.vm.NewTypeError("not an HTMLVideoElement"))
	}
	return n
}

// installVideo is HTMLMediaElement as far as players need it, and
// HTMLVideoElement on top.
func (s *Sandbox) installVideo() {
	vm := s.vm
	s.videos = map[dom.NodeID]*videoElement{}
	constants := func(name string, proto *sobek.Object, first int, names ...string) {
		for i, key := range names {
			defineFrozen(proto, key, vm.ToValue(first+i))
			defineFrozen(vm.Get(name).(*sobek.Object), key, vm.ToValue(first+i))
		}
	}
	p := vm.NewObject()
	_ = p.SetPrototype(s.htmlProto)
	s.domType("HTMLMediaElement", p, nil)
	constants("HTMLMediaElement", p, 0, "HAVE_NOTHING", "HAVE_METADATA", "HAVE_CURRENT_DATA", "HAVE_FUTURE_DATA", "HAVE_ENOUGH_DATA")
	constants("HTMLMediaElement", p, 0, "NETWORK_EMPTY", "NETWORK_IDLE", "NETWORK_LOADING", "NETWORK_NO_SOURCE")
	s.videoProto = vm.NewObject()
	_ = s.videoProto.SetPrototype(p)
	s.domType("HTMLVideoElement", s.videoProto, nil)
	s.mediaErrorProto = vm.NewObject()
	s.domType("MediaError", s.mediaErrorProto, nil)
	constants("MediaError", s.mediaErrorProto, 1, "MEDIA_ERR_ABORTED", "MEDIA_ERR_NETWORK", "MEDIA_ERR_DECODE", "MEDIA_ERR_SRC_NOT_SUPPORTED")
	s.installTimeRanges()

	s.method(p, "play", func(c sobek.FunctionCall) sobek.Value { return s.play(s.videoNode(c.This)) })
	s.method(p, "pause", func(c sobek.FunctionCall) sobek.Value {
		n := s.videoNode(c.This)
		s.pauseVideo(n.ID(), s.video(n))
		return sobek.Undefined()
	})
	s.method(p, "load", func(c sobek.FunctionCall) sobek.Value {
		n := s.videoNode(c.This)
		s.resetVideo(n.ID(), s.video(n))
		return sobek.Undefined()
	})
	s.method(p, "canPlayType", func(c sobek.FunctionCall) sobek.Value {
		s.videoNode(c.This)
		if s.cfg.CanPlay == nil {
			return vm.ToValue("")
		}
		return vm.ToValue(s.cfg.CanPlay(c.Argument(0).String()))
	})

	get := func(proto *sobek.Object, name string, read func(*dom.Node, *videoElement) any) {
		s.accessor(proto, name, func(t sobek.Value) sobek.Value {
			n := s.videoNode(t)
			return vm.ToValue(read(n, s.video(n)))
		}, nil)
	}
	get(p, "currentSrc", func(_ *dom.Node, v *videoElement) any { return v.href })
	get(p, "paused", func(_ *dom.Node, v *videoElement) any { return !v.playing })
	get(p, "ended", func(_ *dom.Node, v *videoElement) any { return v.ended })
	get(p, "seeking", func(_ *dom.Node, v *videoElement) any { return v.seeking })
	get(p, "readyState", func(_ *dom.Node, v *videoElement) any { return v.ready })
	get(p, "networkState", func(n *dom.Node, v *videoElement) any {
		switch {
		case v.err != nil:
			return 3
		case v.start != 0:
			return 2
		case s.cfg.VideoSource != nil && s.cfg.VideoSource(n.ID()) != "":
			return 1
		}
		return 0
	})
	get(p, "duration", func(_ *dom.Node, v *videoElement) any {
		switch {
		case v.ready == haveNothing || !v.state.Live && v.state.Duration == 0:
			return math.NaN()
		case v.state.Live:
			return math.Inf(1)
		}
		return v.state.Duration.Seconds()
	})
	get(p, "error", func(_ *dom.Node, v *videoElement) any {
		if v.err == nil {
			return sobek.Null()
		}
		return v.err
	})
	get(p, "buffered", func(_ *dom.Node, v *videoElement) any {
		if v.start == 0 {
			return s.timeRanges(0, 0)
		}
		return s.timeRanges(v.state.Position, v.state.Position+v.state.Buffered)
	})
	get(p, "seekable", func(_ *dom.Node, v *videoElement) any {
		if v.state.Live {
			return s.timeRanges(0, 0)
		}
		return s.timeRanges(0, v.state.Duration)
	})
	get(s.videoProto, "videoWidth", func(_ *dom.Node, v *videoElement) any { return v.state.Width })
	get(s.videoProto, "videoHeight", func(_ *dom.Node, v *videoElement) any { return v.state.Height })

	s.accessor(p, "currentTime", func(t sobek.Value) sobek.Value {
		return vm.ToValue(s.video(s.videoNode(t)).state.Position.Seconds())
	}, func(t, to sobek.Value) {
		n, at := s.videoNode(t), s.finite(to)
		s.seekVideo(n.ID(), s.video(n), time.Duration(max(0, min(at, 1e9))*float64(time.Second)))
	})
	s.accessor(p, "muted", func(t sobek.Value) sobek.Value {
		return vm.ToValue(isMuted(s.videoNode(t), s.video(s.videoNode(t))))
	}, func(t, to sobek.Value) {
		n, muted := s.videoNode(t), to.ToBoolean()
		v := s.video(n)
		if muted != isMuted(n, v) {
			s.videoEvent(n.ID(), v, "volumechange")
		}
		v.muted = &muted
	})
	s.accessor(p, "volume", func(t sobek.Value) sobek.Value {
		return vm.ToValue(volumeOf(s.video(s.videoNode(t))))
	}, func(t, to sobek.Value) {
		n, volume := s.videoNode(t), s.finite(to)
		if volume < 0 || volume > 1 {
			panic(s.eventException("IndexSizeError", "volume must be from 0 to 1"))
		}
		v := s.video(n)
		if volume != volumeOf(v) {
			s.videoEvent(n.ID(), v, "volumechange")
		}
		v.volume = &volume
	})
	// The helper has one speed.
	s.accessor(p, "playbackRate", func(t sobek.Value) sobek.Value {
		s.videoNode(t)
		return vm.ToValue(1)
	}, func(t, _ sobek.Value) { s.videoNode(t) })

	for _, name := range []string{"autoplay", "controls", "loop", "playsInline"} {
		proto, attr := p, strings.ToLower(name)
		if name == "playsInline" {
			proto = s.videoProto
		}
		s.accessor(proto, name, func(t sobek.Value) sobek.Value {
			_, ok := s.videoNode(t).Attr(attr)
			return vm.ToValue(ok)
		}, func(t, on sobek.Value) {
			if n := s.videoNode(t); on.ToBoolean() {
				s.must(s.tree.SetAttr(n, attr, ""))
			} else {
				s.tree.RemoveAttr(n, attr)
			}
		})
	}
	for _, name := range []string{"src", "preload", "poster"} {
		proto := p
		if name == "poster" {
			proto = s.videoProto
		}
		s.accessor(proto, name, func(t sobek.Value) sobek.Value {
			v, ok := s.videoNode(t).Attr(name)
			if ok && name != "preload" {
				v = s.imageURL(v)
			}
			return vm.ToValue(v)
		}, func(t, to sobek.Value) {
			n := s.videoNode(t)
			s.must(s.tree.SetAttr(n, name, to.String()))
			s.attributeChanged(n, name)
		})
	}
}

// play is the only way for script to start a video.
func (s *Sandbox) play(n *dom.Node) sobek.Value {
	v := s.video(n)
	refuse := func(name string) sobek.Value {
		promise, _, reject := s.vm.NewPromise()
		s.must(reject(s.eventException(name, videoRefusals[name])))
		return s.vm.ToValue(promise)
	}
	if v.start != 0 && v.playing {
		if v.shown {
			promise, resolve, _ := s.vm.NewPromise()
			s.must(resolve(sobek.Undefined()))
			return s.vm.ToValue(promise)
		}
	} else {
		switch {
		case s.cfg.Video == nil:
			s.startVideo(n, v) // sets error
			return refuse("NotSupportedError")
		case s.PressUsed(s.press):
			return refuse("NotAllowedError")
		case !s.inDocument(n):
			return refuse("AbortError")
		case !s.startVideo(n, v):
			return refuse("NotSupportedError")
		}
	}
	if v.promise == nil {
		promise, resolve, reject := s.vm.NewPromise()
		v.promise, v.resolve, v.reject = s.vm.ToValue(promise).(*sobek.Object), resolve, reject
	}
	return v.promise
}

func isMuted(n *dom.Node, v *videoElement) bool {
	if v.muted != nil {
		return *v.muted
	}
	_, ok := n.Attr("muted")
	return ok
}

func volumeOf(v *videoElement) float64 {
	if v.volume != nil {
		return *v.volume
	}
	return 1
}

func (s *Sandbox) finite(v sobek.Value) float64 {
	f := v.ToFloat()
	if math.IsNaN(f) || math.IsInf(f, 0) {
		panic(s.vm.NewTypeError("the value must be a finite number"))
	}
	return f
}

// mediaError says no more than the kind of failure: what another site answered
// is not the page's to read. The console has the reason.
func (s *Sandbox) mediaError(code int) *sobek.Object {
	e := s.vm.NewObject()
	_ = e.SetPrototype(s.mediaErrorProto)
	defineFrozen(e, "code", s.vm.ToValue(code))
	defineFrozen(e, "message", s.vm.ToValue(videoRefusals["NotSupportedError"]))
	return e
}

func (s *Sandbox) installTimeRanges() {
	vm := s.vm
	s.timeRangesProto = vm.NewObject()
	s.domType("TimeRanges", s.timeRangesProto, nil)
	s.accessor(s.timeRangesProto, "length", func(t sobek.Value) sobek.Value {
		return value(s.brand(t, "TimeRanges"), "length")
	}, nil)
	for _, side := range []string{"start", "end"} {
		s.method(s.timeRangesProto, side, func(c sobek.FunctionCall) sobek.Value {
			st := s.brand(c.This, "TimeRanges")
			if int64(webIDLUint32(c.Argument(0))) >= value(st, "length").ToInteger() {
				panic(s.eventException("IndexSizeError", "no such time range"))
			}
			return value(st, side)
		})
	}
}

// timeRanges is one range, or none when it is empty.
func (s *Sandbox) timeRanges(from, to time.Duration) *sobek.Object {
	o, st := s.vm.NewObject(), s.record()
	_ = o.SetPrototype(s.timeRangesProto)
	length := 0
	if to > from {
		length = 1
	}
	for key, v := range map[string]any{"kind": "TimeRanges", "length": length, "start": from.Seconds(), "end": to.Seconds()} {
		_ = st.Set(key, v)
	}
	s.putPrivate(o, st)
	return o
}
