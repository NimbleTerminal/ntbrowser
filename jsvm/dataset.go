// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

package jsvm

import (
	"strings"

	"github.com/grafana/sobek"
	"nimbleterminal.dev/ntbrowser/dom"
)

// The dataset keeps the wrapper alive even when its element is detached.
type datasetMap struct {
	s     *Sandbox
	node  *dom.Node
	owner sobek.Value
}

func (s *Sandbox) dataset(owner sobek.Value) sobek.Value {
	n := s.node(owner)
	if n.Kind() != dom.Element {
		return sobek.Undefined()
	}
	state := s.private(owner)
	if existing, ok := state.Get("dataset").(*sobek.Object); ok {
		return existing
	}
	obj := s.vm.NewDynamicObject(&datasetMap{s, n, owner})
	_ = state.Set("dataset", obj)
	return obj
}

func dataAttribute(key string) (string, bool) {
	var b strings.Builder
	b.WriteString("data-")
	for i := 0; i < len(key); i++ {
		ch := key[i]
		if ch == '-' && i+1 < len(key) && key[i+1] >= 'a' && key[i+1] <= 'z' {
			return "", false
		}
		if ch >= 'A' && ch <= 'Z' {
			b.WriteByte('-')
			ch += 'a' - 'A'
		}
		b.WriteByte(ch)
	}
	return b.String(), true
}

func (m *datasetMap) Get(key string) sobek.Value {
	if attr, ok := dataAttribute(key); ok {
		if v, found := m.node.Attr(attr); found {
			return m.s.vm.ToValue(v)
		}
	}
	return nil
}
func (m *datasetMap) Has(key string) bool { return m.Get(key) != nil }
func (m *datasetMap) Set(key string, v sobek.Value) bool {
	attr, ok := dataAttribute(key)
	if !ok {
		panic(m.s.eventException("SyntaxError", "dataset key contains a hyphen followed by a lowercase letter"))
	}
	m.s.must(m.s.tree.SetAttr(m.node, attr, v.String()))
	return true
}
func (m *datasetMap) Delete(key string) bool {
	if attr, ok := dataAttribute(key); ok {
		m.s.tree.RemoveAttr(m.node, attr)
	}
	return true
}
func (m *datasetMap) Keys() []string {
	var keys []string
	for _, a := range m.node.Attributes() {
		name, ok := strings.CutPrefix(a.Name(), "data-")
		if !ok {
			continue
		}
		var key strings.Builder
		for i := 0; i < len(name); i++ {
			if name[i] == '-' && i+1 < len(name) && name[i+1] >= 'a' && name[i+1] <= 'z' {
				i++
				key.WriteByte(name[i] - ('a' - 'A'))
			} else {
				key.WriteByte(name[i])
			}
		}
		keys = append(keys, key.String())
	}
	return keys
}
