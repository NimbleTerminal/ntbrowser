// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

// Package netpolicy is the only place in ntbrowser that opens sockets on behalf
// of a page. JavaScript never sees it: jsvm hands it a Request through the
// loop and gets back a Response struct, both plain data. Everything a browser
// would call CORS, mixed-content, SSRF or cookie policy lives here.
package netpolicy

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"nimbleterminal.dev/ntbrowser/cookies"
	"nimbleterminal.dev/ntbrowser/diagnostics"
	"nimbleterminal.dev/ntbrowser/origin"
	"strings"
	"sync"
	"time"
)

// Policy is fixed per page load. The zero value denies everything, so a
// misconfigured host fails closed.
type Policy struct {
	// Pool is the connection pool the fetcher dials through; the host shares
	// one per session. nil gives the fetcher (and everything derived from it)
	// a pool of its own. A pool confers no authority: see Pool.
	Pool    *Pool
	Cookies *cookies.Store
	// Trace is a host-only observer, installed only when diagnostics is enabled.
	Trace *diagnostics.Recorder
	// Origin is the page's own URL. Same-origin requests are allowed when it
	// is set; relative URLs resolve against it.
	Origin *url.URL
	// OpaqueOrigin marks a sandboxed frame: Origin is only its address, and it
	// may read nothing that isn't shared with every site.
	OpaqueOrigin bool
	// AllowHosts lists additional hostnames. A leading dot allows subdomains.
	AllowOrigins []string // exact script-only origins in derived policies
	AllowHosts   []string
	// AllowPrivate permits loopback/RFC1918 targets (development only).
	AllowPrivate bool
	// AnyOrigin admits every http(s) host: the policy for top-level
	// navigation under -nav free/confirm (decision 11), never for a page's
	// fetch(); the subresource fetcher may carry it under subres.ModeAny.
	// Scheme, credentials, local names, literal and resolved addresses
	// (isForbiddenIP), cookies, redirects and body caps are enforced
	// exactly as without it.
	AnyOrigin bool
	// NoDowngradeFrom is the page's scheme. "https" refuses http: targets,
	// redirects included (no mixed content, subresources decision 14);
	// "" or "http" refuse nothing.
	NoDowngradeFrom string
	MaxBody         int64         // response bytes (default 2 MiB)
	MaxImageBody    int64         // response bytes for KindImage requests (0: MaxBody)
	Timeout         time.Duration // whole request (default 10s)
	MaxInFlight     int           // concurrent requests per page (default 4)
	MaxRedirects    int           // default 3
}

// Kind says what a request is for. It selects the Accept header, the
// admitted content types and, for everything but a document, a 2xx status
// gate. The zero value is KindDocument, so a page's fetch() is unchanged.
type Kind int

const (
	KindDocument   Kind = iota // fetch() and top-level navigation: today's behaviour
	KindStyle                  // a stylesheet: text/css (or octet-stream with a .css path), 2xx only
	KindImage                  // an image: png, jpeg, gif, webp or svg+xml, 2xx only
	KindNavigate               // top-level navigation: any content type; the caller classifies (content.Classify)
	KindScript                 // classic JavaScript, strict MIME and 2xx status
	KindFrame                  // embedded HTML document, strict MIME and 2xx status
	KindPlaylist               // an HLS playlist: anything but HTML, 2xx only
	KindSegment                // HLS media, init segment or key: anything but HTML, 2xx only
	KindJSONModule             // a module imported with type "json": a JSON MIME type and 2xx status
)

type Request struct {
	OmitCookies bool
	Method      string
	URL         string
	Headers     map[string]string // filtered against requestHeaderAllow
	Body        string
	Kind        Kind

	// The rest is for KindPlaylist and KindSegment only.
	Range     ByteRange     // KindSegment: the part to fetch; Do returns exactly that or fails
	BodyLimit int64         // response bytes (0: MaxBody)
	Total     time.Duration // KindSegment: the whole request, in place of Timeout (0: 30 s)
}

