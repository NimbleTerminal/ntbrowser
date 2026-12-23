module nimbleterminal.dev/ntbrowser

go 1.26.12

require (
	charm.land/bubbles/v2 v2.2.2
	charm.land/bubbletea/v2 v2.3.0
	filippo.io/edwards25519 v1.2.0
	github.com/charmbracelet/x/ansi v0.12.1
	github.com/cloudflare/circl v1.6.5
	github.com/go-jose/go-jose/v4 v4.1.9
	github.com/grafana/sobek v0.0.0-20261214135830-32fe722227d3
	github.com/nlnwa/whatwg-url v0.6.2
	github.com/spf13/pflag v1.1.0
	golang.org/x/image v0.49.0
	golang.org/x/net v0.65.0
	golang.org/x/sys v0.51.0
	nimbleterminal.dev/ntconfine v0.4.0
	nimbleterminal.dev/ntfonts v0.3.1
	nimbleterminal.dev/ntfonts/cjk v0.3.1
	nimbleterminal.dev/nthtml v0.10.1
	nimbleterminal.dev/ntmediabox v0.5.0
	nimbleterminal.dev/ntpicture v0.3.1
	nimbleterminal.dev/nttypeset v0.4.0
)

require (
	charm.land/lipgloss/v2 v2.1.1 // indirect
	github.com/NimbleMarkets/oksvg v0.1.7 // indirect
	github.com/alecthomas/chroma/v2 v2.27.0 // indirect
	github.com/atotto/clipboard v0.1.4 // indirect
	github.com/bits-and-blooms/bitset v1.30.0 // indirect
	github.com/charmbracelet/colorprofile v0.4.3 // indirect
	github.com/charmbracelet/ultraviolet v0.0.0-20261204153200-39a299002c94 // indirect
	github.com/charmbracelet/x/term v0.2.2 // indirect
	github.com/charmbracelet/x/termios v0.1.1 // indirect
	github.com/charmbracelet/x/windows v0.2.2 // indirect
	github.com/clipperhouse/displaywidth v0.11.0 // indirect
	github.com/clipperhouse/uax29/v2 v2.7.0 // indirect
	github.com/dlclark/regexp2/v2 v2.14.0 // indirect
	github.com/go-sourcemap/sourcemap v2.1.4+incompatible // indirect
	github.com/go-text/typesetting v0.3.5 // indirect
	github.com/google/pprof v0.0.0-20261213200306-ca7c90aa472b // indirect
	github.com/lucasb-eyer/go-colorful v1.4.1 // indirect
	github.com/mattn/go-runewidth v0.0.33 // indirect
	github.com/muesli/cancelreader v0.2.2 // indirect
	github.com/rivo/uniseg v0.4.8-0.20261110175422-3a370411ca06 // indirect
	github.com/srwiley/rasterx v0.0.0-20261128054241-78f2104be592 // indirect
	github.com/xo/terminfo v1.3.1 // indirect
	github.com/zkrebbekx/go-mermaid v0.1.6 // indirect
	golang.org/x/sync v0.25.0 // indirect
	golang.org/x/text v0.45.0 // indirect
	nimbleterminal.dev/ntconfine/pkg/confine v0.4.1-0.20261215032301-16898ad98e11 // indirect
	nimbleterminal.dev/ntmediabox/pkg/mediabox v0.5.0 // indirect
	nimbleterminal.dev/ntsvg v0.7.0 // indirect
)

// Optimized terminal cell/Kitty renderer fork pending upstream adoption.
replace github.com/charmbracelet/ultraviolet => github.com/neomantra/ultraviolet v0.0.0-20261214174418-9b407e825b29

// Vector rendering fork used by nttypeset and ntsvg (same as nthtml).
replace github.com/srwiley/rasterx => github.com/neomantra/rasterx v0.1.1
