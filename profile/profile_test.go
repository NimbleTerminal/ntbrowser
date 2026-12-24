// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

package profile

import (
	"reflect"
	"strings"
	"testing"
)

func TestZeroProfileAllClosed(t *testing.T) {
	var p Profile
	if p.NavigationOpen() || p.ScriptsOn() || p.Fetch == FetchAllowlist || p.Fetch == FetchOrigin ||
		p.AllowsSubresources() || p.NativeCode || p.PrivateNetwork || p.ReadsStartFile() || p.UsesTemp() ||
		p.Clipboard == ClipboardCopy || p.Media.Allows(MediaImage) {
		t.Fatalf("zero profile opens something: %+v", p)
	}
	if err := p.Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestBuiltinsMatchDesign(t *testing.T) {
	want := map[string]Profile{
		"locked": {Name: "locked", Navigate: NavOff, Subresources: SubOff, Fetch: FetchOff, Scripts: ScriptsOff, Files: FilesOff, Media: MediaOff, Sound: SoundOff, Clipboard: ClipboardOff, ClockMillis: 10, MaxMediaBytes: DefaultMaxMediaBytes, Enforcement: EnforceRequired},
		"reader": {Name: "reader", Navigate: NavConfirm, Subresources: SubOrigin, Fetch: FetchOff, Scripts: ScriptsOff, Files: FilesOff, Media: MediaImage, Sound: SoundOff, Clipboard: ClipboardCopy, ClockMillis: 10, MaxMediaBytes: DefaultMaxMediaBytes, Enforcement: EnforceBestEffort},
		"browse": {Name: "browse", Navigate: NavFree, Subresources: SubAny, Fetch: FetchAllowlist, Scripts: ScriptsInline, Files: FilesStartPage, Media: MediaAnimation, Sound: SoundOff, Clipboard: ClipboardCopy, ClockMillis: 10, MaxMediaBytes: DefaultMaxMediaBytes, Enforcement: EnforceBestEffort},
	}
	for name, w := range want {
		got, ok := Builtin(name)
		if !ok || !reflect.DeepEqual(got, w) {
			t.Errorf("%s:\n got %+v\nwant %+v", name, got, w)
		}
		if err := got.Validate(); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, ok := Builtin("nope"); ok {
		t.Error("unknown built-in")
	}
}

func TestParseRejectsUnknownFields(t *testing.T) {
	if _, err := Parse([]byte(`{"navigate":"free","surprise":1}`)); err == nil {
		t.Fatal("unknown field accepted")
	}
	if _, err := Parse([]byte(`{"navigate":"sometimes"}`)); err == nil || !strings.Contains(err.Error(), "navigate") {
		t.Fatalf("bad value: %v", err)
	}
}

func TestParseBase(t *testing.T) {
	p, err := Parse([]byte(`{"name":"mine","base":"reader","scripts":"inline","hosts":["a.test"],"max-media-bytes":1000}`))
	if err != nil {
		t.Fatal(err)
	}
	if p.Name != "mine" || p.Navigate != NavConfirm || p.Scripts != ScriptsInline || p.Hosts[0] != "a.test" || p.MaxMediaBytes != 1000 {
		t.Fatalf("%+v", p)
	}
	if p, err = Parse([]byte(`{"name":"none"}`)); err != nil || p.NavigationOpen() || p.ScriptsOn() {
		t.Fatalf("no base must start closed: %+v %v", p, err)
	}
	if _, err = Parse([]byte(`{"base":"nope"}`)); err == nil {
		t.Fatal("unknown base accepted")
	}
}

func TestValidateVideoNeedsGates(t *testing.T) {
	for _, m := range []Media{MediaVideo, MediaStream} {
		t.Run(string(m), func(t *testing.T) { validateNeedsGates(t, m) })
	}
}

func validateNeedsGates(t *testing.T, m Media) {
	p, _ := Builtin("browse")
	p.Media = m
	err := p.Validate()
	if err != nil && !strings.Contains(err.Error(), "media="+string(m)) {
		t.Fatalf("the error does not name the gate: %v", err)
	}
	if err == nil || !strings.Contains(err.Error(), "native-code") {
		t.Fatalf("%v", err)
	}
	p.NativeCode = true
	if err = p.Validate(); err == nil || !strings.Contains(err.Error(), "files") {
		t.Fatalf("%v", err)
	}
	p.Files = FilesTemp
	if err = p.Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestValidateStartFileUnderFilesOff(t *testing.T) {
	locked, _ := Builtin("locked")
	if err := locked.ValidateStart("file:///x.html"); err == nil || !strings.Contains(err.Error(), "files") {
		t.Fatalf("%v", err)
	}
	if err := locked.ValidateStart("https://a.test/"); err != nil {
		t.Fatal(err)
	}
	browse, _ := Builtin("browse")
	if err := browse.ValidateStart("file:///x.html"); err != nil {
		t.Fatal(err)
	}
	if err := browse.ValidateStart("ftp://a.test/"); err == nil {
		t.Fatal("ftp accepted")
	}
}

func TestWithVideoSetsThree(t *testing.T) {
	p, _ := Builtin("browse")
	p = p.WithVideo()
	if p.Media != MediaVideo || !p.NativeCode || p.Files != FilesTemp {
		t.Fatalf("%+v", p)
	}
	if err := p.Validate(); err != nil {
		t.Fatal(err)
	}
	if !p.ReadsStartFile() {
		t.Fatal("files=temp includes the start page")
	}
}

func TestMediaIsCumulative(t *testing.T) {
	if !MediaVideo.Allows(MediaAnimation) || !MediaAnimation.Allows(MediaImage) || MediaImage.Allows(MediaAnimation) || MediaOff.Allows(MediaImage) {
		t.Fatal("media order")
	}
	if !MediaStream.Allows(MediaVideo) || !MediaStream.Allows(MediaStream) || MediaVideo.Allows(MediaStream) || Media("").Allows(MediaStream) {
		t.Fatal("stream is above video")
	}
}

// A stream has no end and no total size, so no built-in opens it and video
// does not imply it.
func TestStreamGateOpensOnlyByName(t *testing.T) {
	for _, name := range []string{"locked", "reader", "browse", "glynx"} {
		if p, ok := Builtin(name); ok && p.Media.Allows(MediaStream) {
			t.Errorf("%s plays streams", name)
		}
	}
	p, _ := Builtin("browse")
	if p.WithVideo().Media.Allows(MediaStream) {
		t.Fatal("video opened streams")
	}
	p = p.WithStream()
	if p.Media != MediaStream || !p.NativeCode || p.Files != FilesTemp {
		t.Fatalf("%+v", p)
	}
	if err := p.Validate(); err != nil {
		t.Fatal(err)
	}
	out := p.Table(nil)
	for _, want := range []string{"media-helper", "each segment of a stream, which has no total cap"} {
		if !strings.Contains(out, want) {
			t.Errorf("table lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(p.WithVideo().Table(nil), "segment") {
		t.Error("video's table speaks of streams")
	}
}

func TestTableIsReadable(t *testing.T) {
	p, _ := Builtin("locked")
	out := p.Table(Strengths{"files": StrengthOS, "process": StrengthOS})
	for _, want := range []string{"locked", "navigate", "subresources", "fetch", "hosts", "private-network", "scripts", "clock", "files", "native-code", "media", "max-media-bytes", "clipboard", "environment", "process", "enforcement", "embedded images: subresources", "os"} {
		if !strings.Contains(out, want) {
			t.Errorf("table lacks %q:\n%s", want, out)
		}
	}
}

func TestTableNamesTheHelper(t *testing.T) {
	p, _ := Builtin("browse")
	if strings.Contains(p.Table(nil), "media-helper") {
		t.Fatal("no helper without video")
	}
	if out := p.WithVideo().Table(nil); !strings.Contains(out, "media-helper") || !strings.Contains(out, "started before lockdown") {
		t.Fatalf("%s", out)
	}
}

func TestClockRejectsInvalidResolution(t *testing.T) {
	for _, src := range []string{`{"clock":-1}`, `{"clock":9223372036855}`} {
		if _, err := Parse([]byte(src)); err == nil {
			t.Fatalf("accepted invalid clock: %s", src)
		}
	}
	for _, src := range []string{`{"clock":0}`, `{"clock":1}`, `{"clock":1000}`} {
		if _, err := Parse([]byte(src)); err != nil {
			t.Fatal(err)
		}
	}
}

func TestDynamicCodeProfileGate(t *testing.T) {
	for _, name := range []string{"locked", "reader", "browse"} {
		p, _ := Builtin(name)
		if p.AllowsDynamicCode() {
			t.Fatalf("%s enables dynamic code", name)
		}
	}
	for _, tc := range []struct {
		src  string
		open bool
	}{
		{`{}`, false}, {`{"dynamic-code":"on"}`, false}, {`{"scripts":"inline","dynamic-code":"on"}`, true}, {`{"base":"browse","dynamic-code":"off"}`, false},
	} {
		p, err := Parse([]byte(tc.src))
		if err != nil {
			t.Fatal(err)
		}
		if p.AllowsDynamicCode() != tc.open {
			t.Fatal(tc.src)
		}
		if !strings.Contains(p.Table(nil), "dynamic-code") {
			t.Fatal("gate missing from table")
		}
	}
	if _, err := Parse([]byte(`{"dynamic-code":"maybe"}`)); err == nil {
		t.Fatal("invalid gate accepted")
	}
}

func TestCookieGateDefaultsClosed(t *testing.T) {
	for _, name := range []string{"locked", "reader", "browse"} {
		p, _ := Builtin(name)
		if p.Cookies == CookiesSession {
			t.Fatal(name)
		}
	}
	p, err := Parse([]byte(`{"base":"browse","cookies":"session"}`))
	if err != nil || p.Cookies != CookiesSession {
		t.Fatal(p, err)
	}
	if _, err := Parse([]byte(`{"cookies":"persistent"}`)); err == nil {
		t.Fatal("accepted unsupported cookie policy")
	}
}

func TestScriptNavigationConfiguration(t *testing.T) {
	for _, name := range []string{"browse", "reader", "locked"} {
		p, _ := Builtin(name)
		if p.ScriptNavigation != "" && p.ScriptNavigation != ScriptNavOff {
			t.Fatal(name)
		}
	}
	for _, bad := range []string{`{"script-navigation":"free"}`, `{"script-navigation-limit":-1}`, `{"script-navigation-limit":101}`} {
		if _, err := Parse([]byte(bad)); err == nil {
			t.Fatal(bad)
		}
	}
	p, err := Parse([]byte(`{"base":"browse","script-navigation":"origin","script-navigation-limit":3}`))
	if err != nil || p.ScriptNavBudget() != 3 || p.ScriptNavigation != ScriptNavOrigin {
		t.Fatal(p, err)
	}
}

func TestFrameResourceLimits(t *testing.T) {
	for _, bad := range []string{`{"frame-ms":-1}`, `{"frame-ms":1001}`, `{"frame-callbacks":1025}`, `{"frame-budget-ms":51}`} {
		if _, err := Parse([]byte(bad)); err == nil {
			t.Fatal(bad)
		}
	}
	p, err := Parse([]byte(`{"frame-ms":16,"frame-callbacks":32,"frame-budget-ms":4}`))
	if err != nil || p.FrameInterval() != 16 || p.FrameCallbackLimit() != 32 || p.FrameBudget() != 4 {
		t.Fatal(p, err)
	}
}

func TestSessionStorageGateAndQuotas(t *testing.T) {
	for _, name := range []string{"browse", "reader", "locked"} {
		p, _ := Builtin(name)
		if p.SessionStorage == SessionStorageOn {
			t.Fatal(name)
		}
	}
	for _, raw := range []string{`{"session-storage":"disk"}`, `{"session-storage-bytes":-1}`, `{"session-storage-bytes":8388609}`, `{"session-storage-total-bytes":67108865}`} {
		if _, err := Parse([]byte(raw)); err == nil {
			t.Fatal(raw)
		}
	}
	p, err := Parse([]byte(`{"session-storage":"on","session-storage-bytes":1024,"session-storage-total-bytes":4096}`))
	if err != nil || p.SessionStorage != SessionStorageOn || p.StorageBytes() != 1024 || p.StorageTotalBytes() != 4096 {
		t.Fatal(p, err)
	}
}

// TestLocalStorageAndPersistGates: local-storage and persist are off in every
// built-in except glynx, which keeps localStorage and persists state to files.
func TestLocalStorageAndPersistGates(t *testing.T) {
	for _, name := range []string{"locked", "reader", "browse"} {
		p, _ := Builtin(name)
		if p.LocalStorage != "" || p.Persist != "" {
			t.Fatalf("%s opens local storage or persistence", name)
		}
	}
	g, _ := Builtin("glynx")
	if g.LocalStorage != LocalStorageOn || g.Persist != PersistFile {
		t.Fatalf("glynx local storage %q persist %q", g.LocalStorage, g.Persist)
	}
	for _, raw := range []string{`{"local-storage":"file"}`, `{"local-storage":"memory"}`, `{"persist":"disk"}`, `{"persist":"on"}`} {
		if _, err := Parse([]byte(raw)); err == nil {
			t.Fatalf("%s accepted", raw)
		}
	}
	p, err := Parse([]byte(`{"local-storage":"on","persist":"file"}`))
	if err != nil || p.LocalStorage != LocalStorageOn || p.Persist != PersistFile {
		t.Fatal(p, err)
	}
	table := g.Table(Strengths{})
	if !strings.Contains(table, "local-storage") || !strings.Contains(table, "persist") {
		t.Fatal("table omits a gate")
	}
}

func TestSoundGate(t *testing.T) {
	if (Profile{}).AllowsSound() || (Profile{Media: MediaStream}).AllowsSound() {
		t.Error("the zero gate is open")
	}
	for name, want := range map[string]Sound{"locked": SoundOff, "reader": SoundOff, "browse": SoundOff, "glynx": SoundOn} {
		p, _ := Builtin(name)
		if p.Sound != want {
			t.Errorf("%s: %q", name, p.Sound)
		}
		if p.AllowsSound() {
			t.Errorf("%s has sound without streams", name)
		}
		if got := p.WithStream().AllowsSound(); got != (want == SoundOn) {
			t.Errorf("%s with streams: %v", name, got)
		}
		if p.WithVideo().AllowsSound() {
			t.Errorf("%s: files have no sound yet", name)
		}
		if err := p.Validate(); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := Parse([]byte(`{"base":"browse","sound":"loud"}`)); err == nil || !strings.Contains(err.Error(), "sound") {
		t.Errorf("an unknown value: %v", err)
	}
	p, err := Parse([]byte(`{"base":"browse","sound":"on"}`))
	if err != nil || p.Sound != SoundOn || p.Validate() != nil {
		t.Fatalf("on without streams: %+v, %v", p, err)
	}
	row := func(p Profile, name string) string {
		for _, line := range strings.Split(p.Table(nil), "\n") {
			if f := strings.Fields(line); len(f) > 1 && f[0] == name {
				return line
			}
		}
		return ""
	}
	if line := row(p, "sound"); strings.Fields(line)[1] != "on" {
		t.Errorf("%q", line)
	}
	if line := row(Profile{}, "sound"); strings.Fields(line)[1] != "off" {
		t.Errorf("%q", line)
	}
	if line := row(p, "native-code"); !strings.Contains(line, "ntbrowser-media") || !strings.Contains(line, "ntbrowser-sound") {
		t.Errorf("%q", line)
	}
	if row(p, "sound-helper") != "" || row(p.WithStream(), "sound-helper") == "" {
		t.Error("the sound helper is listed exactly when it is started")
	}
}