type Response struct {
	Status     int
	StatusText string
	URL        string // final URL after vetted redirects
	Headers    map[string]string
	Body       string
	// Muted marks another site's script that the page may run but not read:
	// its errors must not tell the page what it holds. Set by Script.
	Muted bool

	sharedWithAll bool // Access-Control-Allow-Origin: *
}

var (
	ErrDenied   = errors.New("ntbrowser/netpolicy: request denied by policy")
	ErrTooLarge = errors.New("ntbrowser/netpolicy: response too large")
	ErrBusy     = errors.New("ntbrowser/netpolicy: too many requests in flight")
)

var requestHeaderAllow = map[string]bool{"accept": true, "accept-language": true, "content-type": true}
var responseHeaderAllow = []string{"Content-Type", "Content-Length", "Last-Modified", "Etag", "Cache-Control", "X-Frame-Options", "Content-Security-Policy"}

type Fetcher struct {
	p      Policy
	client *http.Client
	sem    chan struct{}
}

func New(p Policy) *Fetcher {
	if p.MaxBody <= 0 {
		p.MaxBody = 2 << 20
	}
	if p.Timeout <= 0 {
		p.Timeout = 10 * time.Second
	}
	if p.MaxInFlight <= 0 {
		p.MaxInFlight = 4
	}
	if p.MaxRedirects <= 0 {
		p.MaxRedirects = 3
	}
	if p.Pool == nil {
		p.Pool = NewPool()
	}
	f := &Fetcher{p: p, sem: make(chan struct{}, p.MaxInFlight)}
	transport := p.Pool.transport(p.AllowPrivate)
	f.client = &http.Client{
		Transport: cookies.Transport{Base: transport, Store: p.Cookies, Origin: p.Origin, Omit: func(r *http.Request) bool {
			v, _ := r.Context().Value(cookieKindKey{}).(cookieRequestContext)
			return v.omit
		}, Navigation: func(r *http.Request) bool {
			v, _ := r.Context().Value(cookieKindKey{}).(cookieRequestContext)
			return v.kind == KindNavigate
		}},
		Jar: nil, // the bounded transport store owns cookie admission
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			f.p.Trace.Record("redirect", map[string]any{"url": req.URL.String(), "from": via[len(via)-1].URL.String()})
			if len(via) >= f.p.MaxRedirects {
				return fmt.Errorf("%w: too many redirects", ErrDenied)
			}
			if state, ok := req.Context().Value(scriptIntegrityKey{}).(*scriptIntegrityContext); ok {
				previous := via[len(via)-1].URL
				if !origin.Same(previous, req.URL) {
					return fmt.Errorf("%w: cross-origin redirects of CORS requests unsupported", ErrDenied)
				}
				if req.Response != nil {
					if err := state.checkResponse(previous, req.Response.Header); err != nil {
						return err
					}
				}
			}
			return f.Allowed(req.URL) // every hop re-enters policy
		},
	}
	return f
}

// Allowed is the single admission rule, shared by fetch() and navigation.
func (f *Fetcher) Allowed(u *url.URL) error { return f.p.Allowed(u) }

// Allowed is the admission rule itself: a pure function of the policy and
// the URL. It opens nothing, so the host asks it directly when it only needs
// the answer.
func (p Policy) Allowed(u *url.URL) error {
	if u.Scheme != "https" && u.Scheme != "http" {
		return fmt.Errorf("%w: scheme %q", ErrDenied, u.Scheme)
	}
	if u.User != nil {
		return fmt.Errorf("%w: credentials in URL", ErrDenied)
	}
	if p.NoDowngradeFrom == "https" && u.Scheme == "http" {
		return fmt.Errorf("%w: mixed content %s", ErrDenied, u)
	}
	host := strings.ToLower(u.Hostname())
	if host == "" || host == "localhost" || strings.HasSuffix(host, ".local") || strings.HasSuffix(host, ".internal") {
		if !p.AllowPrivate {
			return fmt.Errorf("%w: host %q", ErrDenied, host)
		}
	}
	if ip := net.ParseIP(host); ip != nil && !p.AllowPrivate && isForbiddenIP(ip) {
		return fmt.Errorf("%w: literal address %s", ErrDenied, host)
	}
	if p.AnyOrigin {
		return nil
	}
	// Same origin means scheme + host + port, as in browsers.
	if origin.Same(p.Origin, u) {
		return nil
	}
	for _, allowed := range p.AllowOrigins {
		if canonical, err := origin.Of(u.String()); err == nil && canonical == allowed {
			return nil
		}
	}
	for _, a := range p.AllowHosts {
		a = strings.ToLower(a)
		if a == host || (strings.HasPrefix(a, ".") && strings.HasSuffix(host, a)) {
			return nil
		}
	}
	return &HostError{Host: host}
}

