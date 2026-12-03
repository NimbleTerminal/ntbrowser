module nimbleterminal.dev/ntbrowser

go 1.26.11

require (
	charm.land/bubbles/v2 v2.2.2
	charm.land/bubbletea/v2 v2.1.1
	filippo.io/edwards25519 v1.2.0
	github.com/charmbracelet/x/ansi v0.12.0
	github.com/cloudflare/circl v1.6.5
	github.com/dop251/goja v0.0.0-20261127213540-516d13cfa287
	github.com/go-jose/go-jose/v4 v4.1.9
	github.com/nlnwa/whatwg-url v0.6.2
	github.com/spf13/pflag v1.1.0
	golang.org/x/image v0.48.0
	golang.org/x/net v0.63.0
	golang.org/x/sys v0.50.0
	nimbleterminal.dev/ntconfine v0.2.0
	nimbleterminal.dev/ntfonts v0.3.1
	nimbleterminal.dev/ntfonts/cjk v0.3.1
	nimbleterminal.dev/nthtml v0.8.0
	nimbleterminal.dev/ntmediabox v0.2.0
	nimbleterminal.dev/ntpicture v0.2.0
	nimbleterminal.dev/nttypeset v0.3.0
)

require (
	charm.land/lipgloss/v2 v2.1.1 // indirect
	github.com/NimbleMarkets/oksvg v0.1.7 // indirect
	github.com/alecthomas/chroma/v2 v2.27.0 // indirect
	github.com/atotto/clipboard v0.1.4 // indirect
	github.com/bits-and-blooms/bitset v1.30.0 // indirect
	github.com/charmbracelet/colorprofile v0.4.3 // indirect
	github.com/charmbracelet/ultraviolet v0.0.0-20261125122737-8ed499892fb4 // indirect
	github.com/charmbracelet/x/term v0.2.2 // indirect
	github.com/charmbracelet/x/termios v0.1.1 // indirect
	github.com/charmbracelet/x/windows v0.2.2 // indirect
	github.com/clipperhouse/displaywidth v0.11.0 // indirect
	github.com/clipperhouse/uax29/v2 v2.7.0 // indirect
	github.com/dlclark/regexp2/v2 v2.14.0 // indirect
	github.com/go-sourcemap/sourcemap v2.1.4+incompatible // indirect
	github.com/go-text/typesetting v0.3.5 // indirect
	github.com/google/pprof v0.0.0-20261118010117-084b33a85f63 // indirect
	github.com/lucasb-eyer/go-colorful v1.4.1 // indirect
	github.com/mattn/go-runewidth v0.0.31 // indirect
	github.com/muesli/cancelreader v0.2.2 // indirect
	github.com/rivo/uniseg v0.4.8-0.20261110175422-3a370411ca06 // indirect
	github.com/srwiley/rasterx v0.0.0-20220730225603-2ab79fcdd4ef // indirect
	github.com/xo/terminfo v1.3.1 // indirect
	github.com/zkrebbekx/go-mermaid v0.1.6 // indirect
	golang.org/x/sync v0.25.0 // indirect
	golang.org/x/text v0.44.0 // indirect
	nimbleterminal.dev/ntconfine/pkg/confine v0.2.0 // indirect
	nimbleterminal.dev/ntmediabox/pkg/mediabox v0.2.0 // indirect
	nimbleterminal.dev/ntsvg v0.6.0 // indirect
)

// WASM-capable Bubble Tea pin required by the sandbox compile-only gate.
replace charm.land/bubbletea/v2 => github.com/neomantra/bubbletea/v2 v2.0.0-20261020122444-536722b0bdb6

// Vector rendering fork used by nttypeset and ntsvg (same as nthtml).
replace github.com/srwiley/rasterx => github.com/neomantra/rasterx v0.1.1
