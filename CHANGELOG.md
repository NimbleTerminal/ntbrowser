# CHANGELOG

## Unreleased

- `checksums.txt` has a signed build provenance attestation too, like the
  archives.

## v0.6.0 (2027-01-01)

This release plays live and recorded HLS streams, draws video in its place on
the page, and runs ES modules. On macOS, streams have sound.

- **HLS streams:** `--media=stream` plays a live or recorded HLS playlist from
  a link or a `<video>`: MPEG-TS and fragmented MP4, byte ranges,
  discontinuities, AES-128, and a quality that follows the picture and the
  network. Space pauses, `End` jumps to the live edge, and ←/→ step through a
  recording. The browser fetches everything under its network policy and hands
  the sandboxed helper bytes; nothing reaches the disk. The gate is off in
  every built-in profile, and `navigate` decides which hosts a playlist may
  use.
- **Sound for streams, on macOS:** with `--media=stream`, HLS streams can be
  heard. `m` mutes, `-` and `=` change the volume, and a page's own `muted` and
  `volume` count too. The status line says why when there is no sound. New gate
  `sound` (`--sound off|on`): on in glynx, off in every ntbrowser profile.
  `--sound-delay` adjusts sound to a slower or faster terminal. A second
  sandboxed helper, `ntbrowser-sound`, plays it; it reaches the sound output and
  nothing else. It is in the macOS archives and the Homebrew cask, and must stay
  beside the other programs. Files, and Linux, are still silent.
- **Video in the page:** a `<video>` plays in its own place, also inside an
  iframe, while the page around it can be scrolled, searched and used. Enter
  shows it in the whole window and back, Esc stops it, Tab gives the keys to the
  page, and a click pauses and resumes. Links to videos still fill the window.
- **Size and poster of a video:** CSS sizes a `<video>` by the rules for images,
  `object-fit` included, except that `fill` does not stretch the picture. Before
  it plays, its `poster` gives the size, else its `width` and `height`
  attributes, else 16:9 at 300 pixels. Posters load like images, under the same
  gates and limits. A video without one shows a play mark.
- **Page script can offer a video:** `<video>` elements report what the player
  does, and `play()` works while a page handles a real click, Enter or Space.
  Nothing else in a page starts a video: not `autoplay`, a timer or a key
  listener.
- **ES modules:** `<script type="module">`, `import` and `export`, `import()`,
  `import.meta.url`, top-level `await` and import maps work, under the same
  script gates, integrity checks and size limits as other scripts. `nomodule`
  fallbacks are skipped. A static `import` or `export … from` also loads JSON
  `with { type: "json" }`. A page can read what it imports, so a module or JSON
  from another site needs that site's consent (CORS), as in browsers, and so
  does each redirect. A sandboxed frame needs `Access-Control-Allow-Origin: *`,
  also from its own site. CSS modules and attributes on `import()` are not
  supported yet.
- **Iframes** are as large as their box on the page, up to 1920×1200 pixels
  instead of 1024×768, and follow it when it changes. They get more script time,
  listeners and CSS rules, never more than their page, and may load their own
  address again without a question, once in 5 seconds.
- **Iframes by keyboard:** Tab stops at an iframe, Enter goes in, Tab moves
  through its buttons, checkboxes and videos, and Esc returns.
- **Fix:** a click on an iframe or a video was often lost when the page was
  repainted between press and release. In an iframe that moved all the time, no
  click worked.
- After a question is closed without a yes, scripts have to wait a second before
  they can ask another, so that Enter never answers one you have not read.
- Add `ResizeObserver`, `FormData`, `Element.closest`, `Node.contains`,
  `window.innerWidth` and `window.innerHeight`.
- Video frames have at most 1600×900 pixels, which the terminal enlarges.
  Large windows show more frames per second.
- While you search, the status line shows the text and the keys.
- An iframe paints no faster than its page shows it, so several large ones that
  move all the time stay within the heap budget.
- **Fix:** page script could start a video by submitting a form or changing
  `location`. Such a response is now refused unread.
- **Fix:** clicks on a page's links did nothing after a video, a cancelled
  download or a file that can't be displayed, until another page was loaded.
- **Fix:** in a large window, video looked frozen while it played, and moved
  only when paused. Each frame now waits until the one before it is on screen,
  and frames that come too fast are skipped.
- **Fix:** over a slow connection, a terminal's reply could arrive in pieces, and
  the rest of it was taken for typed keys, which could open the search.
- The help line says `Space resume` while a video is paused.
- Esc stops any navigation from its start. Before, it was ignored until the
  server had answered.
- A connection that died while the computer slept or changed networks is
  noticed within 10 seconds.
- Opening another address closes a playing video at once. Before, the new page
  loaded unseen beneath it.
- Playback times over an hour show hours.
- Building the media helper needs Go 1.27.
- **Fix:** an external `<script src>` in the page's HTML fires `load` once it
  has run, or `error` when it could not be fetched or was refused. Before, only
  scripts that the page inserted did.
