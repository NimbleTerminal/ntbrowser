// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

package netpolicy

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"nimbleterminal.dev/ntbrowser/cookies"
)

func mediaURL(t *testing.T, raw string) *url.URL {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	return u
}

// A playlist's reach follows the navigate gate, never the navigation that
// opened it: here the parent may go anywhere.
func TestMediaReach(t *testing.T) {
	page := mediaURL(t, "https://page.test/watch")
	parent := New(Policy{Origin: page, AnyOrigin: true, AllowHosts: []string{"cdn.test"}, AllowOrigins: []string{"https://script.test"}})
	list := mediaURL(t, "https://live.test/a/master.m3u8")
	for _, c := range []struct {
		reach MediaReach
		url   string
		ok    bool
	}{
		{ReachOrigin, "https://live.test/a/1.ts", true},
		{ReachOrigin, "https://cdn.test/1.ts", false},
		{ReachOrigin, "https://page.test/1.ts", false},
		{ReachHosts, "https://live.test/a/1.ts", true},
		{ReachHosts, "https://cdn.test/1.ts", true},
		{ReachHosts, "https://other.test/1.ts", false},
		{ReachHosts, "https://script.test/1.ts", false},
		{ReachAny, "https://other.test/1.ts", true},
		{ReachAny, "http://live.test/a/1.ts", false}, // mixed content
		{ReachAny, "https://127.0.0.1/1.ts", false},
		{ReachAny, "https://localhost/1.ts", false},
		{ReachAny, "https://user:pw@live.test/1.ts", false},
		{ReachAny, "file:///etc/passwd", false},
	} {
		if err := parent.ForMedia(list, c.reach).Allowed(mediaURL(t, c.url)); (err == nil) != c.ok {
			t.Errorf("reach %d, %s: %v", c.reach, c.url, err)
		}
	}
	for _, bad := range []*url.URL{nil, mediaURL(t, "file:///a.m3u8"), mediaURL(t, "https://u:p@live.test/a.m3u8"), mediaURL(t, "https:///a.m3u8")} {
		if err := parent.ForMedia(bad, ReachAny).Allowed(mediaURL(t, "https://live.test/1.ts")); err == nil {
			t.Errorf("a playlist at %v opened the network", bad)
		}
	}
	if err := New(Policy{}).ForMedia(list, ReachOrigin).Allowed(mediaURL(t, "https://other.test/")); err == nil {
		t.Error("reach grew")
	}
}

func TestRefusedHostIsNamed(t *testing.T) {
	f := New(Policy{Origin: mediaURL(t, "https://live.test/")})
	_, err := f.Do(context.Background(), Request{URL: "https://cdn.test:8443/1.ts", Kind: KindSegment})
	var refused *HostError
	if !errors.As(err, &refused) || refused.Host != "cdn.test" || !errors.Is(err, ErrDenied) {
		t.Fatalf("%v", err)
	}
	if err.Error() != `ntbrowser/netpolicy: request denied by policy: host "cdn.test" is not allowlisted` {
		t.Fatalf("message changed: %v", err)
	}
}

func TestMediaRedirectsReenterPolicy(t *testing.T) {
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { t.Error("the refused host was reached") }))
	defer other.Close()
	f, base := openFetcher(t, func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, other.URL+"/1.ts", http.StatusFound) }, Policy{})
	_, err := f.ForMedia(mediaURL(t, base+"/a.m3u8"), ReachOrigin).Do(context.Background(), Request{URL: base + "/1.ts", Kind: KindSegment})
	if !errors.Is(err, ErrDenied) {
		t.Fatalf("%v", err)
	}

	secure := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, other.URL+"/1.ts", http.StatusFound) }))
	defer secure.Close()
	d := f.ForMedia(mediaURL(t, secure.URL+"/a.m3u8"), ReachAny)
	d.client.Transport = secure.Client().Transport // trusts the test certificate
	_, err = d.Do(context.Background(), Request{URL: secure.URL + "/1.ts", Kind: KindSegment})
	if !errors.Is(err, ErrDenied) || !strings.Contains(err.Error(), "mixed content") {
		t.Fatalf("https to http by redirect: %v", err)
	}
}

