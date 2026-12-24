// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

package browsercmd

import (
	"errors"
	"os"
	"testing"

	"nimbleterminal.dev/ntbrowser/app"
	"nimbleterminal.dev/ntbrowser/profile"
	"nimbleterminal.dev/ntbrowser/sandbox"
)

// sandboxedStart replaces how both helpers are found and started.
func sandboxedStart(t *testing.T, start func(path string) (*sandbox.Helper, error)) {
	t.Helper()
	was := helpers
	t.Cleanup(func() { helpers = was })
	helpers.mediaPath = func() (string, error) { return "/x/ntbrowser-media", nil }
	helpers.media = func(_ profile.Profile, path, _ string) (*sandbox.Helper, error) { return start(path) }
	helpers.soundPath = func() (string, error) { return "/x/ntbrowser-sound", nil }
	helpers.sound = start
}

// fakeHelper is a connection without a process.
func fakeHelper(t *testing.T) *sandbox.Helper {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.Close(); w.Close() })
	return &sandbox.Helper{Conn: w}
}

func TestGlynxStartsTheSpeakerOnlyForStreams(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want bool
	}{
		{[]string{"--media=stream"}, true},
		{nil, false},
		{[]string{"--media=video"}, false},
		{[]string{"--media=stream", "--sound=off"}, false},
	} {
		c, err := parseCommandArgs(Glynx, tc.args)
		if err != nil {
			t.Fatal(err)
		}
		looked := false
		sandboxedStart(t, func(string) (*sandbox.Helper, error) { return fakeHelper(t), nil })
		path := helpers.soundPath
		helpers.soundPath = func() (string, error) { looked = true; return path() }
		st := state{Config: c}
		conn, cleanup := startSound(&st, false)
		cleanup()
		if (conn != nil) != tc.want || looked != tc.want || st.SoundError != "" {
			t.Errorf("%v: %v, looked for %v, %q", tc.args, conn, looked, st.SoundError)
		}
	}
}

// Whatever is wrong with the speaker, the browser starts and only streams are
// silent: startSound has no error to return, and without a speaker the media
// session is one for pictures (app.TestSoundOffBytes).
func TestMissingSpeakerStartsAnyway(t *testing.T) {
	p, _ := profile.Builtin("glynx")
	if p.Enforcement != profile.EnforceBestEffort {
		t.Fatal("this test is about a profile that would run without confinement")
	}
	for name, tc := range map[string]struct {
		path, start error
		want        string
	}{
		"missing":    {path: errors.New("ntbrowser-sound is missing"), want: "ntbrowser-sound is missing"},
		"broken":     {start: errors.New("exec format error"), want: "ntbrowser-sound did not start: exec format error"},
		"unconfined": {start: sandbox.ErrUnavailable, want: "ntbrowser-sound can't be confined here"},
	} {
		t.Run(name, func(t *testing.T) {
			sandboxedStart(t, func(string) (*sandbox.Helper, error) { return nil, tc.start })
			helpers.soundPath = func() (string, error) { return "/x", tc.path }
			st := state{Config: config{Profile: p.WithStream()}, SoundFD: -1}
			conn, cleanup := startSound(&st, false)
			cleanup()
			if conn != nil || st.SoundError != tc.want {
				t.Fatalf("%v, %q", conn, st.SoundError)
			}
			if app.NewSpeaker(conn, 0, nil) != nil {
				t.Fatal("a speaker without a connection")
			}
			if err := st.carryConnections(); err != nil || st.SoundFD != -1 {
				t.Fatalf("%v, descriptor %d", err, st.SoundFD)
			}
		})
	}
}

func TestSoundErrorSurvivesReexec(t *testing.T) {
	p, _ := profile.Builtin("glynx")
	arg, err := encodeState(state{Config: config{Profile: p.WithStream(), SoundDelay: 250}, SoundFD: 8, SoundPID: 77})
	if err != nil {
		t.Fatal(err)
	}
	got, ok, err := decodeState([]string{arg})
	if err != nil || !ok || got.SoundFD != 8 || got.SoundPID != 77 || got.SoundError != "" || got.Config.SoundDelay != 250 || !wantsSound(got.Config.Profile) {
		t.Fatalf("%+v %v %v", got, ok, err)
	}
	if arg, err = encodeState(state{Config: got.Config, SoundFD: -1, SoundError: "ntbrowser-sound is missing"}); err != nil {
		t.Fatal(err)
	}
	if got, _, err = decodeState([]string{arg}); err != nil || got.SoundError != "ntbrowser-sound is missing" {
		t.Fatalf("%+v %v", got, err)
	}
	conn, cleanup := startSound(&got, true)
	cleanup()
	if conn != nil || got.SoundError != "ntbrowser-sound is missing" {
		t.Fatalf("%v, %q", conn, got.SoundError)
	}
}
