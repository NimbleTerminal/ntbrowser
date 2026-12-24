// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

// Package browsercmd shares startup and sandbox re-exec between ntbrowser and glynx.
//
//	ntbrowser https://example.com/page.html
//	ntbrowser -allow .example.com -nav confirm -subresources origin -width 800 file:///path/to/page.html
package browsercmd

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	tea "charm.land/bubbletea/v2"
	flag "github.com/spf13/pflag"

	"nimbleterminal.dev/ntbrowser/app"
	"nimbleterminal.dev/ntbrowser/devtools"
	"nimbleterminal.dev/ntbrowser/diagnostics"
	"nimbleterminal.dev/ntbrowser/dom"
	"nimbleterminal.dev/ntbrowser/jsvm"
	"nimbleterminal.dev/ntbrowser/loop"
	"nimbleterminal.dev/ntbrowser/netpolicy"
	"nimbleterminal.dev/ntbrowser/profile"
	"nimbleterminal.dev/ntbrowser/sandbox"
	"nimbleterminal.dev/ntbrowser/sound"
	"nimbleterminal.dev/ntbrowser/subres"
	"nimbleterminal.dev/nthtml/document"
)

// config is what the command line decides. Profile is the effective profile:
// the chosen one with the gate flags applied, validated and then frozen.
type config struct {
	ActivityLog                                        bool
	ProgramStatus                                      bool
	Diagnostics                                        string
	StateDir                                           string // persist=file directory (--state-dir)
	LocalStoreFile, CookieFile                         string // resolved state file paths, set when opened before lockdown
	Safe                                               bool   // --safe: persist=off, so nothing new reaches the disk this run
	Profile                                            profile.Profile
	Start                                              string
	Width                                              int
	ColorScheme                                        string  // --color-scheme auto|light|dark: auto follows the terminal background
	Scale                                              string  // --scale auto|1..4: device pixels per CSS pixel
	PageScale                                          float64 // parsed --scale; 0 for auto
	PageBytes                                          int     // --page-bytes: top-level document body and DOM byte budget
	Images                                             int     // --images: distinct images per page, backgrounds included
	Slice                                              time.Duration
	HeapBudgetMiB                                      uint64
	StylesheetBytes, StylesheetTotalBytes, Stylesheets int
	ImageBytes                                         int
	CSSRules                                           int
	Seed                                               uint64
	ShowProfile                                        bool
	Chunked                                            bool
	SoundDelay                                         int // --sound-delay in ms: how long after its picture has left the media helper sound is heard
}

// Binary is what distinguishes the executables built on this package: a name
// and the defaults its flags start from. Explicit flags and profiles replace
// the defaults; nothing else in the session depends on which binary it is.
type Binary struct {
	Slice                                              time.Duration
	Name                                               string // the command, also the default state directory's name
	Profile                                            string // built-in profile used without --profile
	Browsing                                           bool   // browsing interface: glynx keys, and a bare start argument is an address or search
	HeapBudgetMiB                                      uint64
	StylesheetBytes, StylesheetTotalBytes, Stylesheets int
	CSSRules                                           int
	ImageBytes                                         int // decoded-size caps are the same for every binary
	PageBytes                                          int
	Images                                             int // the per-page pixel budget still bounds memory
}

var (
	NTBrowser = Binary{Name: "ntbrowser", Profile: "browse", Slice: 50 * time.Millisecond, HeapBudgetMiB: 256,
		StylesheetBytes: 256 << 10, StylesheetTotalBytes: 0, Stylesheets: 16, CSSRules: 4096,
		ImageBytes: 1 << 20, PageBytes: 1 << 20, Images: 64}
	Glynx = Binary{Name: "glynx", Profile: "glynx", Browsing: true, Slice: 250 * time.Millisecond, HeapBudgetMiB: 512,
		StylesheetBytes: 1 << 20, StylesheetTotalBytes: 4 << 20, Stylesheets: 64, CSSRules: 32768,
		ImageBytes: 8 << 20, // README demo GIFs
		PageBytes:  4 << 20, // portal front pages (yahoo.com) exceed 1 MiB of HTML
		Images:     256}     // news front pages carry well over 64 thumbnails
)

