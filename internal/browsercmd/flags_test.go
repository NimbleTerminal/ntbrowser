// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

package browsercmd

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"testing"

	"github.com/spf13/pflag"
)

func TestGNUFlagsAndDynamicGate(t *testing.T) {
	for _, args := range [][]string{
		{"--dynamic-code=on", "https://example.test/"},
		{"https://example.test/", "--dynamic-code", "on"},
		{"-dynamic-code", "on", "https://example.test/"},
	} {
		c, err := parseArgs(args)
		if err != nil || !c.Profile.AllowsDynamicCode() || c.Profile.Name != "browse+flags" || c.Start != "https://example.test/" {
			t.Fatalf("%v: %+v %v", args, c, err)
		}
	}
	for _, help := range []string{"--help", "-h", "-help"} {
		if _, err := parseArgs([]string{help}); !errors.Is(err, pflag.ErrHelp) {
			t.Fatalf("%s: %v", help, err)
		}
	}
	if _, err := parseArgs([]string{"--dynamic-code=maybe", "https://example.test/"}); err == nil {
		t.Fatal("accepted unknown gate value")
	}
	path := filepath.Join(t.TempDir(), "profile.json")
	if err := os.WriteFile(path, []byte(`{"base":"browse","dynamic-code":"on"}`), 0600); err != nil {
		t.Fatal(err)
	}
	for _, off := range []bool{false, true} {
		args := []string{"--profile-file", path, "https://example.test/"}
		if off {
			args = append(args, "--dynamic-code=off")
		}
		c, err := parseArgs(args)
		if err != nil || c.Profile.AllowsDynamicCode() == off {
			t.Fatalf("%+v %v", c, err)
		}
	}
}

func TestLegacyFlagsPreserveValuesAndSeparator(t *testing.T) {
	fs := pflag.NewFlagSet("test", pflag.ContinueOnError)
	fs.String("profile", "", "")
	fs.Bool("show-profile", false, "")
	input := []string{"-profile", "-show-profile", "-show-profile", "--", "-profile"}
	want := []string{"--profile", "-show-profile", "--show-profile", "--", "-profile"}
	if got := legacyLongFlags(fs, input); !reflect.DeepEqual(got, want) {
		t.Fatalf("%v", got)
	}
	if input[0] != "-profile" {
		t.Fatal("mutated caller arguments")
	}
}

func TestHelpExitsSuccessfully(t *testing.T) {
	previous := os.Args
	t.Cleanup(func() { os.Args = previous })
	for _, help := range []string{"--help", "-h", "-help"} {
		os.Args = []string{"ntbrowser", help}
		if code := runMain(); code != 0 {
			t.Fatalf("%s: exit %d", help, code)
		}
	}
}

func TestOptionalStartAddress(t *testing.T) {
	for _, args := range [][]string{nil, {"--profile=reader"}, {"--profile=locked"}} {
		c, err := parseArgs(args)
		if err != nil || c.Start != "" {
			t.Fatalf("empty start: %+v %v", c, err)
		}
	}
	if _, err := parseArgs([]string{"https://a.test", "https://b.test"}); err == nil {
		t.Fatal("accepted two addresses")
	}
}

func TestSoundFlags(t *testing.T) {
	c, err := parseCommandArgs(Glynx, []string{"--media=stream", "https://a.test/"})
	if err != nil || !wantsSound(c.Profile) || c.SoundDelay != 160 {
		t.Fatalf("%+v %v", c, err)
	}
	for _, args := range [][]string{{"--sound=off"}, {"--sound", "off"}, {"-sound", "off"}} {
		c, err = parseCommandArgs(Glynx, append(args, "--media=stream", "https://a.test/"))
		if err != nil || wantsSound(c.Profile) || c.Profile.Name != "glynx+flags" || c.Start != "https://a.test/" {
			t.Errorf("%v: %+v %v", args, c, err)
		}
	}
	if c, err = parseArgs([]string{"--sound=on", "--media=stream", "https://a.test/"}); err != nil || !wantsSound(c.Profile) {
		t.Errorf("%+v %v", c, err)
	}
	if _, err = parseArgs([]string{"--sound"}); err == nil {
		t.Error("--sound without a value")
	}
	if _, err = parseArgs([]string{"--sound=loud", "https://a.test/"}); err == nil {
		t.Error("an unknown value")
	}
	for delay, ok := range map[string]bool{"0": true, "400": true, "-1": false, "401": false} {
		c, err := parseArgs([]string{"--sound-delay=" + delay, "https://a.test/"})
		if (err == nil) != ok || ok && (strconv.Itoa(c.SoundDelay) != delay || c.Profile.Name != "browse") {
			t.Errorf("--sound-delay=%s: %+v %v", delay, c, err)
		}
	}
}
