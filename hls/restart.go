// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

package hls

import "time"

// A byte stream only goes forward and keeps its shape. There are two ways to
// another one: a drain plays the old one to its end first, and a cut leaves it.

// drains says whether j has to wait for a new stream: RFC 8216 lets anything
// change at a discontinuity, and an init segment describes all that follows.
// Segments are decrypted here, so a new key changes nothing for the helper.
//
// Live qualities may be numbered differently, so that after a change of quality
// a segment comes twice. Within one stream that would stop the helper.
func (e *epoch) drains(j *job) bool {
	return j.from != e.from || j.seg.Disc != e.disc || !sameInit(j.seg.Init, e.init)
}

func sameInit(a, b *Init) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.URL == b.URL && a.Range == b.Range
}

// step cuts to another segment of a recording.
func (s *Session) step(d time.Duration) {
	s.cutTo(func(segs []Segment) (int, bool) { return stepTo(segs, s.pos, d) })
}

func (s *Session) seek(to time.Duration) {
	s.cutTo(func(segs []Segment) (int, bool) { return segmentAt(segs, to) })
}

func (s *Session) cutTo(find func([]Segment) (index int, ok bool)) {
	if s.live || s.list == nil {
		return
	}
	if i, ok := find(s.list.Segments); ok {
		s.cut(s.list.Segments[i].Seq)
	}
}

// segmentAt finds the last segment that starts by the time at, or else the
// first one there is.
func segmentAt(segs []Segment, at time.Duration) (index int, ok bool) {
	for i, s := range segs {
		if !s.Gap && (!ok || s.Start <= at) {
			index, ok = i, true
		}
	}
	return index, ok
}

// stepTo finds the segment that holds pos+d. A stream can only begin with a
// whole segment, so the step may be shorter or longer than d, but it never
// goes the wrong way: at least one segment on, or back to an earlier start.
func stepTo(segs []Segment, pos, d time.Duration) (index int, ok bool) {
	for i, s := range segs {
		if s.Gap {
			continue
		}
		if d > 0 {
			if s.Start > pos && (!ok || s.Start <= pos+d) {
				index, ok = i, true
			}
		} else if s.Start < pos && (!ok || s.Start <= pos+d) {
			index, ok = i, true
		}
	}
	return index, ok
}