func parseArgs(args []string) (config, error) { return parseCommandArgs(NTBrowser, args) }

// maxImageBytes is the --image-bytes ceiling (the subresource loader's own).
const maxImageBytes = subres.MaxImageBytesLimit

// Page bytes bound one document's HTML body and the DOM built from it. The
// ceiling leaves room beside the 4 MiB host stylesheet allowance inside
// nthtml's 16 MiB input cap.
const (
	minPageBytes = 64 << 10
	maxPageBytes = 8 << 20
	maxImages    = 1024 // the per-page pixel budget still bounds decoded memory
)

func parseCommandArgs(b Binary, args []string) (config, error) {
	var c config
	fs := flag.NewFlagSet(b.Name, flag.ContinueOnError)
	fs.BoolVar(&c.ProgramStatus, "program-status", b.Browsing, "report browser navigation status to the terminal with OSC 7501")
	fs.StringVarP(&c.Diagnostics, "diagnostics", "d", "", "write bounded JSONL diagnostics to a new owner-only file")
	logFile := fs.String("log", "", "write navigation and error events to a new owner-only JSONL file")
	debugTools := fs.Bool("devtools", false, "enable host-only read-only devtools (F12); no remote listener")
	name := fs.String("profile", b.Profile, "built-in profile: locked, reader, browse, glynx")
	file := fs.String("profile-file", "", "JSON profile file (overrides --profile)")
	fs.BoolVar(&c.ShowProfile, "show-profile", false, "print the effective profile and exit")
	frameDOM := fs.String("frame-dom", "", "shared frame DOM: off, same-origin (default from profile)")
	frames := fs.String("frames", "", "isolated iframes: off, origin, allowlist, any (default from profile)")
	frameGrants := fs.StringArray("allow-frame", nil, "frame grant SOURCE_ORIGIN=DESTINATION_ORIGIN (repeatable)")
	scriptGrants := fs.StringArray("allow-script", nil, "script grant SOURCE_ORIGIN=DESTINATION_ORIGIN (repeatable)")
	scriptPrompts := fs.Bool("script-prompts", false, "ask before admitting an ungranted cross-origin script")
	allow := fs.String("allow", "", "comma-separated fetch/navigation allowlist hosts (leading dot = subdomains; scripts use --allow-script)")
	private := fs.Bool("allow-private", false, "permit loopback/private addresses (development)")
	external := fs.Bool("external-scripts", false, "fetch <script src> through source-scoped script grants (same as --scripts external)")
	nav := fs.String("nav", "", "link navigation: off, free, allowlist, confirm")
	subres := fs.String("subresources", "", "stylesheets and images: off, origin, any")
	fetch := fs.String("fetch", "", "fetch() from page script: off, origin, allowlist")
	scriptSources := fs.String("script-sources", "", "external script origins: grants, any (default from profile)")
	scripts := fs.String("scripts", "", "page script: off, inline, external")
	storageMode := fs.String("session-storage", "", "sessionStorage: off, on (default from profile; memory only)")
	storageBytes := fs.Int("session-storage-bytes", 0, "per-origin storage byte quota (default 1 MiB; max 8 MiB)")
	storageTotal := fs.Int("session-storage-total-bytes", 0, "session storage byte quota (default 8 MiB; max 64 MiB)")
	localMode := fs.String("local-storage", "", "localStorage: off, on (default from profile; same quotas as session storage)")
	persistMode := fs.String("persist", "", "keep cookies with an expiry and localStorage across runs: off, file (default from profile)")
	fs.StringVar(&c.StateDir, "state-dir", "", "directory for persist=file (default $XDG_DATA_HOME/<command>); owner-only files, created 0700")
	fs.BoolVar(&c.Safe, "safe", false, "memory-only run: same as --persist=off, nothing new reaches the disk")
	frameMS := fs.Int("frame-ms", 0, "minimum frame interval in ms (default 33; max 1000)")
	frameCallbacks := fs.Int("frame-callbacks", 0, "pending animation callbacks (default 256; max 1024)")
	frameBudget := fs.Int("frame-budget-ms", 0, "shared animation callback budget in ms (default 8; max 50)")
	scriptNav := fs.String("script-navigation", "", "Location navigation: off, origin, allowlist, confirm")
	scriptNavLimit := fs.Int("script-navigation-limit", 0, "automatic navigations per reader-initiated chain (default 8; max 100)")
	cookieMode := fs.String("cookies", "", "cookies: off, session (default from profile; memory only)")
	dynamic := fs.String("dynamic-code", "", "eval and Function-family compilation: off, on (default from profile)")
	clipboard := fs.String("clipboard", "", "selected-text copy: off, copy")
	media := fs.String("media", "", "most a response may be shown as: off, image, animation, video, stream (video and stream also open native-code and files=temp)")
	soundMode := fs.String("sound", "", "sound of streams (--media=stream): off, on (default from profile)")
	fs.IntVar(&c.SoundDelay, "sound-delay", int(sound.DefaultDelay/time.Millisecond), "how much later than its picture sound is played, in ms, to make up for the time the terminal needs to show it (0..400)")
	maxMedia := fs.Int64("max-media-bytes", 0, "download cap for media")
	fs.BoolVar(&c.Chunked, "chunked", false, "read long pages in bounded semantic chunks (reduced CSS support)")
	fs.IntVar(&c.Width, "width", 800, "document pixel width")
	fs.StringVar(&c.ColorScheme, "color-scheme", "auto", "page color scheme for prefers-color-scheme and light-dark(): auto (follow the terminal background), light, dark")
	fs.StringVar(&c.Scale, "scale", "auto", "device pixels per CSS pixel (window.devicePixelRatio): auto (from the terminal's cell height: 1x up to 23 px, 2x up to 39 px, then 3x and 4x) or a number from 1 to 4")
	fs.DurationVar(&c.Slice, "slice", b.Slice, "JS time slice per callback")
	fs.Uint64Var(&c.HeapBudgetMiB, "heap-budget-mib", b.HeapBudgetMiB, "process Go heap budget after GC in MiB (64..2048; includes rendering)")
	fs.IntVar(&c.CSSRules, "css-rules", b.CSSRules, "maximum CSS rules (256..32768; matching-work budget still applies)")
	fs.IntVar(&c.StylesheetBytes, "stylesheet-bytes", b.StylesheetBytes, "maximum bytes per stylesheet (1024..1048576)")
	fs.IntVar(&c.StylesheetTotalBytes, "stylesheet-total-bytes", b.StylesheetTotalBytes, "separate host stylesheet allowance (0 shares DOM budget; max 4194304)")
	fs.IntVar(&c.Stylesheets, "stylesheets", b.Stylesheets, "maximum stylesheets per page including imports (1..64)")
	fs.IntVar(&c.ImageBytes, "image-bytes", b.ImageBytes, "maximum encoded bytes per page image (1024..16777216)")
	fs.IntVar(&c.PageBytes, "page-bytes", b.PageBytes, "maximum bytes of a page's HTML and its DOM (65536..8388608)")
	fs.IntVar(&c.Images, "images", b.Images, "maximum distinct images per page, backgrounds included (1..1024)")
	fs.Uint64Var(&c.Seed, "seed", 0, "seed for Math.random (ntbrowser also replays random values and UUIDs); 0 selects fresh randomness")
	if err := fs.Parse(legacyLongFlags(fs, args)); err != nil {
		return c, err
	}
	switch c.ColorScheme {
	case "auto", "light", "dark":
	default:
		return c, fmt.Errorf("--color-scheme must be auto, light or dark")
	}
	if c.Scale != "auto" {
		f, err := strconv.ParseFloat(c.Scale, 64)
		if err != nil || f < 1 || f > 4 {
			return c, fmt.Errorf("--scale must be auto or a number from 1 to 4")
		}
		c.PageScale = f
	}
	if c.HeapBudgetMiB < 64 || c.HeapBudgetMiB > 2048 {
		return c, fmt.Errorf("--heap-budget-mib must be between 64 and 2048")
	}
	if c.CSSRules < 256 || c.CSSRules > document.MaxLimits.Rules {
		return c, fmt.Errorf("--css-rules must be between 256 and %d", document.MaxLimits.Rules)
	}
	if c.StylesheetBytes < 1024 || c.StylesheetBytes > 1<<20 || c.StylesheetTotalBytes < 0 || c.StylesheetTotalBytes > dom.MaxExternalStyleBytes || c.Stylesheets < 1 || c.Stylesheets > 64 {
		return c, fmt.Errorf("invalid stylesheet budget: bytes 1024..1048576, total 0..4194304, count 1..64")
	}
	if c.ImageBytes < 1024 || c.ImageBytes > maxImageBytes {
		return c, fmt.Errorf("--image-bytes must be between 1024 and %d", maxImageBytes)
	}
	if c.Images < 1 || c.Images > maxImages {
		return c, fmt.Errorf("--images must be between 1 and %d", maxImages)
	}
	if most := int(sound.MaxDelay / time.Millisecond); c.SoundDelay < 0 || c.SoundDelay > most {
		return c, fmt.Errorf("--sound-delay must be between 0 and %d", most)
	}
	if c.PageBytes < minPageBytes || c.PageBytes > maxPageBytes {
		return c, fmt.Errorf("--page-bytes must be between %d and %d", minPageBytes, maxPageBytes)
	}
	p, ok := profile.Builtin(*name)
	if !ok {
		return c, fmt.Errorf("unknown profile %q (locked|reader|browse|glynx)", *name)
	}
	if *file != "" {
		data, err := os.ReadFile(*file)
		if err != nil {
			return c, err
		}
		if p, err = profile.Parse(data); err != nil {
			return c, err
		}
	}
	chosen := p
	if fs.Changed("devtools") {
		p.DevTools = *debugTools
	}
	if *scriptSources != "" {
		p.ScriptSources = profile.ScriptSources(*scriptSources)
	}
	if fs.Changed("log") {
		if *logFile == "" || fs.Changed("diagnostics") {
			return c, errors.New("--log requires a file and cannot be combined with --diagnostics")
		}
		c.Diagnostics, c.ActivityLog = *logFile, true
	}
	if c.Diagnostics != "" {
		p.Diagnostics = true
	}
	if p.Diagnostics && c.Diagnostics == "" && !c.ShowProfile {
		return c, errors.New("diagnostics requires --diagnostics FILE")
	}
	chosen.Hosts = slices.Clone(p.Hosts)
	chosen.ScriptGrants = slices.Clone(p.ScriptGrants)
	if *nav != "" {
		p.Navigate = profile.Navigate(*nav)
	}
	if *subres != "" {
		p.Subresources = profile.Subresources(*subres)
	}
	if *fetch != "" {
		p.Fetch = profile.Fetch(*fetch)
	}
	if *external {
		p.Scripts = profile.ScriptsExternal
	}
	if *frameDOM != "" {
		p.FrameDOM = *frameDOM
	}
	if *frames != "" {
		p.Frames = profile.Frames(*frames)
	}
	for _, raw := range *frameGrants {
		g, err := profile.ParseScriptGrant(raw)
		if err != nil {
			return c, err
		}
		p.FrameGrants = append(p.FrameGrants, g)
	}
	if *scripts != "" {
		p.Scripts = profile.Scripts(*scripts)
	}
	if *storageMode != "" {
		p.SessionStorage = profile.SessionStorage(*storageMode)
	}
	if fs.Changed("session-storage-bytes") {
		p.SessionStorageBytes = *storageBytes
	}
	if fs.Changed("session-storage-total-bytes") {
		p.SessionStorageTotalBytes = *storageTotal
	}
	if *localMode != "" {
		p.LocalStorage = profile.LocalStorage(*localMode)
	}
	if *persistMode != "" {
		p.Persist = profile.Persist(*persistMode)
	}
	if c.Safe {
		p.Persist = profile.PersistOff
	}
	if fs.Changed("frame-ms") {
		p.FrameMillis = *frameMS
	}
	if fs.Changed("frame-callbacks") {
		p.FrameCallbacks = *frameCallbacks
	}
	if fs.Changed("frame-budget-ms") {
		p.FrameBudgetMillis = *frameBudget
	}
	if *scriptNav != "" {
		p.ScriptNavigation = profile.ScriptNavigation(*scriptNav)
	}
	if fs.Changed("script-navigation-limit") {
		p.ScriptNavigationLimit = *scriptNavLimit
	}
	if *cookieMode != "" {
		p.Cookies = profile.Cookies(*cookieMode)
	}
	if *dynamic != "" {
		p.DynamicCode = profile.DynamicCode(*dynamic)
	}
	if *clipboard != "" {
		p.Clipboard = profile.Clipboard(*clipboard)
	}
	if fs.Changed("script-prompts") {
		p.ScriptPrompts = *scriptPrompts
	}
	for _, value := range *scriptGrants {
		grant, err := profile.ParseScriptGrant(value)
		if err != nil {
			return c, err
		}
		p.ScriptGrants = append(p.ScriptGrants, grant)
	}
	if *allow != "" {
		p.Hosts = strings.Split(*allow, ",")
	}
	if *private {
		p.PrivateNetwork = true
	}
	if *maxMedia > 0 {
		p.MaxMediaBytes = *maxMedia
	}
	switch *media {
	case "":
	case "video":
		p = p.WithVideo()
	case "stream":
		p = p.WithStream()
	default:
		p.Media = profile.Media(*media)
	}
	if *soundMode != "" {
		p.Sound = profile.Sound(*soundMode)
	}
	if err := p.Validate(); err != nil {
		return c, err
	}
	if !reflect.DeepEqual(p, chosen) {
		p.Name += "+flags" // the name must not outlive what it promised
	}
	c.Profile = p
	if p.Persist == profile.PersistFile && c.StateDir == "" {
		dir, err := defaultStateDir(b.Name)
		if err != nil {
			return c, fmt.Errorf("persist=file needs --state-dir: %v", err)
		}
		c.StateDir = dir
	}
	if c.ShowProfile {
		return c, nil
	}
	if fs.NArg() > 1 {
		return c, fmt.Errorf("usage: %s [flags] [url|file://path]", b.Name)
	}
	if fs.NArg() == 0 {
		return c, nil
	}
	c.Start = fs.Arg(0)
	if b.Browsing && !strings.HasPrefix(c.Start, "file:") {
		var err error
		c.Start, err = app.BrowsingURL(c.Start)
		if err != nil {
			return c, err
		}
	}
	return c, p.ValidateStart(c.Start)
}

