// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

package dom

import (
	"errors"
	"strings"
	"testing"
)

func TestTemplateCloneBudgetsAndLifetime(t *testing.T) {
	tree, err := Parse(strings.NewReader("<template id=t><template><input></template></template>"), Limits{})
	if err != nil {
		t.Fatal(err)
	}
	template := tree.ByID("t")
	nodes, bytes := tree.Live(), tree.Bytes()
	tree.limits.Nodes = nodes + 1
	if _, err := tree.Clone(template, true, false); !errors.Is(err, ErrLimit) {
		t.Fatal(err)
	}
	if tree.Live() != nodes || tree.Bytes() != bytes {
		t.Fatal("failed clone consumed budget")
	}
	tree.limits.Nodes = nodes * 2
	clone, err := tree.Clone(template, true, false)
	if err != nil {
		t.Fatal(err)
	}
	tree.Release(clone)
	if tree.Live() != nodes || tree.Bytes() != bytes {
		t.Fatal("nested template content was not reclaimed")
	}
}

func TestFragmentInsertionValidatesWholeSubtree(t *testing.T) {
	tree, err := Parse(strings.NewReader("<main></main>"), Limits{})
	if err != nil {
		t.Fatal(err)
	}
	f, _ := tree.NewFragment()
	a, _ := tree.NewElement("a")
	b, _ := tree.NewElement("b")
	deep, _ := tree.NewElement("i")
	if err := tree.Append(b, deep); err != nil {
		t.Fatal(err)
	}
	if err := tree.ChangeChildren(f, []*Node{a, b}, nil, nil, false); err != nil {
		t.Fatal(err)
	}
	host := tree.Body()
	tree.limits.Depth = depthOf(host) + 1
	var records []Mutation
	tree.SetMutationHook(func(m Mutation) { records = append(records, m) })
	if err := tree.Append(host, f); !errors.Is(err, ErrLimit) {
		t.Fatal(err)
	}
	if len(records) != 0 || a.Parent() != f || b.Parent() != f || len(f.Children()) != 2 {
		t.Fatal("partial fragment insertion")
	}
}
