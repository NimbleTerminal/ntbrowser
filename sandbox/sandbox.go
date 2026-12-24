// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

// Package sandbox applies the operating system's half of a profile: once, at
// startup, irreversibly, before any page content is touched. What it reports
// comes from what was actually applied, because a gate reported stronger than
// it is would be a security bug. See the profiles design, decisions 8–11.
package sandbox

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"

	"nimbleterminal.dev/ntbrowser/profile"
	"nimbleterminal.dev/ntconfine"
)

// SandboxedArg marks the re-executed process; its value carries the state the
// run decided before lockdown, so nothing is read again inside the sandbox.
const SandboxedArg = "--sandboxed"

// StageArg is the hidden first argument of the Linux helper stage.
const StageArg = ntconfine.StageArg

// Helper is a running helper: the media helper or the speaker. Conn is the main process's end of the
// socket; its descriptor is carried across the macOS re-exec.
type Helper = ntconfine.Helper

// HelperPath is ntbrowser-media beside this executable.
func HelperPath() (string, error) {
	path, err := ntconfine.ResolveSibling("ntbrowser-media")
	if err != nil {
		return "", fmt.Errorf("media=video needs ntbrowser-media: %w", err)
	}
	return path, nil
}

// StartHelper starts the decoder process, before the main process locks
// itself down, so the main process never needs permission to start anything.
// The helper gets the socket as fd 3, an empty environment, no terminal, and a
// sandbox narrower than the main process's own.
func StartHelper(p profile.Profile, helper, tempDir string) (*Helper, error) {
	pol := mediaHelperPolicy(helper, tempDir)
	pol.AllowUnsandboxed = p.Enforcement == profile.EnforceBestEffort
	stagePath, _ := os.Executable()
	if sibling := filepath.Join(filepath.Dir(helper), "ntbrowser"); sibling != helper {
		if st, err := os.Stat(sibling); err == nil && st.Mode().IsRegular() {
			stagePath = sibling
		}
	}
	h, err := ntconfine.StartHelper(ntconfine.HelperConfig{
		Policy:     pol,
		WorkerPath: helper,
		WorkerArgs: []string{tempDir},
		StagePath:  stagePath,
	})
	if errors.Is(err, ntconfine.ErrUnavailable) {
		return nil, ErrUnavailable
	}
	return h, err
}

func mediaHelperPolicy(helper, tempDir string) ntconfine.Policy {
	pol := ntconfine.DefaultPolicy(helper, tempDir)
	if runtime.GOOS == "darwin" {
		// LibreSSL reads this system file while libmpv initializes.
		const config = "/private/etc/ssl/openssl.cnf"
		if st, err := os.Lstat(config); err == nil && st.Mode().IsRegular() {
			pol.ReadPaths = append(pol.ReadPaths, config)
		}
	}
	return pol
}

// SpeakerPath is ntbrowser-sound beside this executable.
func SpeakerPath() (string, error) {
	path, err := ntconfine.ResolveSibling("ntbrowser-sound")
	if errors.Is(err, os.ErrNotExist) {
		return "", errors.New("ntbrowser-sound is missing")
	}
	return path, err
}

// StartSpeaker starts the program that plays sound, as StartHelper starts the
// decoder. It is never started unconfined, whatever the profile's enforcement
// says: without it streams are silent, which is a small loss.
func StartSpeaker(path string) (*Helper, error) {
	if runtime.GOOS != "darwin" {
		return nil, errors.New("sound works only on macOS so far")
	}
	if !Available() {
		return nil, ErrUnavailable
	}
	h, err := ntconfine.StartHelper(ntconfine.HelperConfig{Policy: speakerPolicy(path), WorkerPath: path})
	if errors.Is(err, ntconfine.ErrUnavailable) {
		return nil, ErrUnavailable
	}
	return h, err
}

// speakerPolicy lets the program run and play sound. It is not made from
// ntconfine.DefaultPolicy, which adds folders with libraries.
func speakerPolicy(path string) ntconfine.Policy {
	return ntconfine.Policy{ExecPaths: []string{path}, Speaker: true}
}

// KillHelper ends a helper by process id, for a process that holds no Helper.
func KillHelper(pid int) { ntconfine.KillHelper(pid) }

// MediaStage confines this process and replaces it with the helper. It
// returns only on failure.
func MediaStage(helper, arg string) error {
	err := ntconfine.RunStage([]string{StageArg, arg})
	if err != nil {
		if st, statErr := os.Stat(arg); statErr == nil && st.IsDir() {
			return ntconfine.RunStagePolicy(ntconfine.DefaultPolicy(helper, arg), helper, []string{arg})
		}
	}
	return err
}

// ErrUnavailable means this machine cannot enforce the profile.
var ErrUnavailable = errors.New("sandbox: OS enforcement is not available here")

// checkRequired applies the enforcement field: required refuses to run
// without OS enforcement; best-effort runs on checked gates alone.
func checkRequired(p profile.Profile, applied bool) error {
	if !applied && p.Enforcement != profile.EnforceBestEffort {
		return ErrUnavailable
	}
	return nil
}

// strengths reports the gates the kernel holds.
func strengths(applied bool) profile.Strengths {
	s := profile.Strengths{"native-code": profile.StrengthCompiledOut} // this binary links none
	if applied {
		s["files"], s["process"] = profile.StrengthOS, profile.StrengthOS
	}
	return s
}

// Probe reports the strengths this machine could apply, for -show-profile.
func Probe() profile.Strengths { return strengths(Available()) }