- **Fix:** an uncaught error in a script, module, timer or animation frame, and
  a script's syntax error, fire `error` at `window`. `preventDefault()`, or
  `return true` from `window.onerror`, keeps it out of the console. For
  another site's script that isn't shared with every site, the page sees only
  "Script error."
- Page script can change `document.title`, and the status line follows.
- `--diagnostics` says what to do when its file already exists.
- The JavaScript engine is now Sobek, Grafana's fork of goja, which adds ES
  modules.
- Update nthtml to v0.12.0, ntvideo to v0.12.1, ntmediabox to v0.8.0, nttypeset
  to v0.6.1, ntpicture to v0.4.0 and Bubble Tea to v2.4.2. Reading mode
  (`--chunked`) now draws combining accents over their letters, and
  right-to-left text of several styles in its order. Mermaid sequence and class
  diagrams look more like those of mermaid.js.
- **Fix:** a page's script could freeze the browser by reading a very long
  address made of `@` signs. Addresses are also read as the web's current
  standard says, with whatwg-url v0.9.2.
- Building from source, and using the packages, needs Go 1.27.
- **Release archives** have a signed build provenance attestation. Check one
  with `gh attestation verify <archive> --repo NimbleTerminal/ntbrowser`.

## v0.5.1 (2026-12-16)

This is the first published release since v0.3.1. It includes the v0.5.0 work
recorded in CHANGELOG.md: Web Crypto, streams and text, templates and
fragments, hydration markers, dataset and an open shadow root, computed style
on `html` and `body`, `srcset` and `sizes`, inline SVG, click and scroll
retention, a 250 ms glynx script slice, OSC 7501 and `--log`, and the nthtml
v0.10.0 renderer. It also includes the v0.4.0 work: inline and display MathML,
stylesheet UTF-8 handling, and media-query updates when a resize starts
rendering.

- Keep a `)` inside a quoted `url()` when scanning an `@import`.
  `@import url(")")` fetches `)`.
- Adopt nthtml v0.10.1. A space after `@` is not an at-keyword, and a `;`
  inside `[]` does not end an `@import`.

## v0.5.0 (2026-12-15)

This release runs more of a scripted page in glynx, and keeps the reader's
place when a restyle or scripted scroll repaints the page. It includes the
v0.4.0 work: inline and display MathML, stylesheet UTF-8 handling, and
media-query updates when a resize starts rendering.

- **Web Crypto:** secure documents expose `crypto.subtle` and
  `crypto.randomUUID()`. `isSecureContext` follows the document URL and its
  frame ancestors. Supported algorithms are SHA-1/256/384/512, HMAC,
  AES-CBC/CTR/GCM/KW, RSA-OAEP/PSS/PKCS1-v1_5, ECDSA and ECDH on
  P-256/384/521, Ed25519, X25519, HKDF, and PBKDF2, with raw, JWK, SPKI, and
  PKCS8 key formats. Glynx draws `crypto.getRandomValues()` from the operating
  system, including runs with `--seed`. An explicit nonzero ntbrowser seed
  still replays random fills and UUIDs.
- **Streams and text:** a page can construct a bounded default `ReadableStream`.
  `fetch` exposes the response body as `Uint8Array` chunks; `text()` and
  `json()` share that consumption. `TextEncoder` encodes UTF-8.
  `TextDecoder` decodes UTF-8, UTF-16LE, and UTF-16BE. `atob` and `btoa`
  share the codec size limit.
- **Templates and fragments:** `template.content`, `createDocumentFragment()`,
  `cloneNode()`, `importNode()`, and `adoptNode()` stay inside the page's DOM
  budgets. `innerHTML` replacement stays transactional. Fragment scripts and
  handler attributes stay inert.
- **Hydration:** HTML comments used as hydration markers remain visible to
  script and are omitted from the rendered page. `element.dataset` reflects
  `data-*` attributes. An element can attach one open shadow root, which is
  enough for a `route-announcer`. `getSelection()` returns one empty selection
  so a keyboard listener can read it; the terminal's own selection is unchanged.
- **Computed style:** `getComputedStyle` on the document element and `body`
  reads the last committed renderer snapshot, including a shared `:root, :host`
  rule. Other elements still report no computed value.
- **Images and SVG:** an `img` with `srcset` and `sizes` selects a width or
  density candidate from the viewport and device scale, and the page presents
  that URL. An unsupported list falls back to `src`. `<picture>` is not
  selected. Inline SVG inserted by a script renders in form feedback.
- **Clicks and scroll:** a link click survives a hover restyle, and a scripted
  `scrollTo` moves the page. A button click stays on the element that was
  pressed when a repaint arrives between press and release. A new page starts
  at the top; a same-page repaint keeps scroll and zoom.
- **Script budget:** glynx allows 250 ms per JavaScript entry. ntbrowser stays
  at 50 ms. A watchdog interrupt names the script that was running.
