// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

// Package hlstest is an HLS origin for tests: a playlist that grows and drops
// old segments as time passes. It reads the time from package time, so it also
// runs in a testing/synctest bubble.
package hlstest

import (
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Variant is one quality. A Server with none serves a media playlist at once.
type Variant struct {
	Name                     string
	Bandwidth, Width, Height int
	Codecs                   string
}

// Server serves /live.m3u8, /v/NAME.m3u8 and /s/NAME/SEQ.ts.
type Server struct {
	Target time.Duration // declared target duration
	Length time.Duration // of each segment
	Window int           // segments listed; 0 lists all of them
	Count  int           // segments in all; 0 goes on for ever
	Discs  bool          // raise the discontinuity sequence, as RFC 8216 asks; many servers do not
	Live   bool          // segments appear as time passes; otherwise all are there

	Variants []Variant
	Head     string                                        // extra tags for every media playlist
	Tags     func(variant string, seq uint64) string       // extra tags before a segment
	Address  func(variant string, seq uint64) string       // in place of /s/NAME/SEQ.ts
	Media    func(variant string, seq uint64) []byte       // a segment's bytes
	Answer   func(http.ResponseWriter, *http.Request) bool // true: it answered in place of the server

	mu       sync.Mutex
	began    time.Time
	jumped   time.Duration
	base     uint64
	requests []Request
}

// Request is one request the server received.
type Request struct {
	Path string
	At   time.Time
}

// Jump moves the server's clock ahead of everyone else's, as when the machine
// that plays the stream was asleep.
func (s *Server) Jump(d time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.jumped += d
}

// Restart makes sequence numbers begin again, as when an encoder restarts.
func (s *Server) Restart() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.base = s.made() - uint64(s.Window)
}

// Requests returns every request whose path starts with prefix.
func (s *Server) Requests(prefix string) []Request {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []Request
	for _, r := range s.requests {
		if strings.HasPrefix(r.Path, prefix) {
			out = append(out, r)
		}
	}
	return out
}

// Listed returns the first sequence number in the playlist now, and the one
// after the last.
func (s *Server) Listed() (first, end uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.listed()
}

// made is how many segments exist, counted from the server's start. The caller
// holds mu.
func (s *Server) made() uint64 {
	if s.began.IsZero() {
		s.began = time.Now()
	}
	n := s.Count
	if s.Live {
		if n = s.Window + int((time.Since(s.began)+s.jumped)/s.Length); s.Count > 0 {
			n = min(n, s.Count)
		}
	}
	return uint64(n)
}

func (s *Server) listed() (first, end uint64) {
	end = s.made() - s.base
	if n := uint64(s.Window); n > 0 && end > n {
		first = end - n
	}
	return first, end
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	s.requests = append(s.requests, Request{r.URL.Path, time.Now()})
	first, end := s.listed()
	s.mu.Unlock()
	if s.Answer != nil && s.Answer(w, r) {
		return
	}
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	switch {
	case r.URL.Path == "/live.m3u8" && len(s.Variants) > 0:
		w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
		fmt.Fprint(w, "#EXTM3U\n")
		for _, v := range s.Variants {
			fmt.Fprintf(w, "#EXT-X-STREAM-INF:BANDWIDTH=%d", v.Bandwidth)
			if v.Height > 0 {
				fmt.Fprintf(w, ",RESOLUTION=%dx%d", v.Width, v.Height)
			}
			if v.Codecs != "" {
				fmt.Fprintf(w, ",CODECS=%q", v.Codecs)
			}
			fmt.Fprintf(w, "\n/v/%s.m3u8\n", v.Name)
		}
	case r.URL.Path == "/live.m3u8":
		s.playlist(w, "only", first, end)
	case len(parts) == 2 && parts[0] == "v":
		s.playlist(w, strings.TrimSuffix(parts[1], ".m3u8"), first, end)
	case len(parts) == 3 && parts[0] == "s":
		seq, err := strconv.ParseUint(strings.TrimSuffix(parts[2], ".ts"), 10, 64)
		if err != nil || seq >= end || seq+uint64(s.Window) < first { // kept for one more window, as RFC 8216 asks
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "video/mp2t")
		_, _ = w.Write(s.Media(parts[1], seq))
	default:
		http.NotFound(w, r)
	}
}

func (s *Server) playlist(w http.ResponseWriter, variant string, first, end uint64) {
	if len(s.Variants) > 0 && !slices.ContainsFunc(s.Variants, func(v Variant) bool { return v.Name == variant }) {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
	fmt.Fprintf(w, "#EXTM3U\n#EXT-X-TARGETDURATION:%g\n#EXT-X-MEDIA-SEQUENCE:%d\n%s", s.Target.Seconds(), first, s.Head)
	if s.Discs {
		n := 0
		for seq := range first {
			n += strings.Count(s.Tags(variant, seq), "#EXT-X-DISCONTINUITY\n")
		}
		fmt.Fprintf(w, "#EXT-X-DISCONTINUITY-SEQUENCE:%d\n", n)
	}
	for seq := first; seq < end; seq++ {
		if s.Tags != nil {
			fmt.Fprint(w, s.Tags(variant, seq))
		}
		address := fmt.Sprintf("/s/%s/%d.ts", variant, seq)
		if s.Address != nil {
			address = s.Address(variant, seq)
		}
		fmt.Fprintf(w, "#EXTINF:%g,\n%s\n", s.Length.Seconds(), address)
	}
	if s.Count > 0 && end == uint64(s.Count) {
		fmt.Fprint(w, "#EXT-X-ENDLIST\n")
	}
}
