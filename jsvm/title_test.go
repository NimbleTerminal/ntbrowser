// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial
package jsvm

import (
	"strings"
	"testing"

	"github.com/grafana/sobek"
	"nimbleterminal.dev/ntbrowser/dom"
)

func titleSandbox(t *testing.T, html string) (*Sandbox, *dom.Tree) {
	tree, err := dom.Parse(strings.NewReader(html), dom.Limits{})
	if err != nil {
		t.Fatal(err)
	}
	s := New(Config{}, tree, &messageHost{tasks: map[int]sobek.Callable{}})
	t.Cleanup(s.Close)
	return s, tree
}

// document.title = ... replaces the text of the document's <title> through
// the budgeted setText path, and the tree's title (what the host shows)
// follows it. W3C APG tabs and many apps retitle the page this way.
func TestDocumentTitleSetterUpdatesTitleElement(t *testing.T) {
	s, tree := titleSandbox(t, `<html><head><title>Manual Tabs Fixture</title></head><body><p>x</p></body></html>`)
	imageEval(t, s, `document.title = "Tabs: " + "Telemetry"`)
	if got := tree.Title(); got != "Tabs: Telemetry" {
		t.Errorf("tree title = %q", got)
	}
	if got := evalString(t, s, `document.title`); got != "Tabs: Telemetry" {
		t.Errorf("document.title = %q", got)
	}
	if got := evalString(t, s, `document.querySelector('title').textContent`); got != "Tabs: Telemetry" {
		t.Errorf("<title> text = %q", got)
	}
	// A script that edits the <title> element directly is seen too.
	imageEval(t, s, `document.querySelector('title').textContent = "Edited"`)
	if got := tree.Title(); got != "Edited" {
		t.Errorf("tree title after a <title> edit = %q", got)
	}
}

// With no <title> element the setter changes nothing and doesn't throw
// (creating one is left for later: it is new node allocation for no host use).
func TestDocumentTitleSetterWithoutTitleElement(t *testing.T) {
	s, tree := titleSandbox(t, `<html><head></head><body><p>x</p></body></html>`)
	imageEval(t, s, `document.title = "ignored"`)
	if got := tree.Title(); got != "" {
		t.Errorf("tree title = %q, want none", got)
	}
}