- **Navigation status and log:** `--program-status` reports OSC 7501 progress
  and is on in glynx. `--log` records navigation starts, final URLs, POST
  response status and content type, and browser and script errors, without
  query strings or fragments.
- **Renderer:** adopt nthtml v0.10.0, nttypeset v0.4.0, ntpicture v0.3.1,
  ntsvg v0.7.0, ntmediabox v0.3.0, ntconfine v0.4.0, and ntvideo v0.7.0, on
  Go 1.26.12. Both modules use upstream Bubble Tea v2.3.0 and the optimized
  ultraviolet renderer. Deep MathML layout and grapheme-cluster TTY wrapping
  come along with nthtml v0.9.0. Host-intercepted fragment activation,
  computed style beyond `html` and `body`, content-type image decoders,
  CSS `:active`, and `@font-face` loading are not wired.
- **Development:** fuzz stylesheet `@import` scanning, `url()` absolutizing,
  responsive image selection, bounded `innerHTML`, and URL resolution.
  Benchmark stylesheet admission, image selection, and a bounded page render.

## v0.4.0 (2026-12-01)

- Render inline and display MathML with nthtml v0.8.0 in ntbrowser and glynx, including stacked
  fractions in the graphics and TTY views. Preserve MathML fragment parsing
  when scripts update equations through `innerHTML`.
- Update the media helper to ntvideo v0.6.0 and refresh Goja, the terminal
  libraries and golang.org/x/net on Go 1.26.11. On macOS the confined helper
  can read the system LibreSSL configuration file during libmpv startup.
- Handle malformed UTF-8 and Unicode `var()` queries during stylesheet
  admission and rendering with the nthtml CSS parser fix.
- Deliver media-query change events when a viewport resize starts rendering
  immediately, including resolution changes after a device-scale adjustment.
- Give behavioral example tests explicit script, animation and paint budgets so
  race instrumentation does not turn the RAF example into a watchdog test.

## v0.3.1 (2026-11-14)

- Keep browser-comparison captures waiting for the current frame when the paint
  worker cancels a superseded request before delivering its replacement frame.
- Separate the timer-cap regression from the script watchdog's execution-speed
  limit, preserving exact admission assertions under race instrumentation.

## v0.3.0 (2026-11-13)

This release restores detail in SVG logos, adds local Chrome/glynx comparison
reports, and expands declarative disclosure and popover support.

- **SVG rendering:** preserve even-odd holes in compound paths, including the
  Rust blog logo, using oksvg v0.1.7 and the rasterx v0.1.1 fork. The fix works
  with published dependencies; no local workspace is required.
- **Comparison tooling:** add `task compare -- --out DIR URL` to capture Chrome
  and the glynx loop at the same CSS viewport. Local reports include screenshots,
  pixel differences, geometry and diagnostics, plus image crops matched by
  resource URL to help distinguish image detail from page-layout differences.
- **Disclosures and popovers:** add live named-details exclusivity, summary
  activation, reflected open state, and `:open`/`:popover-open` DOM queries and
  element `matches()`. Add private popover state, show/hide/toggle methods,
  declarative buttons/commands, cancelable beforetoggle and bounded asynchronous
  toggle delivery. These local actions confer no navigation or trusted activation.
- **Renderer integration:** adopt nthtml v0.7.0 and pass immutable popover state
  to CSS and chunked rendering. Closed popovers stay hidden; shown popovers
  render in flow and receive `:popover-open` styling. Use bounded `@supports`
  evaluation and the renderer's parser for stylesheet rule admission, including
  nested selectors and cascade layers.
- **Media queries:** make CSS and `matchMedia` reduced-motion, hover and scripting
  answers reflect the same host state.
- **Usability coverage:** add pinned GOV.UK and WAI-ARIA APG fixtures with a
  reproducible survey of initial content, focus candidates and activation.
  The baseline documents remaining gaps, including content hidden by partial
  JavaScript enhancement; it is not a claim of complete widget support.
- **Dependencies:** update Go dependencies in both modules, including Goja,
  Lip Gloss, ntconfine, ntmediabox and ntpicture; regenerate third-party notices.
  Retain Go 1.26.11, the WASM-capable Bubble Tea fork and WHATWG URL v0.6.2
  (newer URL parser releases require Go 1.27 and a module-path migration).
- **Development:** provide an optional local SVG workspace template while normal
  tasks continue to use published dependencies with `GOWORK=off`. Consolidate
  test timeout handling around one generous give-up deadline per package.

Browser profiles and host-authority gates are unchanged. Rendering uses published
nthtml v0.7.0. Popovers have no top-layer or modal semantics, and ES modules
remain unsupported.

## v0.2.0 (2026-11-10)

This release adds `glynx`, a browsing-focused binary on the same engine, and
makes large real-world pages usable: more of the web platform for scripts,
HiDPI and wide terminals, and budgets sized for sites such as github.com and
yahoo.com. It builds on published nthtml v0.6.0.