func TestMediaResponses(t *testing.T) {
	f, base := openFetcher(t, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		w.Header().Set("Content-Type", q.Get("type"))
		if q.Get("type") == "" {
			w.Header()["Content-Type"] = nil
		}
		var status int
		fmt.Sscan(q.Get("status"), &status)
		w.WriteHeader(status)
		io.WriteString(w, "body")
	}, Policy{})
	m := f.ForMedia(mediaURL(t, base+"/a.m3u8"), ReachOrigin)
	for _, c := range []struct {
		kind   Kind
		typ    string
		status int
		ok     bool
	}{
		{KindSegment, "video/mp2t", 200, true},
		{KindSegment, "application/octet-stream", 200, true},
		{KindSegment, "text/plain", 200, true}, // servers label segments badly
		{KindSegment, "", 200, true},
		{KindSegment, "not a type;;;", 200, true},
		{KindSegment, "text/html; charset=utf-8", 200, false}, // an error or login page
		{KindSegment, "TEXT/HTML", 200, false},
		{KindSegment, "video/mp2t", 403, false},
		{KindSegment, "video/mp2t", 206, false}, // part of something, unasked
		{KindPlaylist, "application/vnd.apple.mpegurl", 200, true},
		{KindPlaylist, "audio/mpegurl", 200, true},
		{KindPlaylist, "text/plain", 200, true},
		{KindPlaylist, "text/html", 200, false},
		{KindPlaylist, "application/vnd.apple.mpegurl", 404, false},
	} {
		q := url.Values{"type": {c.typ}, "status": {fmt.Sprint(c.status)}}
		got, err := m.Do(context.Background(), Request{URL: base + "/x?" + q.Encode(), Kind: c.kind})
		if (err == nil) != c.ok || (c.ok && got.Body != "body") {
			t.Errorf("kind %d, %q, %d: %q, %v", c.kind, c.typ, c.status, got.Body, err)
		}
		if err != nil && !errors.Is(err, ErrDenied) {
			t.Errorf("kind %d, %q, %d: %v is not ErrDenied", c.kind, c.typ, c.status, err)
		}
	}
}

func TestMediaRange(t *testing.T) {
	const file = "0123456789"
	var asked atomic.Value
	f, base := openFetcher(t, func(w http.ResponseWriter, r *http.Request) {
		asked.Store(r.Header.Get("Range"))
		w.Header().Set("Content-Type", "video/mp4")
		q := r.URL.Query()
		if v := q.Get("range"); v != "" {
			w.Header().Set("Content-Range", v)
		}
		if q.Get("status") != "200" {
			w.WriteHeader(http.StatusPartialContent)
		}
		io.WriteString(w, q.Get("body"))
	}, Policy{})
	m := f.ForMedia(mediaURL(t, base+"/a.m3u8"), ReachOrigin)
	for _, c := range []struct {
		name, contentRange, body, status string
		ok                               bool
	}{
		{"exact", "bytes 2-5/10", file[2:6], "206", true},
		{"unknown total", "bytes 2-5/*", file[2:6], "206", true},
		{"whole file", "", file, "200", false},
		{"no header", "", file[2:6], "206", false},
		{"right header, wrong status", "bytes 2-5/10", file[2:6], "200", false},
		{"other start", "bytes 1-4/10", file[1:5], "206", false},
		{"other end", "bytes 2-6/10", file[2:7], "206", false},
		{"other unit", "items 2-5/10", file[2:6], "206", false},
		{"short body", "bytes 2-5/10", file[2:5], "206", false},
		{"long body", "bytes 2-5/10", file[2:8], "206", false},
		{"nonsense", "bytes two-five", file[2:6], "206", false},
	} {
		q := url.Values{"range": {c.contentRange}, "body": {c.body}, "status": {c.status}}
		got, err := m.Do(context.Background(), Request{URL: base + "/x?" + q.Encode(), Kind: KindSegment, Range: ByteRange{Offset: 2, Length: 4}})
		if asked.Load() != "bytes=2-5" {
			t.Fatalf("%s: asked for %q", c.name, asked.Load())
		}
		if (err == nil) != c.ok || (c.ok && got.Body != file[2:6]) {
			t.Errorf("%s: %q, %v", c.name, got.Body, err)
		}
	}
	for _, r := range []ByteRange{{Offset: -1, Length: 4}, {Offset: 2, Length: -4}, {Offset: 5}, {Offset: 1<<63 - 1, Length: 4}} {
		asked.Store("not sent")
		if _, err := m.Do(context.Background(), Request{URL: base + "/x", Kind: KindSegment, Range: r}); !errors.Is(err, ErrDenied) || asked.Load() != "not sent" {
			t.Errorf("range %+v: %v, asked for %q", r, err, asked.Load())
		}
	}
	// A page has no typed range, and its header is still dropped.
	for _, k := range []Kind{KindDocument, KindNavigate, KindPlaylist, KindSegment} {
		asked.Store("not sent")
		f.Do(context.Background(), Request{URL: base + "/x", Kind: k, Headers: map[string]string{"Range": "bytes=0-1", "range": "bytes=0-1"}})
		if got := asked.Load(); got != "" {
			t.Errorf("kind %d sent the header Range %q", k, got)
		}
		if k == KindSegment {
			continue
		}
		asked.Store("not sent")
		if _, err := f.Do(context.Background(), Request{URL: base + "/x", Kind: k, Range: ByteRange{Offset: 2, Length: 4}}); !errors.Is(err, ErrDenied) || asked.Load() != "not sent" {
			t.Errorf("kind %d took a range: %v", k, err)
		}
	}
}

