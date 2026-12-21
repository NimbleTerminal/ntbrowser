// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

package jsvm

import (
	"strconv"
	"strings"

	"github.com/grafana/sobek"
	"nimbleterminal.dev/ntbrowser/dom"
)

// attributeMap is a live read-only view. The owner wrapper keeps a detached
// element alive while its collection or one of its attribute handles is used.
type attributeMap struct {
	s           *Sandbox
	node        *dom.Node
	owner       sobek.Value
	handles     map[dom.AttributeHandle]*sobek.Object
	item, named sobek.Value
}

func (s *Sandbox) attributeMap(owner sobek.Value) *sobek.Object {
	private := s.private(owner)
	if cached, ok := private.Get("attributes").(*sobek.Object); ok {
		return cached
	}
	m := &attributeMap{s: s, node: s.node(owner), owner: owner, handles: map[dom.AttributeHandle]*sobek.Object{}}
	obj := s.vm.NewDynamicObject(m)
	m.item = s.vm.ToValue(func(c sobek.FunctionCall) sobek.Value {
		attrs := m.node.Attributes()
		i := webIDLUint32(c.Argument(0))
		if uint64(i) >= uint64(len(attrs)) {
			return sobek.Null()
		}
		return m.handle(attrs[i])
	})
	m.named = s.vm.ToValue(func(c sobek.FunctionCall) sobek.Value {
		name := strings.ToLower(c.Argument(0).String())
		for _, a := range m.node.Attributes() {
			if a.Name() == name {
				return m.handle(a)
			}
		}
		return sobek.Null()
	})
	_ = private.Set("attributes", obj)
	return obj
}

func (m *attributeMap) handle(a dom.AttributeHandle) *sobek.Object {
	if obj := m.handles[a]; obj != nil {
		return obj
	}
	// Drop obsolete handles before adding to the bounded per-element cache.
	current := m.node.Attributes()
	for old := range m.handles {
		found := false
		for _, attr := range current {
			if old == attr {
				found = true
				break
			}
		}
		if !found {
			delete(m.handles, old)
		}
	}
	obj := m.s.vm.NewObject()
	for _, key := range []string{"name", "nodeName", "localName"} {
		defineFrozen(obj, key, m.s.vm.ToValue(a.Name()))
	}
	defineFrozen(obj, "nodeType", m.s.vm.ToValue(2))
	for _, key := range []string{"value", "nodeValue", "textContent"} {
		m.s.accessor(obj, key, func(sobek.Value) sobek.Value { return m.s.vm.ToValue(a.Value()) }, nil)
	}
	m.s.accessor(obj, "ownerElement", func(sobek.Value) sobek.Value {
		for _, attr := range m.node.Attributes() {
			if attr == a {
				return m.owner
			}
		}
		return sobek.Null()
	}, nil)
	m.handles[a] = obj
	return obj
}
func (m *attributeMap) Get(key string) sobek.Value {
	attrs := m.node.Attributes()
	switch key {
	case "length":
		return m.s.vm.ToValue(len(attrs))
	case "item":
		return m.item
	case "getNamedItem":
		return m.named
	}
	if i, err := strconv.ParseUint(key, 10, 32); err == nil && strconv.FormatUint(i, 10) == key {
		if i >= uint64(len(attrs)) {
			return nil
		}
		return m.handle(attrs[i])
	}
	for _, a := range attrs {
		if a.Name() == key {
			return m.handle(a)
		}
	}
	return nil
}
func (m *attributeMap) Has(key string) bool        { return m.Get(key) != nil }
func (*attributeMap) Set(string, sobek.Value) bool { return false }
func (*attributeMap) Delete(string) bool           { return false }
func (m *attributeMap) Keys() []string {
	attrs := m.node.Attributes()
	keys := make([]string, len(attrs))
	for i := range attrs {
		keys[i] = strconv.Itoa(i)
	}
	return keys
}