**Adoption:** `ntbrowser`'s built-in profiles and defaults are unchanged;
`glynx` has its own browsing defaults (external scripts, frames, session
cookies and storage, larger budgets) that explicit profiles and flags replace.
Persistence is off unless `persist=file` (glynx default; `--safe` turns it
off). Releases are signed and notarized on macOS and published as a Homebrew
cask.

**Limits:** Still a reader and small-application runtime, not a full browser:
no ES modules or dynamic `import()`, no POST forms, classic scripts only, and
CSS is nthtml's supported subset.

- **glynx:** a second executable for everyday browsing, with an address/search
  prompt, its own key bindings, and a browsing profile; user guides for both
  binaries.
- **Display:** device scale for HiDPI terminals (`--scale`), full use of wide
  and tall terminals, automatic light/dark from the terminal background, CSS
  `:hover`, and link hover and press feedback.
- **Web platform:** `localStorage`, `matchMedia`, `crypto.getRandomValues` and
  `randomUUID`, `getElementsByClassName`, `:has()` in DOM queries, global event
  handler properties, and more accepted script MIME types and iframe sandbox
  tokens.
- **Bigger pages:** `--page-bytes`, `--images`, larger image, stylesheet and
  rule budgets in glynx, and a heap guard with a grace period so a transient
  spike no longer disables a page's scripts.
- **Networking:** one connection pool per session (a host is dialed once
  instead of once per fetcher) and a single same-origin rule used everywhere.
- **Persistence and inspection:** optional on-disk cookies and localStorage in
  owner-only files opened before the sandbox closes, and opt-in read-only
  devtools (`--devtools`, F12).
- **Hardening and tooling:** built with Go 1.26.11, which fixes ten
  standard-library vulnerabilities in 1.26.8's HTTP and TLS stack; per-page
  unpredictable random sources, six more
  fuzz targets, lint and vulnerability checks in CI, Linux and macOS CI gates,
  and release packaging for amd64 and arm64.

<details>
<summary>Full change notes</summary>

- Build with Go 1.26.11 (was 1.26.8). The new `task vuln` step found ten
  standard-library vulnerabilities reachable from the browser in 1.26.8
  (`net/http`, `crypto/tls`, `crypto/x509`, `net/textproto`,
  `mime/multipart`), all fixed by 1.26.10.

- `Model.Update` hands its five largest cases to `onPageLoaded`, `onFrame`,
  `onMouseRelease`, `onMouseWheel` and `onKey` (481 lines to 194), and the
  loop's `startRender` is three steps over one `frameJob`: snapshot on the VM
  goroutine, `renderFrame` on the worker, `commitFrame` back on the VM
  goroutine. Code moved verbatim; no behaviour change.
- A page's timers and animation callbacks belong to its `loop.Page`
  (`scheduled`) instead of the `Loop`: a new page starts with none and
  `dropPage` discards them in one place, where three sites used to reset
  them. No behaviour change.
- `jsvm.Sandbox` state is grouped per feature (mutations, frames, messages,
  events, resources, bindings) in embedded structs, and `Close` releases a
  group with one assignment instead of clearing some fifty fields by hand.
  `TestCloseReleasesEveryReference` fails for any reference `Close` leaves
  behind; it found eight that always were (the form hooks, the media query
  lists and four symbols), which kept the loop's closures and VM objects
  reachable from a closed sandbox.
- `loop.Config.PaintDeadline` (default 2 s, unchanged) bounds a layout or
  band paint. The HiDPI and wide-terminal tests paint rasters large enough
  to miss two seconds under the race detector on a loaded machine; they now
  set a generous deadline.
- More tests around the process boundary: inside the sandbox, state and
  diagnostics files come only from inherited descriptors; state files are
  owner-only regular files (no symlink, no directory); the cookie persister
  coalesces writes and survives a failing disk; `Run`'s exits before the
  terminal; and the macOS path when `sandbox-exec` is unavailable. A
  sandboxed start that lacked the cookie descriptor leaked the storage
  descriptor it had already wrapped; it is now closed.
- Four tests no longer depend on a fixed sleep being long enough: the style
  timeout, rule-budget document order, in-flight cap and localStorage sink
  failure tests now wait on the event they are about.
- Six more fuzz targets beside the DOM round trip, all run by `task fuzz`:
  `Set-Cookie`/`document.cookie` parsing, cookie and localStorage snapshot
  files, profile JSON, the state-file reader and the CSS rule counter
  (checked against nthtml so it never under-counts). The cookie target found
  that a restored cookie file rewrote an unset SameSite as Default; a
  snapshot now restores to itself, and a file can no longer restore a
  `SameSite=None` cookie without `Secure`, which `Set` already refused
  (`TestRestoreRefusesSameSiteNoneWithoutSecure`).