// state is what the run decided before lockdown. The macOS re-exec carries it
// across as data: a profile is read once, never again inside the sandbox.
type state struct {
	DiagnosticFD int
	StorageFD    int // persist=file localStorage descriptor, opened before lockdown
	CookieFD     int // persist=file cookie descriptor, opened before lockdown
	Config       config
	TempDir      string
	HelperFD     int
	HelperPID    int
	SoundFD      int
	SoundPID     int
	SoundError   string // why streams are silent although the profile allows sound

	carry []func() error // see carryConnections
}

// carryConnections makes the helpers' connections survive the macOS re-exec.
// Both helpers have to be running by then: whatever is started afterwards would
// inherit the connections too, and the media helper must not reach the speaker.
func (st *state) carryConnections() error {
	for _, f := range st.carry {
		if err := f(); err != nil {
			return err
		}
	}
	st.carry = nil
	return nil
}

func encodeState(st state) (string, error) {
	data, err := json.Marshal(st)
	if err != nil {
		return "", err
	}
	return sandbox.SandboxedArg + "=" + base64.StdEncoding.EncodeToString(data), nil
}

func decodeState(args []string) (state, bool, error) {
	var st state
	if len(args) != 1 {
		return st, false, nil
	}
	v, ok := strings.CutPrefix(args[0], sandbox.SandboxedArg+"=")
	if !ok {
		return st, false, nil
	}
	data, err := base64.StdEncoding.DecodeString(v)
	if err != nil {
		return st, true, err
	}
	return st, true, json.Unmarshal(data, &st)
}

