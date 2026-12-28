// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

package hls

import (
	"cmp"
	"errors"
	"image"
	"slices"
	"strings"
	"time"
)

const (
	maxLines       = 1080
	firstBandwidth = 3_000_000   // bits per second, before anything has been measured
	speedShare     = 0.7         // of the measured speed that a quality may need
	goodInARow     = 3           // segments, before the next step up
	outFor         = time.Minute // a quality that failed
)

var errAudioOnly = errors.New("audio-only stream · not supported yet")

// usable keeps the qualities that can be shown, from the lowest bandwidth up.
func usable(vs []Variant) []Variant {
	var out, tall []Variant
	for _, v := range vs {
		switch {
		case !video(v):
		case lines(v) > maxLines:
			tall = append(tall, v)
		default:
			out = append(out, v)
		}
	}
	if len(out) == 0 && len(tall) > 0 { // better than nothing
		out = append(out, slices.MinFunc(tall, func(a, b Variant) int { return cmp.Compare(lines(a), lines(b)) }))
	}
	slices.SortStableFunc(out, func(a, b Variant) int { return cmp.Compare(a.Bandwidth, b.Bandwidth) })
	return out
}

func lines(v Variant) int {
	if v.Width > 0 {
		return min(v.Width, v.Height) // 1080 x 1920 is no more than 1920 x 1080
	}
	return v.Height
}

// video says whether a variant has moving pictures. One that names no codecs
// may have.
func video(v Variant) bool {
	if v.Codecs == "" {
		return true
	}
	for c := range strings.SplitSeq(v.Codecs, ",") {
		kind, _, _ := strings.Cut(strings.TrimSpace(c), ".")
		switch strings.ToLower(kind) {
		case "avc1", "avc3", "hvc1", "hev1", "dvh1", "dvhe", "vp8", "vp08", "vp9", "vp09", "av01", "mp4v":
			return true
		}
	}
	return false
}

// chooser picks a quality by the size of the picture and the measured speed.
type chooser struct {
	variants []Variant   // by bandwidth
	size     image.Point // of the largest
	cur      int
	out      map[int]time.Time // failed: not to be chosen until then
	speed    float64           // bits per second, a moving average
	good     int               // segments in a row fast enough for the next quality up
	slow     bool              // the last one took longer to fetch than to play
	fallback bool              // cur was not chosen: others failed
}

func newChooser(vs []Variant) *chooser {
	c := &chooser{variants: vs, out: map[int]time.Time{}}
	for _, v := range vs {
		if v.Width > c.size.X && v.Height > 0 {
			c.size = image.Pt(v.Width, v.Height)
		}
	}
	return c
}

func (c *chooser) now() Variant { return c.variants[c.cur] }

func (c *chooser) move(i int) { c.cur, c.good, c.slow = i, 0, false }

// start makes the first choice for a picture of the given height.
func (c *chooser) start(height int) {
	c.move(c.pick(firstBandwidth, height, func(int) bool { return true }))
}

// pick is the best of the allowed qualities within a bandwidth. More lines
// than the picture has are wasted, so the shortest that fills it is the limit.
func (c *chooser) pick(bandwidth float64, height int, allowed func(int) bool) int {
	limit := 0
	for i, v := range c.variants {
		if allowed(i) && (limit == 0 || (limit < height && v.Height > limit) || (v.Height >= height && v.Height < limit)) {
			limit = v.Height
		}
	}
	best := -1
	for i, v := range c.variants {
		if allowed(i) && v.Height <= limit && (best < 0 || float64(v.Bandwidth) <= bandwidth) {
			best = i
		}
	}
	if best < 0 {
		return c.cur
	}
	return best
}

// measured learns from a segment of the current quality.
func (c *chooser) measured(size int, took, plays time.Duration) {
	speed := float64(size) * 8 / max(took, time.Millisecond).Seconds()
	c.slow = took > plays
	switch {
	case c.speed == 0, c.slow: // no time for an average
		c.speed = speed
	default:
		c.speed += 0.4 * (speed - c.speed)
	}
	if up := c.cur + 1; up < len(c.variants) && speed*speedShare >= float64(c.variants[up].Bandwidth) {
		c.good++
	} else {
		c.good = 0
	}
}