- `task lint` (golangci-lint, `.golangci.yml`) and `task vuln` (govulncheck)
  run in both modules and are part of `task ci`. The tree is clean under
  both on macOS and Linux; the findings fixed on the way were style only,
  plus a dead `sysKill` constant left from the helper's move to ntmediabox.
- Internal API cleanup, no behaviour change. `app.New` takes an
  `app.Options` struct in place of ten `Set*` calls (`SetMedia` remains: it
  needs the running program); the `file:` reader is `Options.OpenLocal` on
  the model instead of a package global set by `app.SetLocalReader`.
  `browsercmd.Run` takes a `Binary` (`browsercmd.NTBrowser`,
  `browsercmd.Glynx`) carrying the per-binary defaults that three
  `command == "glynx"` checks used to select. Optional trailing bools are
  gone: navigation takes a `reach` (origin, allowlist, any), `admit` takes
  the `loop.NavigateMsg`, and `loop` form submission takes a `submission`
  source (`TestOptionsRespectProfileGates`, `TestLocalReaderIsPerModel`,
  `TestBinaryDefaultsDriveFlags`).
- One same-origin predicate. `origin.Same` (scheme, host, effective port;
  `origin.OfURL` serializes it) replaces five separate implementations in
  `app`, `netpolicy` and `cookies` that disagreed on default ports and host
  forms. Under `navigate=confirm` a link to `https://host:443/` from
  `https://host/` no longer asks as if it left the site. URLs that are not
  HTTP(S), carry credentials or have no host are same-origin with nothing
  (`TestSame`, `TestConfirmTreatsDefaultPortAsSameOrigin`).
- The status line carries a kind with its text (`app.status`). Which message
  a frame may replace and how a line is coloured used to be decided by
  matching the text's prefix (`[error] `, `load failed:`, `render:` …) in
  five places; both now follow from the kind, so text that merely looks like
  a failure gains no priority or styling. No visible change
  (`TestStatusKindNotTextDecidesPriorityAndStyle`).
- Reuse connections across a session. Every fetcher used to build its own
  HTTP transport: the navigation, the page, its subresources and each
  external script or frame dialed and handshook separately, so a page with
  thirty scripts on one CDN made thirty TLS handshakes. Fetchers now dial
  through one `netpolicy.Pool`; admission is unchanged and still evaluated
  per request, and policies with and without `--allow-private` keep separate
  transports so an unvetted connection is never handed to a vetted policy.
  `Policy.Allowed` answers admission without building a fetcher
  (`TestDerivedScriptFetchersReuseConnection`, `TestPoolSharedAcrossFetchers`,
  `TestPoolSeparatesPrivateConnections`, `TestSessionPoolSharedByNavigationAndSubresources`).

- Add a device scale (`--scale auto|1..4`). A HiDPI terminal reports cells
  twice as large as a 1x display, and glynx laid pages out at one CSS pixel
  per device pixel, so on a retina terminal every page was twice as wide and
  half as tall as in a browser and its text tiny. `auto` picks a whole factor
  from the cell height (16 px per factor: 1x up to 23 px, 2x to 39 px, then
  3x, 4x); the page is laid out at the device width divided by it, rounded
  up so the band is cropped rather than stretched, and painted at that scale.
  Scripts see it as `window.devicePixelRatio`, in `resolution` and
  `-webkit-device-pixel-ratio` queries, and in a CSS-pixel viewport height
  (`TestHiDPICellsLayOutAtDeviceScale`, `TestSetScaleReachesScripts`,
  `TestDevicePixelRatioFollowsScale`, `TestScaleFlag`).

- Fill the terminal at every size. A terminal wider than the Kitty
  placeholder grid (297 columns) showed no page at all, because the
  transport refuses a placement it cannot address; the viewer now spans at
  most `nthtml.MaxKittyPlaceholderCells` columns and the page is laid out at
  exactly that width (the layout ceiling follows `document.MaxWidth`,
  8192 px, so HiDPI cells fit). A page shorter than the terminal pulled the
  status and help lines up under it, leaving the rest of the window empty;
  the view now keeps the terminal's height, with the rows below a short page
  in the page's canvas colour (`TestWideTerminalStaysWithinKittyPlaceholderGrid`,
  `TestShortPageKeepsStatusLinesAtBottom`).

- Add `getElementsByClassName` on documents and elements (every listed
  class must match; a static array). hn.js stopped at it once its top-level
  `onclick` declaration was accepted.

- Define the global object's event handler accessors (`onclick`, `onload`,
  …) as configurable, so a page's top-level `function onclick() {}` (hn.js)
  shadows the accessor as it does in a browser instead of throwing "Cannot
  redefine global function".