// Resolve turns a page-supplied reference into an admitted absolute URL.
func (f *Fetcher) Resolve(ref string) (*url.URL, error) { return f.resolve(ref, 2048) }

func (f *Fetcher) resolve(ref string, limit int) (*url.URL, error) {
	if len(ref) > limit || strings.ContainsAny(ref, "\x00\r\n\t ") {
		return nil, fmt.Errorf("%w: malformed reference", ErrDenied)
	}
	u, err := url.Parse(ref)
	if err != nil {
		return nil, err
	}
	if f.p.Origin != nil {
		u = f.p.Origin.ResolveReference(u)
	}
	u.Fragment = ""
	if err := f.Allowed(u); err != nil {
		return nil, err
	}
	return u, nil
}

// dialVetted connects to the first reachable address. All of them were vetted.
func dialVetted(ctx context.Context, dial func(context.Context, string, string) (net.Conn, error), network string, ips []netip.Addr, port string) (net.Conn, error) {
	var firstErr error
	for _, ip := range ips {
		c, err := dial(ctx, network, net.JoinHostPort(ip.String(), port))
		if err == nil {
			return c, nil
		}
		if firstErr == nil {
			firstErr = err
		}
		if ctx.Err() != nil {
			break
		}
	}
	return nil, firstErr
}

// OpenResponse is a response whose headers have passed every check and whose
// body has not been read. Body holds the request's in-flight slot until it is
// closed; closing twice is safe.
type OpenResponse struct {
	Status      int
	URL         string // final URL after vetted redirects
	ContentType string
	Length      int64 // -1 when the server did not say
	Headers     map[string]string
	Body        io.ReadCloser

	sharedWithAll bool // Access-Control-Allow-Origin: *
}

type openBody struct {
	io.ReadCloser
	once sync.Once
	done func()
}

func (b *openBody) Close() error {
	err := b.ReadCloser.Close()
	b.once.Do(b.done)
	return err
}

// Open performs a request up to the response headers, under every check Do
// makes. It is safe for concurrent use.
type cookieKindKey struct{}
type cookieRequestContext struct {
	kind Kind
	omit bool
}