func TestLongURLsOnlyForMedia(t *testing.T) {
	f, base := openFetcher(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
	}, Policy{})
	long := base + "/x?sig=" + strings.Repeat("a", 8000-len(base)-7)
	for k, ok := range map[Kind]bool{KindSegment: true, KindPlaylist: true, KindDocument: false, KindNavigate: false, KindImage: false} {
		if _, err := f.Do(context.Background(), Request{URL: long, Kind: k}); (err == nil) != ok {
			t.Errorf("kind %d with an %d byte URL: %v", k, len(long), err)
		}
	}
	if _, err := f.Do(context.Background(), Request{URL: long + strings.Repeat("a", 193), Kind: KindSegment}); !errors.Is(err, ErrDenied) {
		t.Errorf("8,193 bytes: %v", err)
	}
	if _, err := f.Resolve(long); !errors.Is(err, ErrDenied) {
		t.Errorf("Resolve: %v", err)
	}
}

func TestMediaBodyLimit(t *testing.T) {
	f, base := openFetcher(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		io.WriteString(w, strings.Repeat("x", 100))
	}, Policy{MaxBody: 50})
	for _, c := range []struct {
		kind  Kind
		limit int64
		ok    bool
	}{
		{KindSegment, 100, true}, {KindSegment, 99, false}, {KindSegment, 0, false},
		{KindPlaylist, 100, true}, {KindPlaylist, 99, false},
		{KindDocument, 100, false}, // a page cannot raise its own limit
	} {
		_, err := f.Do(context.Background(), Request{URL: base + "/x", Kind: c.kind, BodyLimit: c.limit})
		if (err == nil) != c.ok || (err != nil && !errors.Is(err, ErrTooLarge)) {
			t.Errorf("kind %d limit %d: %v", c.kind, c.limit, err)
		}
	}
}

// drip answers at once, then sends n bytes with a pause before each.
func drip(n int, pause time.Duration) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		w.WriteHeader(200)
		w.(http.Flusher).Flush()
		for range n {
			select {
			case <-time.After(pause):
			case <-r.Context().Done():
				return
			}
			io.WriteString(w, "x")
			w.(http.Flusher).Flush()
		}
	}
}

func TestSegmentTimeouts(t *testing.T) {
	old := mediaIdle
	mediaIdle = 150 * time.Millisecond
	defer func() { mediaIdle = old }()

	// Slow but steady, well past the timeout that covers other requests.
	f, base := openFetcher(t, drip(20, 20*time.Millisecond), Policy{Timeout: 100 * time.Millisecond})
	if got, err := f.Do(context.Background(), Request{URL: base + "/x", Kind: KindSegment}); err != nil || len(got.Body) != 20 {
		t.Errorf("a slow segment: %d bytes, %v", len(got.Body), err)
	}
	if _, err := f.Do(context.Background(), Request{URL: base + "/x", Kind: KindPlaylist}); err == nil {
		t.Error("a playlist escaped the whole-request timeout")
	}
	if _, err := f.Do(context.Background(), Request{URL: base + "/x", Kind: KindSegment, Total: 200 * time.Millisecond}); !errors.Is(err, ErrStalled) {
		t.Errorf("over its total time: %v", err)
	}

	f, base = openFetcher(t, drip(2, 2*time.Second), Policy{Timeout: 5 * time.Second})
	begin := time.Now()
	if _, err := f.Do(context.Background(), Request{URL: base + "/x", Kind: KindSegment, Total: time.Minute}); !errors.Is(err, ErrStalled) {
		t.Errorf("no progress: %v", err)
	}
	if took := time.Since(begin); took > time.Second {
		t.Errorf("gave up after %v", took)
	}

	// Headers that never come stay under the ordinary timeout.
	f, base = openFetcher(t, func(w http.ResponseWriter, r *http.Request) { <-r.Context().Done() }, Policy{Timeout: 50 * time.Millisecond})
	if _, err := f.Do(context.Background(), Request{URL: base + "/x", Kind: KindSegment, Total: time.Minute}); err == nil {
		t.Error("a request without a response succeeded")
	}

	// A caller that gives up is not a stall.
	f, base = openFetcher(t, drip(2, 2*time.Second), Policy{})
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	if _, err := f.Do(ctx, Request{URL: base + "/x", Kind: KindSegment}); err == nil || errors.Is(err, ErrStalled) {
		t.Errorf("cancelled: %v", err)
	}
}