// next chooses the quality of the next segment: down as far as needed at once,
// up one at a time. restarts says that any change restarts the decoder.
func (c *chooser) next(height int, buffered, target time.Duration, limit int64, restarts bool, now time.Time) int {
	if c.speed == 0 {
		return c.cur
	}
	allowed := func(i int) bool {
		return !c.out[i].After(now) && float64(c.variants[i].Bandwidth)/8*target.Seconds() <= float64(limit)
	}
	budget := c.speed * speedShare
	best := c.pick(budget, height, allowed)
	switch {
	case c.slow && buffered < target && best >= c.cur: // its stated bandwidth is not the truth
		for best = c.cur; best > 0; {
			if best--; allowed(best) {
				return best
			}
		}
		return c.cur
	case best < c.cur:
		if restarts && !c.fallback && float64(c.now().Bandwidth) <= budget && allowed(c.cur) {
			return c.cur // only the picture is smaller
		}
	case best > c.cur:
		if c.good < goodInARow || (restarts && c.now().Height >= height) {
			return c.cur
		}
		for i := c.cur + 1; i < best; i++ {
			if allowed(i) {
				return i
			}
		}
	}
	return best
}

// fail sets the current quality aside and names the next lower one, else the
// next higher. When there is none, all of them count again.
func (c *chooser) fail(now time.Time) (int, bool) {
	c.out[c.cur] = now.Add(outFor)
	for i := c.cur - 1; i >= 0; i-- {
		if !c.out[i].After(now) {
			return i, true
		}
	}
	for i := c.cur + 1; i < len(c.variants); i++ {
		if !c.out[i].After(now) {
			return i, true
		}
	}
	clear(c.out)
	return c.cur, false
}

// final says that asking again would bring the same answer.
func final(err error) bool {
	for _, f := range []error{ErrRefused, ErrProtected, ErrUnsupported, ErrLimit} {
		if errors.Is(err, f) {
			return true
		}
	}
	return false
}

// moveTo asks for another quality's playlist. Nothing more is fetched until it
// is here; what is buffered plays on. forced means that the current one is of
// no use.
func (s *Session) moveTo(i int, forced bool) {
	s.quality.move(i)
	s.quality.fallback = forced
	s.moving, s.forced, s.refreshAt = true, forced, time.Now()
}

// leave gives up the current quality, if there is another.
func (s *Session) leave() bool {
	if s.quality == nil {
		return false
	}
	i, ok := s.quality.fail(time.Now())
	if ok {
		s.moveTo(i, true)
	}
	return ok
}

// tooSlow learns from a fetch that has taken took and brought nothing. If its
// segment should have been played by now it goes to a lower quality at once:
// trying again would take as long.
func (s *Session) tooSlow(j *job, took time.Duration) bool {
	q := s.quality
	if q == nil || took <= j.seg.Duration {
		return false
	}
	// It was no faster than this. How much had come is not known.
	q.measured(max(int(float64(q.now().Bandwidth)/8*j.seg.Duration.Seconds()), 1), took, j.seg.Duration)
	now := time.Now()
	to := s.choose(j.seg, now)
	if to >= q.cur {
		return false
	}
	q.out[q.cur] = now.Add(outFor)
	s.moveTo(to, false)
	return true
}

// choose asks for the best quality for a segment. A change restarts the
// decoder if there is an init segment, and always when live (see drains).
func (s *Session) choose(seg Segment, now time.Time) int {
	return s.quality.next(s.cfg.Height(), s.end-s.pos, s.list.Target, s.cfg.SegmentLimit, s.live || seg.Init != nil, now)
}

// moveFailed is a new quality whose playlist cannot be had.
func (s *Session) moveFailed(err error) error {
	if s.list != nil && !s.forced { // it was only an improvement
		s.quality.fail(time.Now())
		s.quality.move(slices.Index(s.quality.variants, s.variant))
		s.moving = false
		return nil
	}
	if s.leave() {
		return nil
	}
	if final(err) || (s.list == nil && s.listFails >= maxTries) || (s.list != nil && !s.live && s.dry()) {
		return err
	}
	s.refreshAt = time.Now().Add(minRefresh)
	return nil
}

// place finds the segment of m that plays when s.next does. The qualities of a
// recording may be cut or numbered differently. Going back would stop the
// helper, so a small overlap is not worth having.
func (s *Session) place(m *Media) uint64 {
	const tolerance = 250 * time.Millisecond
	at := length(s.list)
	if i, ok := s.index(s.next); ok {
		at = s.list.Segments[i].Start
	}
	for _, seg := range m.Segments {
		if seg.Start >= at-tolerance {
			return seg.Seq
		}
	}
	return m.Segments[len(m.Segments)-1].Seq + 1
}