- Accept every JavaScript MIME type essence for scripts, including the
  legacy `application/x-javascript` that duckduckgo.com and Adobe Launch
  still serve; add `URL` and `URLSearchParams` (WHATWG parsing and
  form-urlencoded serialisation, linked `searchParams`, 4096 pairs / 1 MiB
  bounds, no network); set `document.currentScript` while a parser-inserted
  script runs; and add `document.write`/`writeln` as a bounded fragment
  insertion after the running script (scripts inert, one warning), with
  inert `open`/`close`. duckduckgo.com's home page threw three TypeErrors
  and loaded none of its chunks.

- Add `window.matchMedia` with live `matches`, `change` events on resize or
  color-scheme switch, width/height, `prefers-color-scheme`, orientation,
  hover/pointer, reduced-motion and resolution features, and a 256-list cap.
  yahoo.com picks its dark theme in script through
  `matchMedia('(prefers-color-scheme: dark)')` and stayed light without it.
  With nthtml v0.6.0 applying CSS `fill` to inline SVG roots, its search
  button's magnifier paints too.

- Add `--images` (glynx 256, ntbrowser 64, up to 1024) for distinct images
  per page; the per-page pixel budget is unchanged. Skip a script whose
  syntax Goja has not implemented ("Async generators are not supported
  yet") with a warning instead of a page error, as for module syntax. With
  nthtml v0.6.0's larger declaration budget, yahoo.com's front page now
  keeps its stylesheets and its thumbnails.

- Add `--page-bytes` (glynx 4 MiB, ntbrowser 1 MiB, 64 KiB to 8 MiB) for a
  page's HTML body and the DOM built from it; the loop raises nthtml's input
  cap to DOM plus host CSS within its 16 MiB ceiling. yahoo.com's front page
  is over 1 MiB of HTML and was refused with "response too large".

- Follow the terminal's background for the page's color scheme:
  `--color-scheme auto` (the default) asks the terminal for its background
  and lays the page out with `prefers-color-scheme: dark` and the dark branch
  of `light-dark()` on a dark terminal; `light` and `dark` force one, and the
  loop re-flows when the scheme changes. Together with nthtml v0.6.0's
  CSS nesting, `light-dark()`, logical properties, grid `justify-self`, spec
  fr sizing, hairline borders and implied `</p>`, fallthrough.fm renders its
  dark theme, header rules, tagline separator, hidden skip link and
  right-aligned nav as Safari does.

- Fix a podcast front page (fallthrough.fm) disabling its own scripts with
  "heap budget exceeded": the painted band was a pixel or two larger than the
  Kitty raster, so ntpicture resampled every frame through a kernel scaler
  whose scratch buffer is 32 bytes per pixel (hundreds of MiB on a HiDPI
  screen), the first band was painted at glyph resolution and upscaled
  tenfold, and the band was unbounded up to 283 rows. The band is now bounded
  to two screens of terminal pixels (one above 4 Mpx viewports), the first
  band is painted at the probed cell size, and nthtml v0.6.0 hands the
  transport an exact-size band. Replayed peaks fell from 366 MiB to 122 MiB
  on a 1800×1200 terminal and from 1007 MiB to 166 MiB at 3960×2520.

- Give the heap guard a one-second grace: a process heap still above the
  budget after collection warns and schedules a host recheck instead of
  disabling scripting at once, and only a heap still over budget at the
  recheck disables the page. The host's own frame encoding can no longer
  kill a healthy page; a retained allocation bomb is still dropped. The
  sandbox host interface gains the private, page-bound `Later` hook.

- Add user guides for both binaries, `docs/glynx-guide.md` and
  `docs/ntbrowser-guide.md` (keys, address entry, profiles, what is kept
  between runs and where, `--safe`, resetting state, diagnostics), linked from
  the top of the README. Correct the README passages that still described
  glynx as memory-only after persistence landed.

- Render GitHub's header buttons at full width with nthtml v0.6.0
  renderer, which now sizes grid tracks from their items: Notifications, Fork,
  Star and the branch selector no longer clip or overlap their labels.

- Accept the iframe sandbox tokens `allow-forms`, `allow-popups` and
  `allow-modals` as inert instead of refusing the frame; child frames have
  none of those capabilities, so nothing is granted. Other tokens still fail
  closed.

- Accept `:has()` and tag/id/class compounds in DOM queries: `pre:has(code)`
  (gloss's docs), `div:has(> p a)`, `div.box`, `a#top.active`. `:has()` takes
  one descendant chain with an optional leading `>`, once per compound and
  never nested, and a query fails past one million visited nodes inside such
  searches instead of running quadratically. Other pseudo-classes and sibling
  combinators are still rejected.

- Add `window.localStorage` behind a new `local-storage` gate (`off`, `on`)
  with the session storage quotas, and a `persist` gate (`off`, `file`) that
  keeps cookies with an expiry and `localStorage` across runs. Glynx defaults
  to both, as a daily driver should stay signed in: two owner-only files under
  `$XDG_DATA_HOME/glynx/` (or the platform data directory), opened before
  lockdown like the diagnostics file and granted as literal paths on macOS,
  loaded at start and rewritten in place from coalesced snapshots. `--safe`
  (or `--persist=off`) makes a run memory-only, `--state-dir` picks the
  directory, and ntbrowser stays memory-only with `localStorage` off. Child
  frames keep storage disabled. Gloss's docs site, which threw on
  `localStorage`, now runs its theme script.

- Let glynx load page images of up to 8 MiB each (README demo GIFs exceeded
  the 1 MiB cap on every GitHub visit), through a new `--image-bytes` budget
  (1024..16 MiB; ntbrowser keeps 1 MiB). netpolicy gains a separate image body
  cap so stylesheets, scripts and documents keep their limits, and the
  subresource loader decodes rasters under the configured cap with the same
  4096 px / 4 Mpx checks; the 16 Mpx page budget is unchanged.

- Render GitHub's inline octicons in place with the nthtml v0.6.0 renderer:
  icon-sized SVGs flow with their text and are budgeted apart from the
  32-diagram count, so repository pages no longer fall back to `[SVG: …]`
  labels, and images inside `visibility: hidden` panels (GitHub's closed
  mega-menus) are no longer painted. The loop's diagram-budget fallback is
  unchanged and still covers full-size diagrams.

- Stop three uncaught errors seen on a Symfony/Stimulus podcast site. DOM
  queries accept CSS attribute value selectors (`=`, `~=`, `|=`, `^=`, `$=`,
  `*=`, quoted or identifier values; es-module-shims probes
  `script[type=esms-options]`) and comma-separated selector lists of up to
  eight groups, within the existing selector bounds. The
  sandbox defines an inert `window.history` (page-local `state`, `length` 1,
  no navigation) and legacy `performance.timing`/`performance.navigation` at
  the coarse time origin with empty `getEntries*()` results, which Cloudflare's
  analytics beacon reads unguarded. `HTMLScriptElement.supports()` reports
  classic, module and import-map scripts as recognized so pages skip
  es-module-shims, which cannot run here, and a script that stops on a
  design-excluded global (`XMLHttpRequest`, `WebSocket`, `Worker`,
  `WebAssembly`, shared memory) is reported as a `warn`-level browser gap
  instead of a page error. No new host authority or clock precision.

- Give each page its own unpredictable random source: `Math.random`,
  `crypto.getRandomValues` and `crypto.randomUUID` now draw from a ChaCha8
  generator keyed from the operating system per sandbox (`jsvm.RandomSource`),
  replacing the fixed-state xorshift that repeated the same sequence every run
  and was shared by all pages and frames. `--seed n` keeps determinism for
  replays and tests by handing every page and frame one reproducible sequence.

- Define `crypto.getRandomValues` and `crypto.randomUUID` in the script
  sandbox, so Go's `wasm_exec.js` loader and other scripts that require
  `globalThis.crypto` no longer abort with an uncaught error (seen on gloss's
  web terminal frame). Both draw from the sandbox's host-replaceable random
  source behind `Math.random`, per design decision 10, so replays stay
  deterministic and reader-mode scripts still get no CSPRNG. Integer typed
  arrays only, 65,536 bytes per call, in-place fills of the view's own bytes;
  `crypto.subtle` stays absent for honest feature detection.

- Report a classic script that reaches for a dynamic `import()` (SvelteKit and
  Vite bootstraps, for example) as a skipped unsupported feature, in a `warn`
  status line naming the script, instead of a `SyntaxError` blaming the page.
  Goja has no ES module loader; `type="module"` scripts were already skipped
  by type. Genuine syntax errors keep their reports and the script budgets are
  unchanged.

- Probe the terminal's Kitty graphics support at program start, through one
  terminal session shared by every page viewer and media picture, so discovery
  finishes while the first page loads. In a terminal that identifies itself as
  Kitty-capable (rex, kitty, ghostty, WezTerm, …) the first frame waits for the
  reply, bounded by ntpicture's 250 ms probe timeout, instead of painting
  glyphs and switching a moment later. Unidentified terminals still paint at
  once. The session closes on shutdown after the pictures.

- Render GitHub's repository sidebar beside the README and keep narrow page
  layouts readable, using the nthtml v0.6.0 renderer's fixed-width intrinsic
  sizing, 4,096 custom properties per element, `calc()` width media ranges,
  column flex minimum heights and clipped alt text in sized image boxes. No
  ntbrowser budget or gate changes.

- Apply CSS `:hover` in the default CSS viewer using presented-frame hit tests
  and generation checks. Coalesce worker renders under the existing frame
  pacing and deadline; pages without hover rules avoid pointer-driven reflows.

- Enable full pointer-motion reporting for viewer link hover/press feedback.
  The nthtml v0.6.0 renderer supplies cyan hover and amber pressed outlines
  without changing navigation permissions or DOM/frame dispatch gates.

- Admit up to 32,768 CSS rules in glynx now that the nthtml v0.6.0 renderer
  evaluates cascade-layer blocks. Keep ntbrowser's 4,096-rule default and
  existing selector-work, stylesheet-byte and script-mutable DOM limits.

- Give glynx bounded host-only stylesheet storage (4 MiB), up to 64 sheets and
  1 MiB per sheet plus 16,384 rules, configurable with stylesheet flags. Keep script-mutable DOM
  limits and ntbrowser defaults unchanged; match the renderer byte ceiling to
  the combined allowance and retain network/selector gates.

- Give glynx a 512 MiB process-heap budget while retaining ntbrowser's 256 MiB
  default. Add `--heap-budget-mib` (64–2048) and record the effective budget in
  diagnostics; the post-GC guard and all resource/authority gates remain active.

- Handle Ctrl+C before all focused UI and page input, including page search.
  A second press during graphics shutdown quits immediately.

- Confirm heap pressure after garbage collection before disabling scripting,
  avoiding shutdown caused only by transient renderer/navigation allocations.
  Preserve the 256 MiB default and report process-wide bytes and budget.

- Keep SVG-heavy pages readable when nthtml reaches its diagram budget by
  falling back to labels/source under the existing render limits. Add Alt+C
  to copy the complete status/error message through the clipboard gate.

- Add opt-in read-only devtools (`--devtools`, F12) to both commands, with a
  transport-independent versioned inspection API, owner-loop runtime/DOM/policy
  snapshots, and bounded console/network events. Add `-d FILE` for diagnostics.
  Remote listeners, code evaluation and breakpoints remain unavailable.

- Add `glynx`, a browsing-focused executable sharing ntbrowser's engine and
  sandbox startup. Its profile enables public script/frame admission and
  memory-only session state without per-site command-line grants. Add Lynx-style
  navigation and address/search input; retain ntbrowser's existing defaults,
  network vetting and same-origin DOM isolation. Build and package both browser
  executables with the shared media helper.

- Add mandatory macOS signing/notarization and stable Homebrew cask publishing
  alongside verified Linux/macOS release archives containing both browsers and their media helper.

- Add Linux/macOS CI gates and release packaging for amd64/arm64. Archives
  contain both browsers and their media helper and their license notices, with SHA-256 checksums.
  Version tags publish after source checks and archive verification; manual
  dispatch can package an existing tag without moving it.

</details>

## v0.1.0 (2026-11-05)

- Initial release of `nimbleterminal.dev/ntbrowser`, a terminal reader and
  non-JIT web runtime using nthtml and a hardened Goja interpreter. Bounded DOM
  mutation, script time slices and heap budgets, timers, animation frames, and
  coalesced reflow support small interactive pages. Source maps are disabled;
  page-controlled terminal text is sanitized.
- Network admission through `netpolicy`: HTTP(S), origin/host gates, DNS-resolved
  address vetting, redirect checks, bounded bodies, and no cookies or environment
  proxy settings. Navigation supports `-nav off|free|allowlist|confirm`, `-allow`,
  and the development-only `-allow-private` override.
- Stylesheets, CSS `@import`, raster/SVG images, and CSS backgrounds through
  `subres`, controlled by `-subresources`. Mixed-content blocking and byte,
  pixel, rule, request, and concurrency budgets bound subresource loading.
- Interactive forms: ordered keyboard focus, text and textarea editors, select
  choosers, and checkbox/radio controls. GET submission uses the navigation
  policy; POST submission and filled-in password fields are refused.
- Frozen `locked`, `reader`, and `browse` profiles via `profile` and `sandbox`:
  `-profile`, `-profile-file`, and `-show-profile` expose policy and effective
  enforcement. macOS uses sandbox-exec; Linux uses Landlock and seccomp.
  Required enforcement fails when unavailable; best-effort reports checked gates.
- Top-level HTML, text, images, and GIF/WebP animation routing through `content`.
  `-scripts`, `-fetch`, `-clipboard`, `-media`, and `-max-media-bytes` control the
  relevant capabilities. `-external-scripts` remains an alias for
  `-scripts external`; `-width`, `-slice`, and `-seed` configure rendering and
  script execution.
- Opt-in, click-to-play video with `-media video`: the separate
  `cmd/ntbrowser-media` helper uses ntconfine, ntmediabox, and ntvideo for
  OS-confined software decoding without audio. The host links no native code,
  starts the helper before lockdown, enforces the media byte budget, rejects
  stale frames after seeks or replacement, and terminates and reaps the helper.
- Scroll-preserving reflow, link activation, navigation history, and stable
  Kitty image IDs with compressed frames. CJK fallback fonts are included via
  `ntfonts/cjk`; build with `-tags nocjk` to omit them.
- Published dependency pins, including nthtml v0.2.3 and nttypeset v0.1.9,
  require no sibling library checkouts. Acceptance examples, native tests,
  a JS/WASM compile gate, and generated third-party notices cover the build.
- Dual licensing under
  `AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial`;
  see `LICENSE` and `LICENSE-COMMERCIAL.md` for the terms.