func runMain() int { return Run(NTBrowser) }

// Run starts one browser session with the given binary's defaults.
func Run(b Binary) int {
	if len(os.Args) == 3 && os.Args[1] == sandbox.StageArg {
		// Linux: this static binary locks down, then becomes the helper.
		helper, err := sandbox.HelperPath()
		if err == nil {
			err = sandbox.MediaStage(helper, os.Args[2])
		}
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	st, sandboxed, err := decodeState(os.Args[1:])
	if err == nil && !sandboxed {
		st.HelperFD, st.SoundFD = -1, -1
		st.Config, err = parseCommandArgs(b, os.Args[1:])
	}
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	c := st.Config
	if c.ShowProfile {
		fmt.Print(c.Profile.Table(sandbox.Probe()))
		fmt.Printf("strengths are what this machine should achieve; a running %s says if it did not\n", b.Name)
		return 0
	}
	if !sandboxed && c.Profile.UsesTemp() {
		if st.TempDir, err = mediaTemp(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
	}
	if st.TempDir != "" {
		defer os.Remove(st.TempDir)
	}
	conn, closeMedia, err := startMedia(&st, sandboxed)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer closeMedia()
	soundConn, closeSound := startSound(&st, sandboxed)
	defer closeSound()
	if err := st.carryConnections(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	diagnostic, err := diagnosticFile(&st, sandboxed)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if diagnostic != nil {
		defer diagnostic.Close()
	}
	storeFile, cookieFile, err := stateFiles(&st, sandboxed)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if storeFile != nil {
		defer storeFile.Close()
	}
	if cookieFile != nil {
		defer cookieFile.Close()
	}
	strengths, err := lockDown(st, sandboxed)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	var browserLoop *loop.Loop
	var inspector *devtools.Session
	var observer func(string, any)
	if c.Profile.DevTools {
		inspector = devtools.New(true, func(ctx context.Context, req devtools.Request) (devtools.Response, error) {
			return browserLoop.Inspect(ctx, req)
		})
		defer inspector.Close()
		observer = inspector.Observe
	}
	var trace *diagnostics.Recorder
	if diagnostic != nil || inspector != nil {
		// A typed nil *os.File must not become a non-nil io.Writer.
		var writer io.Writer
		if diagnostic != nil {
			writer = diagnostic
		}
		if c.ActivityLog {
			trace = diagnostics.NewActivityLog(writer, observer)
		} else {
			trace = diagnostics.NewObserved(writer, observer)
		}
		defer func() {
			if err := trace.Close(); err != nil {
				fmt.Fprintln(os.Stderr, "diagnostics:", err)
			}
		}()
		trace.Record("session", map[string]any{"profile": c.Profile, "strengths": strengths, "heap_budget_bytes": c.HeapBudgetMiB << 20, "stylesheet_bytes": c.StylesheetBytes, "stylesheet_total_bytes": c.StylesheetTotalBytes, "stylesheets": c.Stylesheets, "css_rules": c.CSSRules, "image_bytes": c.ImageBytes, "page_bytes": c.PageBytes, "images": c.Images, "scale": c.Scale, "persist": string(c.Profile.Persist)})
	}
	// Process-wide soft heap cap: Goja has no per-runtime memory limit, so
	// the GC is told to work harder past this point and dom/nthtml limits
	// keep individual allocations bounded.
	debug.SetMemoryLimit(int64(max(uint64(512), c.HeapBudgetMiB)) << 20)

	var openLocal func(path string) (io.ReadCloser, error)
	if c.Profile.ReadsStartFile() {
		// The only os.Open in the program; handed to app, never jsvm.
		openLocal = func(path string) (io.ReadCloser, error) { return os.Open(path) }
	}

	var program *tea.Program
	sink := sinkFunc(func(msg tea.Msg) { program.Send(msg) })
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	script := jsvm.Config{Slice: c.Slice, HeapBudget: c.HeapBudgetMiB << 20}
	if c.Seed != 0 {
		script.ReplayCrypto = b.Name == NTBrowser.Name
		script.Rand = jsvm.RandomSource(c.Seed) // one replayable sequence for every page and frame
	}
	mode, err := subres.ParseMode(string(c.Profile.Subresources))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	subresCfg := subres.Config{Mode: mode, MaxSheetBytes: c.StylesheetBytes, MaxStylesheets: c.Stylesheets, MaxImageBytes: c.ImageBytes, MaxImages: c.Images}
	cookieStore, cookieSaver := openCookieStore(c.Profile, cookieFile)
	defer cookieSaver.Close() // the final snapshot, after the program has stopped
	// One connection pool for the session: navigations, pages, subresources
	// and derived script/frame fetchers reuse connections; admission stays
	// per request (netpolicy.Pool).
	pool := netpolicy.NewPool()
	defer pool.Close()
	policy := app.PolicyFor(c.Profile)
	policy.Pool = pool
	policy.Cookies = cookieStore
	policy.Trace = trace
	localStore, localSink := openLocalStore(c.Profile, storeFile)
	l := loop.New(ctx, loop.Config{RenderLimit: document.Limits{Rules: c.CSSRules}, DOMLimits: dom.Limits{ExternalStyleBytes: c.StylesheetTotalBytes, TotalBytes: c.PageBytes}, Trace: trace, Chunked: c.Chunked, Profile: c.Profile, Width: c.Width, ColorScheme: startScheme(c.ColorScheme), Script: script, Subresources: subresCfg, SubresourceTransport: app.SubresourceTransport(policy, subresCfg), LocalStorage: localStore, LocalStorageSink: localSink}, sink)
	browserLoop = l
	go l.Run()

	m := app.New(l, c.Profile, app.Options{
		Start:           c.Start,
		Glynx:           b.Browsing,
		ProgramStatus:   c.ProgramStatus,
		ColorSchemeAuto: c.ColorScheme == "auto",
		PageScale:       c.PageScale,
		PageBytes:       c.PageBytes,
		Unenforced:      strengths["files"] != profile.StrengthOS,
		SoundError:      st.SoundError,
		Cookies:         cookieStore,
		Diagnostics:     trace,
		DevTools:        inspector,
		Pool:            pool,
		OpenLocal:       openLocal,
	})
	defer m.Cleanup()
	program = tea.NewProgram(m)
	if conn != nil {
		speaker := app.NewSpeaker(soundConn, time.Duration(c.SoundDelay)*time.Millisecond, program.Send)
		bridge, err := app.NewMediaBridge(conn, program.Send, closeMedia, speaker)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		m.SetMedia(bridge, st.TempDir)
	}
	_, err = program.Run()
	// Stop the loop and wait for it: its exit flush writes the last
	// localStorage snapshot, which must land before the process ends.
	cancel()
	select {
	case <-l.Done():
	case <-time.After(2 * time.Second):
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return 0
}

// mediaTemp creates the private media directory. Its path is resolved because
// sandbox policies match real paths, and macOS's temp area is behind a symlink.
func mediaTemp() (string, error) {
	dir, err := os.MkdirTemp("", "ntbrowser-media-")
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(dir)
}

// needsHelper is true only for a profile that opened video.
func needsHelper(p profile.Profile) bool { return p.Media.Allows(profile.MediaVideo) }

// wantsSound is true only for a profile whose streams may be heard.
func wantsSound(p profile.Profile) bool { return p.AllowsSound() }

// helpers is how the two helpers are found and started, for the tests.
var helpers = struct {
	mediaPath, soundPath func() (string, error)
	media                func(p profile.Profile, path, tempDir string) (*sandbox.Helper, error)
	sound                func(path string) (*sandbox.Helper, error)
}{sandbox.HelperPath, sandbox.SpeakerPath, sandbox.StartHelper, sandbox.StartSpeaker}

// startMedia starts the media helper before lockdown, when the profile
// allows video; afterwards the main process cannot start anything. The macOS
// re-exec comes back with the socket's descriptor instead.
func startMedia(st *state, sandboxed bool) (io.ReadWriteCloser, func(), error) {
	if !needsHelper(st.Config.Profile) {
		return nil, func() {}, nil
	}
	if sandboxed {
		return resumeHelper(st.HelperFD, st.HelperPID, "media-helper")
	}
	path, err := helpers.mediaPath()
	if err != nil {
		return nil, nil, err
	}
	h, err := helpers.media(st.Config.Profile, path, st.TempDir)
	if err != nil {
		return nil, nil, err
	}
	conn, closeHelper := st.adopt(h, &st.HelperFD, &st.HelperPID, true)
	return conn, closeHelper, nil
}

// startSound does the same for the helper that plays sound, when the profile
// lets streams be heard. It cannot fail the start: without it streams are
// silent, and SoundError says why.
func startSound(st *state, sandboxed bool) (io.ReadWriteCloser, func()) {
	nothing := func() {}
	if !wantsSound(st.Config.Profile) || st.SoundError != "" {
		return nil, nothing
	}
	if sandboxed {
		conn, closeHelper, err := resumeHelper(st.SoundFD, st.SoundPID, "sound-helper")
		if err != nil {
			st.SoundError = "ntbrowser-sound was lost at the start: " + err.Error()
			return nil, nothing
		}
		return conn, closeHelper
	}
	path, err := helpers.soundPath()
	if err != nil {
		st.SoundError = err.Error()
		return nil, nothing
	}
	h, err := helpers.sound(path)
	switch {
	case errors.Is(err, sandbox.ErrUnavailable):
		st.SoundError = "ntbrowser-sound can't be confined here"
		return nil, nothing
	case err != nil:
		st.SoundError = "ntbrowser-sound did not start: " + err.Error()
		return nil, nothing
	}
	return st.adopt(h, &st.SoundFD, &st.SoundPID, false)
}

// adopt notes a helper that was started, and returns its connection and what
// ends it. Its descriptor for the re-exec comes with carryConnections, and is
// -1 when there is none; that is an error only for a helper that is needed.
func (st *state) adopt(h *sandbox.Helper, fd, pid *int, needed bool) (io.ReadWriteCloser, func()) {
	*pid = h.PID()
	var inherited *os.File
	if runtime.GOOS == "darwin" {
		st.carry = append(st.carry, func() error {
			got, err := h.InheritableFD()
			if err != nil {
				if *fd = -1; needed {
					return err
				}
				return nil
			}
			*fd, inherited = got, os.NewFile(uintptr(got), "inherited")
			return nil
		})
	}
	return h.Conn, sync.OnceFunc(func() {
		if inherited != nil {
			inherited.Close()
		}
		h.Close()
	})
}

// resumeHelper takes up a helper's connection after the re-exec.
func resumeHelper(fd, pid int, name string) (io.ReadWriteCloser, func(), error) {
	// FileConn restores nonblocking, deadline-capable I/O after re-exec.
	file := os.NewFile(uintptr(fd), name)
	if file == nil {
		sandbox.KillHelper(pid)
		return nil, nil, errors.New("no connection")
	}
	conn, err := net.FileConn(file)
	file.Close()
	if err != nil {
		sandbox.KillHelper(pid)
		return nil, nil, err
	}
	return conn, sync.OnceFunc(func() {
		conn.Close()
		sandbox.KillHelper(pid)
		if p, err := os.FindProcess(pid); pid > 0 && err == nil {
			_, _ = p.Wait()
		}
	}), nil
}

// startPath is the real path of a file: start URL, "" otherwise. Sandbox
// policies match real paths.
func startPath(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "file" {
		return ""
	}
	if real, err := filepath.EvalSymlinks(u.Path); err == nil {
		return real
	}
	return u.Path
}

// lockDown applies OS enforcement before any page content is touched. On
// macOS the first run replaces itself here and comes back sandboxed.
func lockDown(st state, sandboxed bool) (profile.Strengths, error) {
	c := st.Config
	start := startPath(c.Start)
	if !sandboxed {
		arg, err := encodeState(st)
		if err != nil {
			return nil, err
		}
		if err := sandbox.Reexec(c.Profile, start, st.TempDir, []string{arg}, c.Diagnostics, c.LocalStoreFile, c.CookieFile); err != nil {
			return nil, err
		}
	}
	return sandbox.Apply(c.Profile, start, st.TempDir, sandboxed)
}

type sinkFunc func(tea.Msg)

func (f sinkFunc) Send(msg tea.Msg) { f(msg) }

// startScheme is the scheme the first layout uses: an explicit choice, or
// light until the terminal reports a dark background in auto mode.
func startScheme(flag string) string {
	if flag == "dark" {
		return "dark"
	}
	return "light"
}