func (f *Fetcher) Open(ctx context.Context, r Request) (result *OpenResponse, resultErr error) {
	ctx = context.WithValue(ctx, cookieKindKey{}, cookieRequestContext{r.Kind, r.OmitCookies})
	started := time.Now()
	status := 0
	contentType, finalURL := "", ""
	defer func() {
		e := ""
		if resultErr != nil {
			e = resultErr.Error()
		}
		f.p.Trace.Record("network", map[string]any{"url": r.URL, "origin": func() string {
			if f.p.Origin != nil {
				return f.p.Origin.String()
			}
			return ""
		}(), "method": r.Method, "kind": int(r.Kind), "resource": bodyResource(r.Kind), "status": status, "content_type": contentType, "final_url": finalURL, "error": e, "duration_ms": time.Since(started).Milliseconds()})
	}()
	if ctx.Value(scriptSlotKey{}) == true || r.Kind.media() {
		// Script preparation and the HLS session bound their own pending loads.
		// A busy connection pool must not permanently fail a module required by
		// the document, or drop a segment.
		select {
		case f.sem <- struct{}{}:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	} else {
		select {
		case f.sem <- struct{}{}:
		default:
			return nil, ErrBusy
		}
	}
	release := func() { <-f.sem }
	urlLimit := 2048
	if r.Kind.media() {
		urlLimit = mediaURLBytes // signed CDN addresses are long
	}
	u, err := f.resolve(r.URL, urlLimit)
	if err == nil && r.Range != (ByteRange{}) && (r.Kind != KindSegment || !r.Range.valid()) {
		err = fmt.Errorf("%w: byte range", ErrDenied)
	}
	if err != nil {
		release()
		return nil, err
	}
	method := strings.ToUpper(r.Method)
	if method == "" {
		method = http.MethodGet
	}
	if method != http.MethodGet && method != http.MethodPost {
		release()
		return nil, fmt.Errorf("%w: method %s", ErrDenied, method)
	}
	if int64(len(r.Body)) > f.p.MaxBody {
		release()
		return nil, &BodyLimitError{Resource: bodyResource(r.Kind), URL: u.String(), Limit: f.p.MaxBody, Observed: int64(len(r.Body)), Request: true}
	}
	// The timeout covers reaching the headers, and for everything but a
	// navigation the body too: a navigation's caller owns a possibly long read.
	// A segment has its own two limits after the headers: progress and total.
	ctx, cancel := context.WithCancelCause(ctx)
	var expired error
	total := (*time.Timer)(nil)
	if r.Kind == KindSegment {
		expired = ErrStalled
		if r.Total <= 0 {
			r.Total = defaultMediaTotal
		}
		total = time.AfterFunc(r.Total, func() { cancel(ErrStalled) })
	}
	deadline := time.AfterFunc(f.p.Timeout, func() { cancel(expired) })
	done := func() {
		deadline.Stop()
		if total != nil {
			total.Stop()
		}
		cancel(nil)
		release()
	}
	req, err := http.NewRequestWithContext(ctx, method, u.String(), strings.NewReader(r.Body))
	if err != nil {
		done()
		return nil, err
	}
	req.Header.Set("User-Agent", "ntbrowser/0.1 (+https://nimbleterminal.dev)")
	req.Header.Set("Accept", acceptFor(r.Kind))
	for k, v := range r.Headers {
		if requestHeaderAllow[strings.ToLower(k)] && len(v) <= 1024 && !strings.ContainsAny(v, "\r\n") {
			req.Header.Set(k, v)
		}
	}
	if r.Range.Length > 0 {
		req.Header.Set("Range", "bytes="+r.Range.String())
	}
	if state, ok := ctx.Value(scriptIntegrityKey{}).(*scriptIntegrityContext); ok && state.cors {
		own, ok := origin.OfURL(state.origin)
		if !ok {
			own = "null" // an opaque origin, which no Access-Control-Allow-Origin but * admits
		}
		req.Header.Set("Origin", own)
	}
	resp, err := f.client.Do(req)
	if err != nil {
		done()
		return nil, err
	}
	if state, ok := ctx.Value(scriptIntegrityKey{}).(*scriptIntegrityContext); ok {
		if err := state.checkResponse(resp.Request.URL, resp.Header); err != nil {
			resp.Body.Close()
			done()
			return nil, err
		}
	}
	status, contentType, finalURL = resp.StatusCode, resp.Header.Get("Content-Type"), resp.Request.URL.String()
	if r.Kind == KindNavigate || r.Kind == KindSegment {
		deadline.Stop()
	}
	if r.Kind != KindDocument && r.Kind != KindNavigate && (resp.StatusCode < 200 || resp.StatusCode > 299) {
		resp.Body.Close()
		done()
		return nil, fmt.Errorf("%w: status %d", ErrDenied, resp.StatusCode)
	}
	if r.Kind != KindNavigate {
		if err := acceptableFor(r.Kind, resp.Request.URL.Path, resp.Header.Get("Content-Type")); err != nil {
			resp.Body.Close()
			done()
			return nil, err
		}
	}
	if r.Kind.media() {
		if err := r.Range.check(resp); err != nil {
			resp.Body.Close()
			done()
			return nil, err
		}
	}
	if r.Kind == KindSegment {
		idle := time.AfterFunc(mediaIdle, func() { cancel(ErrStalled) })
		resp.Body = &mediaBody{ReadCloser: resp.Body, ctx: ctx, idle: idle}
	}
	out := &OpenResponse{Status: resp.StatusCode, URL: resp.Request.URL.String(), ContentType: resp.Header.Get("Content-Type"), Length: resp.ContentLength, Headers: map[string]string{}, Body: &openBody{ReadCloser: resp.Body, done: done}}
	allow := resp.Header.Values("Access-Control-Allow-Origin")
	out.sharedWithAll = len(allow) == 1 && allow[0] == "*"
	for _, h := range responseHeaderAllow {
		if v := strings.Join(resp.Header.Values(h), ", "); v != "" {
			out.Headers[strings.ToLower(h)] = v
		}
	}
	return out, nil
}

// Do performs one bounded request. It is safe for concurrent use; the loop
// calls it from a worker goroutine, never from the VM goroutine.
func (f *Fetcher) Do(ctx context.Context, r Request) (Response, error) {
	o, body, err := f.read(ctx, r)
	if err != nil {
		return Response{}, err
	}
	return Response{Status: o.Status, StatusText: http.StatusText(o.Status), URL: o.URL, Headers: o.Headers, Body: string(body), sharedWithAll: o.sharedWithAll}, nil
}

// Bytes is Do for media, which is large and wanted as bytes. from is where the
// body came from, after redirects.
func (f *Fetcher) Bytes(ctx context.Context, r Request) (body []byte, from string, err error) {
	o, body, err := f.read(ctx, r)
	if err != nil {
		return nil, "", err
	}
	return body, o.URL, nil
}

func (f *Fetcher) read(ctx context.Context, r Request) (_ *OpenResponse, _ []byte, resultErr error) {
	defer func() {
		if resultErr != nil {
			f.p.Trace.Record("network_error", map[string]string{"url": r.URL, "error": resultErr.Error()})
		}
	}()
	o, err := f.Open(ctx, r)
	if err != nil {
		return nil, nil, err
	}
	defer o.Body.Close()
	limit := f.p.bodyLimit(r.Kind)
	if r.Kind.media() && r.BodyLimit > 0 {
		limit = r.BodyLimit
	}
	buf := new(bytes.Buffer)
	if r.Kind.media() && o.Length > 0 {
		buf = bytes.NewBuffer(make([]byte, 0, int(min(o.Length, limit))+bytes.MinRead)) // at once, not by doubling
	}
	if _, err := buf.ReadFrom(io.LimitReader(o.Body, limit+1)); err != nil {
		return nil, nil, err
	}
	body := buf.Bytes()
	if int64(len(body)) > limit {
		return nil, nil, &BodyLimitError{Resource: bodyResource(r.Kind), URL: o.URL, Limit: limit, Observed: int64(len(body)), AtLeast: true}
	}
	if r.Range.Length > 0 && int64(len(body)) != r.Range.Length {
		return nil, nil, fmt.Errorf("%w: %d bytes for the range %s", ErrDenied, len(body), r.Range)
	}
	return o, body, nil
}

// bodyLimit is the response byte cap for one request kind. Images may carry
// their own, larger cap (README demo GIFs run well past 1 MiB); every other
// kind keeps MaxBody.
func (p Policy) bodyLimit(k Kind) int64 {
	if k == KindImage && p.MaxImageBody > 0 {
		return p.MaxImageBody
	}
	return p.MaxBody
}

func acceptFor(k Kind) string {
	switch k {
	case KindScript:
		return "text/javascript, application/javascript"
	case KindJSONModule:
		return "application/json"
	case KindStyle:
		return "text/css"
	case KindImage:
		return "image/png, image/jpeg, image/gif, image/webp, image/svg+xml"
	case KindFrame:
		return "text/html"
	case KindNavigate:
		return "text/html, text/*;q=0.9, */*;q=0.8"
	case KindPlaylist:
		return "application/vnd.apple.mpegurl, application/x-mpegurl, */*;q=0.5"
	case KindSegment:
		return "*/*"
	}
	return "text/*, application/json;q=0.9"
}

// javaScriptMIME is the MIME Sniffing standard's JavaScript MIME type essence
// list, which browsers accept for classic scripts. Servers still send the
// legacy application/x-javascript (duckduckgo.com, Adobe Launch).
func javaScriptMIME(essence string) bool {
	switch essence {
	case "text/javascript", "application/javascript", "text/ecmascript", "application/ecmascript",
		"application/x-ecmascript", "application/x-javascript", "text/javascript1.0", "text/javascript1.1",
		"text/javascript1.2", "text/javascript1.3", "text/javascript1.4", "text/javascript1.5",
		"text/jscript", "text/livescript", "text/x-ecmascript", "text/x-javascript":
		return true
	}
	return false
}

// acceptableFor gates the response content type per kind. Every branch
// parses the header with mime.ParseMediaType, so parameters such as
// "charset=utf-8" never take part in the comparison.
func acceptableFor(k Kind, path, ct string) error {
	switch k {
	case KindPlaylist, KindSegment:
		// Servers label segments badly, and the parser and the sandboxed decoder
		// judge the bytes. HTML is always an error or a login page.
		if mt, _, _ := strings.Cut(ct, ";"); strings.EqualFold(strings.TrimSpace(mt), "text/html") {
			return fmt.Errorf("%w: a web page in place of media", ErrDenied)
		}
		return nil
	case KindScript:
		mt, _, err := mime.ParseMediaType(ct)
		if err == nil && javaScriptMIME(mt) {
			return nil
		}
		return fmt.Errorf("%w: content type %q is not JavaScript", ErrDenied, ct)
	case KindJSONModule:
		mt, _, err := mime.ParseMediaType(ct)
		if err == nil && (mt == "application/json" || mt == "text/json" || strings.HasSuffix(mt, "+json")) {
			return nil
		}
		return fmt.Errorf("%w: content type %q is not JSON", ErrDenied, ct)
	case KindFrame:
		mt, _, err := mime.ParseMediaType(ct)
		if err == nil && mt == "text/html" {
			return nil
		}
		return fmt.Errorf("%w: iframe requires text/html", ErrDenied)
	case KindStyle:
		mt, _, err := mime.ParseMediaType(ct)
		if err != nil {
			return fmt.Errorf("%w: unreadable content type", ErrDenied)
		}
		if mt == "text/css" || (mt == "application/octet-stream" && strings.HasSuffix(strings.ToLower(path), ".css")) {
			return nil
		}
		return fmt.Errorf("%w: content type %q is not a stylesheet", ErrDenied, mt)
	case KindImage:
		mt, _, err := mime.ParseMediaType(ct)
		if err != nil {
			return fmt.Errorf("%w: unreadable content type", ErrDenied)
		}
		switch mt {
		case "image/png", "image/jpeg", "image/gif", "image/webp", "image/svg+xml":
			return nil
		}
		return fmt.Errorf("%w: content type %q is not a decodable image", ErrDenied, mt)
	}
	return acceptableContentType(ct)
}

func acceptableContentType(ct string) error {
	mt, _, err := mime.ParseMediaType(ct)
	if err != nil {
		return fmt.Errorf("%w: unreadable content type", ErrDenied)
	}
	switch {
	case strings.HasPrefix(mt, "text/"), mt == "application/json", strings.HasSuffix(mt, "+json"), mt == "application/xml", mt == "application/xhtml+xml", mt == "application/javascript", mt == "application/ecmascript":
		return nil
	}
	return fmt.Errorf("%w: content type %q", ErrDenied, mt)
}

// isForbiddenIP rejects everything that is not a public unicast address:
// loopback, RFC1918, link-local (169.254/16 holds cloud metadata), CGNAT,
// multicast, unspecified, and the IPv6 transition encodings that embed an
// IPv4 address a resolver or a page can choose (NAT64 64:ff9b::/96 and
// 64:ff9b:1::/48, 6to4 2002::/16, Teredo 2001::/32, IPv4-compatible ::/96).
// A DNS64 answer for an allowlisted name can embed 169.254.169.254; it is
// vetted through its embedded address, as is 6to4. Teredo and the local-use
// NAT64 range are rejected outright. Only IPv4-mapped addresses are unmapped
// first (netip.Addr.Unmap), so no mapped form can skip a case.
func isForbiddenIP(ip net.IP) bool {
	a, ok := netip.AddrFromSlice(ip)
	if !ok {
		return true
	}
	return forbiddenAddr(a.Unmap(), 0)
}

var (
	nat64WellKnown = netip.MustParsePrefix("64:ff9b::/96")
	nat64Local     = netip.MustParsePrefix("64:ff9b:1::/48")
	sixToFour      = netip.MustParsePrefix("2002::/16")
	teredo         = netip.MustParsePrefix("2001::/32")
	v4Compatible   = netip.MustParsePrefix("::/96")
	cgnat          = netip.MustParsePrefix("100.64.0.0/10")
	thisNetwork    = netip.MustParsePrefix("0.0.0.0/8")
	ietfProtocol   = netip.MustParsePrefix("192.0.0.0/24")
)

func forbiddenAddr(a netip.Addr, depth int) bool {
	if depth > 1 {
		return true
	}
	if a.IsLoopback() || a.IsPrivate() || a.IsLinkLocalUnicast() || a.IsLinkLocalMulticast() ||
		a.IsMulticast() || a.IsUnspecified() || a.IsInterfaceLocalMulticast() || !a.IsValid() {
		return true
	}
	if a.Is4() {
		return cgnat.Contains(a) || thisNetwork.Contains(a) || ietfProtocol.Contains(a)
	}
	switch {
	case nat64Local.Contains(a), teredo.Contains(a):
		return true
	case nat64WellKnown.Contains(a), v4Compatible.Contains(a):
		b := a.As16()
		return forbiddenAddr(netip.AddrFrom4([4]byte{b[12], b[13], b[14], b[15]}), depth+1)
	case sixToFour.Contains(a):
		b := a.As16()
		return forbiddenAddr(netip.AddrFrom4([4]byte{b[2], b[3], b[4], b[5]}), depth+1)
	}
	return false
}

// Cookie access is bound to the current document URL by the loop, never by JS.
func (f *Fetcher) DocumentCookie(base string) string    { return f.p.Cookies.Document(base) }
func (f *Fetcher) SetDocumentCookie(base, value string) { f.p.Cookies.SetDocument(base, value) }

// ForScripts derives an isolated request policy; shared fetch/navigation hosts
// and AnyOrigin can never become script authority. Each derived policy remains
// immutable, including while older requests are in flight.
func (f *Fetcher) ForScripts(base string, origins []string) *Fetcher {
	return f.ForScriptSources(base, origins, false)
}

// ForScriptSources admits any public script origin only when the caller has
// the explicit script-sources=any gate. Parent AnyOrigin is never inherited.
func (f *Fetcher) ForScriptSources(base string, origins []string, any bool) *Fetcher {
	if f.p.Origin == nil {
		return New(Policy{})
	}
	p := f.p
	p.AllowHosts = nil
	p.AnyOrigin = any
	p.AllowOrigins = append([]string(nil), origins...)
	u, err := url.Parse(base)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User != nil {
		return New(Policy{})
	} else {
		p.Origin = u
		p.NoDowngradeFrom = u.Scheme
	}

	derived := New(p) // p carries the parent's Pool: derived fetchers reuse its connections
	derived.sem = f.sem
	return derived
}
