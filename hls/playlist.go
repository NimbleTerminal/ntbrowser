// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

// Package hls plays HTTP Live Streaming (RFC 8216). It parses playlists,
// decides which segments to fetch and when, decrypts them, and writes their
// bytes in order to a stream. It opens no socket and no file: the host's Fetch
// decides what may be fetched, and a sandboxed helper decodes the bytes.
package hls

import (
	"bytes"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// MaxPlaylistBytes is the largest playlist worth fetching.
const MaxPlaylistBytes = 2 << 20

const (
	maxSegments        = 20000
	maxVariants        = 64
	maxLineBytes       = 8 << 10
	maxURLBytes        = 8 << 10
	maxURLTotal        = 16 << 20 // resolved addresses: each repeats the playlist's own
	minTarget          = time.Second
	maxTarget          = 60 * time.Second
	maxSegmentDuration = 24 * time.Hour
)

// These are shown to the reader, so they never repeat a server's text.
var (
	ErrNotHLS      = errors.New("not an HLS playlist")
	ErrProtected   = errors.New("protected stream (DRM) can't be played")
	ErrUnsupported = errors.New("this stream uses an unsupported HLS feature")
	ErrLimit       = errors.New("the playlist is over a limit")
)

func broken(what string) error { return fmt.Errorf("broken playlist: %s", what) }
func over(what string) error   { return fmt.Errorf("%w: %s", ErrLimit, what) }

// Range is part of a resource; the zero value is all of it.
type Range struct{ Offset, Length int64 }

// Key is an AES-128 key's address. Without an IV, a segment's is its sequence
// number.
type Key struct {
	URL   string
	IV    [16]byte
	HasIV bool
}

// Init is an fMP4 initialization segment.
type Init struct {
	URL   string
	Range Range
	Key   *Key // nil when clear; otherwise HasIV is set
}

// Segment is one piece of media.
type Segment struct {
	URL      string
	Range    Range
	Duration time.Duration
	Start    time.Duration // from the playlist's first segment
	Seq      uint64
	Disc     uint64 // discontinuity sequence: a new value restarts the decoder
	Gap      bool   // the server has no media here
	Key      *Key   // nil when clear
	Init     *Init  // nil for MPEG-TS
}

// Media is a media playlist: one quality's segments.
type Media struct {
	Target   time.Duration
	Segments []Segment
	Ended    bool // no segment will be added
}

// Variant is one quality in a master playlist. Width and Height are zero when
// the playlist does not say.
type Variant struct {
	URL                      string
	Bandwidth, Width, Height int
	Codecs                   string
}

// Playlist is a master playlist's variants or one media playlist.
type Playlist struct {
	Variants []Variant
	Media    *Media
}

// Parse reads a playlist fetched from base. Unknown tags are ignored, as RFC
// 8216 asks; anything that would change which bytes are played is refused when
// it cannot be followed exactly.
func Parse(body []byte, base string) (Playlist, error) {
	if len(body) > MaxPlaylistBytes {
		return Playlist{}, over("size")
	}
	from, err := url.Parse(base)
	if err != nil {
		return Playlist{}, broken("its own address")
	}
	p := parser{base: from}
	body = bytes.TrimPrefix(body, []byte("\ufeff"))
	for first := true; len(body) > 0; first = false {
		var raw []byte
		raw, body, _ = bytes.Cut(body, []byte("\n"))
		if len(raw) > maxLineBytes {
			return Playlist{}, over("line length")
		}
		line := strings.TrimSpace(string(raw))
		if first {
			if line != "#EXTM3U" {
				return Playlist{}, ErrNotHLS
			}
			continue
		}
		if err := p.line(line); err != nil {
			return Playlist{}, err
		}
	}
	return p.finish()
}

type parser struct {
	base     *url.URL
	resolved int // bytes of resolved addresses so far

	variants []Variant
	pending  *Variant // from a STREAM-INF, waiting for its address

	target        time.Duration
	segments      []Segment
	ended         bool
	seq, discBase uint64
	at            time.Duration

	// What the tags before a segment's address have said about it.
	next     Segment
	hasInf   bool
	implicit bool // a BYTERANGE without an offset: go on where the last one ended
	disc     uint64
	key      *Key
	init     *Init
}

func (p *parser) line(line string) error {
	if line == "" {
		return nil
	}
	if line[0] != '#' {
		return p.address(line)
	}
	tag, value, _ := strings.Cut(line, ":")
	var err error
	switch tag {
	case "#EXT-X-DEFINE":
		return fmt.Errorf("%w: variables", ErrUnsupported) // they change addresses
	case "#EXT-X-STREAM-INF":
		p.pending, err = parseVariant(value)
	case "#EXT-X-TARGETDURATION":
		if p.target, err = seconds(value, math.MaxInt32); err != nil {
			return broken("target duration")
		}
		if p.target < minTarget || p.target > maxTarget {
			return over("target duration")
		}
	case "#EXT-X-MEDIA-SEQUENCE":
		p.seq, err = sequence(value)
	case "#EXT-X-DISCONTINUITY-SEQUENCE":
		p.discBase, err = sequence(value)
	case "#EXT-X-DISCONTINUITY":
		p.disc++
	case "#EXT-X-PLAYLIST-TYPE":
		p.ended = p.ended || value == "VOD"
	case "#EXT-X-ENDLIST":
		p.ended = true
	case "#EXT-X-GAP":
		p.next.Gap = true
	case "#EXTINF":
		length, _, _ := strings.Cut(value, ",")
		if p.next.Duration, err = seconds(length, int64(maxSegmentDuration/time.Second)); err != nil {
			return broken("segment duration")
		}
		p.hasInf = true
	case "#EXT-X-BYTERANGE":
		p.next.Range, p.implicit, err = byteRange(value)
	case "#EXT-X-KEY":
		p.key, err = p.parseKey(value)
	case "#EXT-X-MAP":
		p.init, err = p.parseInit(value)
	}
	return err
}

// address handles a line that is not a tag: a variant's or a segment's.
func (p *parser) address(line string) error {
	if p.pending != nil {
		if len(p.variants) == maxVariants {
			return over("number of qualities")
		}
		v := *p.pending
		p.pending = nil
		var err error
		v.URL, err = p.resolve(line)
		p.variants = append(p.variants, v)
		return err
	}
	if !p.hasInf {
		return nil // not a segment: every one has an EXTINF
	}
	if len(p.segments) == maxSegments {
		return over("number of segments")
	}
	s := p.next
	var err error
	if s.URL, err = p.resolve(line); err != nil {
		return err
	}
	if p.implicit {
		if len(p.segments) == 0 {
			return broken("byte range")
		}
		last := p.segments[len(p.segments)-1]
		if last.Range == (Range{}) || last.URL != s.URL || last.Range.Offset+last.Range.Length > math.MaxInt64-s.Range.Length {
			return broken("byte range")
		}
		s.Range.Offset = last.Range.Offset + last.Range.Length
	}
	s.Start, s.Disc, s.Key, s.Init = p.at, p.disc, p.key, p.init
	p.at += s.Duration
	p.segments = append(p.segments, s)
	p.next, p.hasInf, p.implicit = Segment{}, false, false
	return nil
}

func (p *parser) finish() (Playlist, error) {
	if (len(p.variants) == 0) == (p.target == 0) {
		return Playlist{}, ErrNotHLS // neither kind, or both
	}
	if p.target == 0 {
		return Playlist{Variants: p.variants}, nil
	}
	for i := range p.segments { // these two may stand anywhere before the end
		p.segments[i].Seq = p.seq + uint64(i)
		p.segments[i].Disc += p.discBase
	}
	return Playlist{Media: &Media{Target: p.target, Segments: p.segments, Ended: p.ended}}, nil
}

func (p *parser) resolve(ref string) (string, error) {
	u, err := url.Parse(ref)
	if err != nil {
		u, err = url.Parse("./" + ref) // a colon in the first part, as in 18:00:00.ts
	}
	if err != nil {
		return "", broken("address")
	}
	abs := p.base.ResolveReference(u).String()
	p.resolved += len(abs)
	if len(abs) > maxURLBytes || p.resolved > maxURLTotal {
		return "", over("address length")
	}
	return abs, nil
}

func parseVariant(list string) (*Variant, error) {
	a, err := attributes(list)
	if err != nil {
		return nil, err
	}
	v := &Variant{Codecs: a["CODECS"]}
	if v.Bandwidth, err = strconv.Atoi(a["BANDWIDTH"]); err != nil || v.Bandwidth < 0 {
		return nil, broken("bandwidth")
	}
	if r, ok := a["RESOLUTION"]; ok {
		w, h, _ := strings.Cut(r, "x")
		var errW, errH error
		v.Width, errW = strconv.Atoi(w)
		v.Height, errH = strconv.Atoi(h)
		if errW != nil || errH != nil || v.Width < 0 || v.Height < 0 {
			return nil, broken("resolution")
		}
	}
	return v, nil
}

func (p *parser) parseKey(list string) (*Key, error) {
	a, err := attributes(list)
	if err != nil {
		return nil, err
	}
	switch a["METHOD"] {
	case "NONE":
		return nil, nil
	case "":
		return nil, broken("encryption method")
	case "AES-128":
	default:
		return nil, ErrProtected
	}
	if f, ok := a["KEYFORMAT"]; ok && f != "identity" {
		return nil, ErrProtected
	}
	if a["URI"] == "" {
		return nil, broken("key address")
	}
	k := &Key{}
	if k.URL, err = p.resolve(a["URI"]); err != nil {
		return nil, err
	}
	if !strings.HasPrefix(k.URL, "http") { // a data: address is the key itself, and requests are logged
		return nil, fmt.Errorf("%w: a key that is not on a server", ErrUnsupported)
	}
	if iv, ok := a["IV"]; ok {
		digits, found := strings.CutPrefix(strings.ToLower(iv), "0x")
		if len(digits) > 32 {
			return nil, broken("initialization vector")
		}
		raw, err := hex.DecodeString(strings.Repeat("0", 32-len(digits)) + digits)
		if err != nil || !found || digits == "" {
			return nil, broken("initialization vector")
		}
		k.IV, k.HasIV = [16]byte(raw), true
	}
	return k, nil
}

func (p *parser) parseInit(list string) (*Init, error) {
	a, err := attributes(list)
	if err != nil {
		return nil, err
	}
	if a["URI"] == "" {
		return nil, broken("init segment address")
	}
	if p.key != nil && !p.key.HasIV {
		return nil, broken("encrypted init segment without an initialization vector")
	}
	i := &Init{Key: p.key}
	if r, ok := a["BYTERANGE"]; ok {
		if i.Range, _, err = byteRange(r); err != nil {
			return nil, err
		}
	}
	i.URL, err = p.resolve(a["URI"])
	return i, err
}

// attributes reads NAME=value pairs; a quoted value may contain commas.
func attributes(list string) (map[string]string, error) {
	out := map[string]string{}
	for list = strings.TrimSpace(list); list != ""; {
		name, rest, found := strings.Cut(list, "=")
		if name = strings.TrimSpace(name); !found || name == "" {
			return nil, broken("attribute")
		}
		var value string
		if quoted, ok := strings.CutPrefix(rest, `"`); ok {
			if value, rest, ok = strings.Cut(quoted, `"`); !ok {
				return nil, broken("attribute")
			}
			_, rest, _ = strings.Cut(rest, ",")
		} else {
			value, rest, _ = strings.Cut(rest, ",")
			value = strings.TrimSpace(value)
		}
		out[name] = value
		list = strings.TrimSpace(rest)
	}
	return out, nil
}

// seconds reads a decimal number of seconds: digits and one point, so no sign,
// exponent, NaN or infinity.
func seconds(s string, limit int64) (time.Duration, error) {
	whole, frac, _ := strings.Cut(strings.TrimSpace(s), ".")
	if whole+frac == "" || strings.Trim(whole+frac, "0123456789") != "" {
		return 0, broken("number")
	}
	n, err := strconv.ParseInt("0"+whole, 10, 64)
	if err != nil || n > limit {
		return 0, broken("number")
	}
	ns, _ := strconv.ParseInt((frac + "000000000")[:9], 10, 64)
	return time.Duration(n)*time.Second + time.Duration(ns), nil
}

// sequence leaves room to count on from any number it accepts.
func sequence(s string) (uint64, error) {
	n, err := strconv.ParseUint(strings.TrimSpace(s), 10, 63)
	if err != nil {
		return 0, broken("sequence number")
	}
	return n, nil
}

// byteRange reads length[@offset]; implicit says there was no offset.
func byteRange(s string) (r Range, implicit bool, err error) {
	length, offset, found := strings.Cut(strings.TrimSpace(s), "@")
	r.Length, err = strconv.ParseInt(length, 10, 64)
	if err == nil && found {
		r.Offset, err = strconv.ParseInt(offset, 10, 64)
	}
	if err != nil || r.Length <= 0 || r.Offset < 0 || r.Offset > math.MaxInt64-r.Length {
		return Range{}, false, broken("byte range")
	}
	return r, !found, nil
}
