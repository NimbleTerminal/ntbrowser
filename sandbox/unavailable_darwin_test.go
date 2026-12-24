// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

package sandbox

import (
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"

	"nimbleterminal.dev/ntbrowser/profile"
	"nimbleterminal.dev/ntconfine"
)

// When sandbox-exec cannot apply a policy, a required profile refuses to run
// and a best-effort one carries on unconfined; neither replaces the process.
func TestReexecWithoutSandboxExec(t *testing.T) {
	available := Available
	Available = func() bool { return false }
	t.Cleanup(func() { Available = available })
	p, _ := profile.Builtin("locked")
	if err := Reexec(p, "", "", []string{SandboxedArg}); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("required: %v, want ErrUnavailable", err)
	}
	p.Enforcement = profile.EnforceBestEffort
	if err := Reexec(p, "", "", []string{SandboxedArg}); err != nil {
		t.Fatalf("best-effort: %v", err)
	}
	if got := Probe(); got["files"] != "" || got["process"] != "" {
		t.Fatalf("Probe claims OS strength without sandbox-exec: %v", got)
	}
}

// The speaker helper is never started unconfined: StartSpeaker is not told of
// the profile, so best-effort changes nothing.
func TestSpeakerNeedsItsSandbox(t *testing.T) {
	available := Available
	Available = func() bool { return false }
	t.Cleanup(func() { Available = available })
	if h, err := StartSpeaker("/usr/bin/true"); !errors.Is(err, ErrUnavailable) {
		if h != nil {
			_ = h.Close()
		}
		t.Fatalf("%v, want ErrUnavailable", err)
	}
}

// The speaker helper may use the sound system and nothing else: no network, no
// folder of its own, no libraries but the system's.
func TestSpeakerPolicyIsNarrow(t *testing.T) {
	const path = "/Applications/x/ntbrowser-sound"
	pol := speakerPolicy(path)
	if want := (ntconfine.Policy{ExecPaths: []string{path}, Speaker: true}); !reflect.DeepEqual(pol, want) {
		t.Fatalf("%+v", pol)
	}
	text := ntconfine.HelperPolicy(pol)
	if !strings.Contains(text, "(deny default)") || !strings.Contains(text, "com.apple.audio.audiohald") {
		t.Fatal(text)
	}
	for _, line := range strings.Split(text, "\n") {
		if !strings.HasPrefix(strings.TrimSpace(line), "(allow") {
			continue
		}
		if strings.Contains(line, "network") || strings.Contains(line, "/opt/homebrew") || strings.Contains(line, "/usr/local") {
			t.Errorf("grants too much: %s", line)
		}
		if strings.Contains(line, "file-write") && !strings.Contains(line, "/dev/null") {
			t.Errorf("grants a write: %s", line)
		}
	}
}

// The helper's policy denies by default, grants no network, and writes
// nowhere but its media directory.
func TestHelperPolicyIsNarrow(t *testing.T) {
	policy := HelperPolicy("/Applications/x/ntbrowser-media", "/private/tmp/nt-media")
	if !strings.Contains(policy, "(deny default)") {
		t.Fatal("not deny-by-default:\n" + policy)
	}
	const config = "/private/etc/ssl/openssl.cnf"
	st, err := os.Lstat(config)
	wantConfig := err == nil && st.Mode().IsRegular()
	if strings.Contains(policy, `(literal "`+config+`")`) != wantConfig || strings.Contains(policy, `(subpath "/private/etc/ssl")`) {
		t.Fatal("unexpected LibreSSL config grant:\n" + policy)
	}
	for _, line := range strings.Split(policy, "\n") {
		if !strings.HasPrefix(strings.TrimSpace(line), "(allow") {
			continue
		}
		if strings.Contains(line, "network") {
			t.Errorf("grants network: %s", line)
		}
		if strings.Contains(line, "file-write") && !strings.Contains(line, "/private/tmp/nt-media") && !strings.Contains(line, "/dev/null") {
			t.Errorf("grants a write outside the media directory: %s", line)
		}
	}
}