// A stream has two slots of its own, and a request waits for one: a stream
// that drops a segment because the page was loading images would stutter.
func TestMediaSlots(t *testing.T) {
	entered, release := make(chan string, 8), make(chan struct{})
	f, base := openFetcher(t, func(w http.ResponseWriter, r *http.Request) {
		entered <- r.URL.Path
		<-release
		w.Header().Set("Content-Type", "text/plain")
	}, Policy{MaxInFlight: 1})
	m := f.ForMedia(mediaURL(t, base+"/a.m3u8"), ReachOrigin)
	results := make(chan error, 8)
	do := func(f *Fetcher, path string, k Kind) {
		go func() { _, err := f.Do(context.Background(), Request{URL: base + path, Kind: k}); results <- err }()
	}
	do(f, "/page", KindDocument)
	<-entered
	do(m, "/1", KindSegment)
	do(m, "/2", KindPlaylist)
	<-entered
	<-entered
	do(m, "/3", KindSegment)
	select {
	case p := <-entered:
		t.Fatalf("%s is a third request at once", p)
	case err := <-results:
		t.Fatalf("a request failed instead of waiting: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, err := m.Do(ctx, Request{URL: base + "/4", Kind: KindSegment}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("waiting ignored its context: %v", err)
	}
	close(release)
	for range 4 {
		if err := <-results; err != nil {
			t.Error(err)
		}
	}
}

func TestMediaCookies(t *testing.T) {
	echo := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		w.Header().Set("Set-Cookie", "from=server; Path=/")
		io.WriteString(w, r.Header.Get("Cookie"))
	}
	own, other := httptest.NewServer(http.HandlerFunc(echo)), httptest.NewServer(http.HandlerFunc(echo))
	defer own.Close()
	defer other.Close()
	store := cookies.New()
	store.SetDocument(own.URL, "a=own; Path=/")
	otherURL := strings.Replace(other.URL, "127.0.0.1", "localhost", 1) // cookies ignore ports
	store.SetDocument(otherURL, "a=other; Path=/")
	page := mediaURL(t, otherURL+"/watch")
	m := New(Policy{Origin: page, AllowPrivate: true, Cookies: store}).ForMedia(mediaURL(t, own.URL+"/a.m3u8"), ReachAny)
	for target, want := range map[string]string{own.URL: "a=own", otherURL: ""} {
		got, err := m.Do(context.Background(), Request{URL: target + "/1.ts", Kind: KindSegment})
		if err != nil || got.Body != want {
			t.Errorf("%s was sent %q, want %q (%v)", target, got.Body, want, err)
		}
	}
	if got := store.Document(otherURL); got != "a=other" {
		t.Errorf("a cross-origin segment set a cookie: %q", got)
	}
}

func TestBytes(t *testing.T) {
	body := strings.Repeat("0123456789", 100)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/hop":
			http.Redirect(w, r, "/s.ts", http.StatusFound)
		case "/chunked":
			io.WriteString(w, body[:500])
			w.(http.Flusher).Flush()
			io.WriteString(w, body[500:])
		default:
			http.ServeContent(w, r, "s.ts", time.Time{}, strings.NewReader(body))
		}
	}))
	defer srv.Close()
	u, _ := url.Parse(srv.URL + "/live.m3u8")
	f := New(Policy{AllowPrivate: true}).ForMedia(u, ReachOrigin)
	for _, c := range []struct {
		r    Request
		want string
		err  error
	}{
		{Request{URL: "/s.ts"}, body, nil},
		{Request{URL: "/hop"}, body, nil},
		{Request{URL: "/chunked"}, body, nil},
		{Request{URL: "/s.ts", Range: ByteRange{10, 5}}, "01234", nil},
		{Request{URL: "/s.ts", BodyLimit: 1000}, body, nil},
		{Request{URL: "/s.ts", BodyLimit: 999}, "", ErrTooLarge},
		{Request{URL: "/chunked", BodyLimit: 999}, "", ErrTooLarge},
	} {
		c.r.Kind = KindSegment
		got, from, err := f.Bytes(t.Context(), c.r)
		if string(got) != c.want || !errors.Is(err, c.err) {
			t.Errorf("%+v: %d bytes, %v", c.r, len(got), err)
		}
		if err == nil && from != srv.URL+strings.Replace(c.r.URL, "/hop", "/s.ts", 1) {
			t.Errorf("%+v: from %s", c.r, from)
		}
	}
	// A length that is announced costs one buffer, not a growing series of them.
	body = strings.Repeat("x", 8<<20)
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	if _, _, err := f.Bytes(t.Context(), Request{URL: "/s.ts", Kind: KindSegment, BodyLimit: 16 << 20}); err != nil {
		t.Fatal(err)
	}
	runtime.ReadMemStats(&after)
	if n := after.TotalAlloc - before.TotalAlloc; n > 10<<20 {
		t.Errorf("%d MiB allocated for 8", n>>20)
	}
}
