// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

package netpolicy

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// MediaReach is how far the requests of one HLS stream may go beyond the
// origin of its playlist. The zero value is the narrowest.
type MediaReach uint8

const (
	ReachOrigin MediaReach = iota // the playlist's own origin only
	ReachHosts                    // and the policy's AllowHosts
	ReachAny                      // any public host
)

const (
	mediaInFlight     = 2 // a segment and either the next one or the playlist
	mediaURLBytes     = 8 << 10
	defaultMediaTotal = 30 * time.Second
)

// mediaIdle ends a segment that has stopped making progress.
var mediaIdle = 30 * time.Second

// ErrStalled is a segment that stopped arriving or took too long in all.
var ErrStalled = errors.New("ntbrowser/netpolicy: response stopped arriving")

// HostError is a host the policy does not admit, named so that the reader can
// be told what to allow.
type HostError struct{ Host string }

func (e *HostError) Error() string {
	return fmt.Sprintf("%v: host %q is not allowlisted", ErrDenied, e.Host)
}
func (e *HostError) Unwrap() error { return ErrDenied }

// ByteRange is a part of a resource; the zero value is all of it. It is typed,
// and outside Request.Headers, so that page script has no way to set one.
type ByteRange struct{ Offset, Length int64 }

func (b ByteRange) valid() bool {
	return b == ByteRange{} || (b.Offset >= 0 && b.Length > 0 && b.Offset <= math.MaxInt64-b.Length)
}

func (b ByteRange) String() string {
	return strconv.FormatInt(b.Offset, 10) + "-" + strconv.FormatInt(b.Offset+b.Length-1, 10)
}

// check is nil when resp is exactly the part asked for. A whole file in answer
// to a range, or a part nobody asked for, would corrupt the stream.
func (b ByteRange) check(resp *http.Response) error {
	if b.Length == 0 {
		if resp.StatusCode == http.StatusPartialContent {
			return fmt.Errorf("%w: partial response to a whole request", ErrDenied)
		}
		return nil
	}
	got, _, _ := strings.Cut(resp.Header.Get("Content-Range"), "/")
	if resp.StatusCode != http.StatusPartialContent || got != "bytes "+b.String() {
		return fmt.Errorf("%w: the server did not return bytes %s", ErrDenied, b)
	}
	return nil
}

func (k Kind) media() bool { return k == KindPlaylist || k == KindSegment }

// ForMedia derives the policy of one HLS stream from the one that admitted its
// playlist. Same-origin means the playlist's origin, not the page's; script
// grants and the parent's own reach are never inherited, and the stream has
// its own two request slots.
func (f *Fetcher) ForMedia(playlist *url.URL, reach MediaReach) *Fetcher {
	if playlist == nil || (playlist.Scheme != "https" && playlist.Scheme != "http") || playlist.Host == "" || playlist.User != nil {
		return New(Policy{})
	}
	p := f.p
	own := *playlist
	p.Origin, p.NoDowngradeFrom = &own, own.Scheme
	p.AllowOrigins = nil
	p.AnyOrigin = reach == ReachAny
	if reach != ReachHosts {
		p.AllowHosts = nil
	}
	p.MaxInFlight = mediaInFlight
	return New(p)
}

// mediaBody is a segment's body: slow is fine, stopped is not.
type mediaBody struct {
	io.ReadCloser
	ctx  context.Context
	idle *time.Timer
}

func (b *mediaBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if n > 0 {
		b.idle.Reset(mediaIdle)
	}
	if err != nil && err != io.EOF && errors.Is(context.Cause(b.ctx), ErrStalled) {
		err = ErrStalled
	}
	return n, err
}

func (b *mediaBody) Close() error {
	b.idle.Stop()
	return b.ReadCloser.Close()
}
