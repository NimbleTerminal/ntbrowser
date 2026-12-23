// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

package hls

import (
	"context"
	"time"
)

const (
	liveLead     = 3  // target durations between the start and the end of the playlist
	maxOlder     = 3  // playlists in a row that may lag, as a cache's do
	maxOlderSegs = 10 // and by how much, before it is another stream
)

// wantsList says whether the playlist is still worth asking for.
func (s *Session) wantsList() bool {
	if s.list == nil || s.moving {
		return true
	}
	full := s.pending() == nil && len(s.held) == maxHeld
	return !s.list.Ended && (!s.paused || !full || s.jump)
}

func (s *Session) refresh(ctx context.Context, now time.Time) {
	s.refreshed++
	from := s.source()
	s.wg.Go(func() {
		res := listResult{from: from, began: now}
		r, err := s.cfg.Fetch(ctx, Request{URL: from.URL, Kind: PlaylistRequest, Limit: MaxPlaylistBytes})
		if err == nil {
			var p Playlist
			if p, err = Parse(r.Body, r.URL); err == nil && p.Media == nil {
				err = broken("a list of qualities inside another")
			}
			res.media = p.Media
		}
		res.err = err
		s.lists <- res
	})
}

// source is the quality whose playlist is wanted.
func (s *Session) source() Variant {
	if s.moving {
		return s.quality.now()
	}
	return s.variant
}

func (s *Session) onList(r listResult) error {
	s.refreshed--
	if r.from != s.source() {
		return nil // asked for before the quality changed
	}
	s.recheck = false
	if r.err != nil {
		s.lastErr = r.err
		s.listFails++
		if s.moving {
			return s.moveFailed(r.err)
		}
		late := s.list != nil && time.Since(r.began) > s.list.Target // no use in waiting as long again
		if (final(r.err) || late || s.listFails >= maxTries) && s.leave() {
			return nil
		}
		if final(r.err) {
			return r.err
		}
		wait := minRefresh
		if s.list != nil {
			wait = max(wait, s.list.Target/2)
		}
		s.refreshAt = r.began.Add(wait)
		return nil
	}
	s.listFails = 0
	astray := false
	if s.moving {
		if j := s.pending(); j != nil { // of the quality that was left
			s.drop(j)
		}
		if s.list != nil && len(r.media.Segments) > 0 {
			if s.live {
				astray = !s.numberedAlike(r.media, r.began)
			} else {
				s.next = s.place(r.media)
			}
		}
		s.variant, s.moving, s.forced, s.older = r.from, false, false, 0
	}
	s.adopt(r.media, r.began)
	if astray {
		s.goLive()
	}
	return nil
}

// numberedAlike says whether another quality's live playlist seems to count its
// segments as the current one does. Nothing promises it, but all qualities end
// at about the same moment, so the numbers there tell, give or take one.
func (s *Session) numberedAlike(m *Media, began time.Time) bool {
	n := len(s.list.Segments)
	if n == 0 {
		return false
	}
	each := max(length(s.list)/time.Duration(n), time.Millisecond)
	was, is := s.list.Segments[n-1].Seq, m.Segments[len(m.Segments)-1].Seq
	return is+1 >= was && is <= was+1+uint64(max(began.Sub(s.listedAt), 0)/each)
}

// adopt takes a newer playlist: RFC 8216 6.3.4 sets when to ask again, and
// sequence numbers tie it to the one before.
func (s *Session) adopt(m *Media, began time.Time) {
	if s.list != nil {
		s.origin += shift(s.list, m)
		sameDiscs(s.list, m)
	}
	wait := m.Target / 2
	if n := len(m.Segments); n > 0 {
		if end := m.Segments[n-1].Seq + 1; end > s.newest || s.list == nil {
			s.newest, wait = end, m.Target
		}
	}
	s.list, s.listedAt = m, began
	s.refreshAt = began.Add(max(wait, minRefresh))
	if len(m.Segments) == 0 {
		return
	}
	if !s.placed {
		if s.live = !m.Ended; s.live {
			s.next = m.Segments[s.liveStart()].Seq
		} else {
			s.next = m.Segments[0].Seq
		}
		s.placed = true
		return
	}
	if !s.live {
		return
	}
	first, end := m.Segments[0].Seq, m.Segments[len(m.Segments)-1].Seq+1
	if s.older++; end >= s.next {
		s.older = 0
	}
	switch {
	case s.jump:
		s.jump = false
		if edge := s.origin + m.Segments[s.liveStart()].Start; s.pos+m.Target >= edge {
			s.pause(false) // already there
			return
		}
		s.paused = false
		s.goLive()
	case s.next < first, s.older >= maxOlder, end+maxOlderSegs < s.next:
		j := s.pending()
		if s.goLive(); j != nil {
			s.missed(j)
		}
	}
}

// missed notes a live segment that left the playlist before it had been
// fetched. One may be the machine's fault, which was asleep; a failure, or two
// with nothing in between, is the quality's.
func (s *Session) missed(j *job) {
	s.misses++
	if !s.tooSlow(j, time.Since(j.began)) && (j.tries > 0 || s.misses > 1) {
		s.leave()
	}
}

// goLive restarts at the live edge.
func (s *Session) goLive() {
	s.newest = s.list.Segments[len(s.list.Segments)-1].Seq + 1
	s.cut(s.list.Segments[s.liveStart()].Seq)
}

// liveStart is the last segment that begins three target durations before the
// end of the playlist, or the first one.
func (s *Session) liveStart() int {
	latest := length(s.list) - liveLead*s.list.Target
	for i := len(s.list.Segments) - 1; i > 0; i-- {
		if s.list.Segments[i].Start <= latest {
			return i
		}
	}
	return 0
}

// sameDiscs makes b count discontinuities as a does. Many servers let one leave
// the playlist without raising the discontinuity sequence, and each time that
// would look like another discontinuity.
func sameDiscs(a, b *Media) {
	if len(a.Segments) == 0 || len(b.Segments) == 0 {
		return
	}
	lastA, lastB := a.Segments[len(a.Segments)-1], b.Segments[len(b.Segments)-1]
	common := min(lastA.Seq, lastB.Seq)
	if common < a.Segments[0].Seq || common < b.Segments[0].Seq {
		return
	}
	// Unsigned, so it may wrap: these numbers are only ever compared.
	by := a.Segments[common-a.Segments[0].Seq].Disc - b.Segments[common-b.Segments[0].Seq].Disc
	for i := range b.Segments {
		b.Segments[i].Disc += by
	}
}

// shift is how much later the first segment of b plays than that of a.
func shift(a, b *Media) time.Duration {
	if len(a.Segments) == 0 || len(b.Segments) == 0 {
		return 0
	}
	from, to := a.Segments[0].Seq, b.Segments[0].Seq
	switch {
	case to >= from && to-from < uint64(len(a.Segments)):
		return a.Segments[to-from].Start
	case to < from && from-to < uint64(len(b.Segments)):
		return -b.Segments[from-to].Start
	}
	return length(a) // nothing in common: call it the next thing to play
}
