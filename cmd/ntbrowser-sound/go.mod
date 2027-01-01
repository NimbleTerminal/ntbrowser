module nimbleterminal.dev/ntbrowser/cmd/ntbrowser-sound

go 1.27.0

require (
	nimbleterminal.dev/ntaudio v0.3.0
	nimbleterminal.dev/ntbrowser v0.0.0
	nimbleterminal.dev/ntmediabox v0.8.0
)

require (
	golang.org/x/net v0.65.0 // indirect
	golang.org/x/text v0.45.0 // indirect
	nimbleterminal.dev/ntconfine v0.5.0 // indirect
	nimbleterminal.dev/ntconfine/pkg/confine v0.5.0 // indirect
	nimbleterminal.dev/ntmediabox/pkg/mediabox v0.8.0 // indirect
)

replace nimbleterminal.dev/ntbrowser => ../..
