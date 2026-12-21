// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial
package jsvm

import (
	"strconv"
	"strings"

	"github.com/grafana/sobek"
	"nimbleterminal.dev/ntbrowser/dom"
)

// The root wrapper keeps a detached subtree alive while its collection exists.
// No matches or wrappers are cached: each lookup sees the current bounded DOM.
type tagCollection struct {
	snapshot             []*dom.Node
	pins                 []sobek.Value // Snapshot members stay reachable after removal from the DOM.
	sandbox              *Sandbox
	root                 *dom.Node
	rootPin              sobek.Value
	match                func(*dom.Node) bool
	direct, elementsOnly bool
	namedProperties      bool
	item, namedItem      sobek.Value
}

func (c *tagCollection) nodes() []*dom.Node {
	if c.root == nil {
		return c.snapshot
	}
	if c.direct {
		children := c.root.Children()
		if !c.elementsOnly {
			return children
		}
		out := children[:0]
		for _, n := range children {
			if n.Kind() == dom.Element {
				out = append(out, n)
			}
		}
		return out
	}
	var nodes []*dom.Node
	dom.Walk(c.root, func(n *dom.Node) {
		if n != c.root && n.Kind() == dom.Element && c.match(n) {
			nodes = append(nodes, n)
		}
	})
	return nodes
}
func (c *tagCollection) named(name string) *dom.Node {
	if name == "" {
		return nil
	}
	for _, n := range c.nodes() {
		id, _ := n.Attr("id")
		key, _ := n.Attr("name")
		if id == name || key == name {
			return n
		}
	}
	return nil
}
func (c *tagCollection) Get(key string) sobek.Value {
	switch key {
	case "length":
		return c.sandbox.vm.ToValue(len(c.nodes()))
	case "item":
		return c.item
	case "namedItem":
		return c.namedItem
	}
	if i, err := strconv.ParseUint(key, 10, 32); err == nil && strconv.FormatUint(i, 10) == key {
		nodes := c.nodes()
		if i < uint64(len(nodes)) {
			return c.sandbox.wrap(nodes[i])
		}
		return nil
	}
	if !c.namedProperties {
		return nil
	}
	// Prototype members take precedence over named properties.
	for p := c.sandbox.collectionProto; p != nil; p = p.Prototype() {
		for _, name := range p.GetOwnPropertyNames() {
			if key == name {
				return nil
			}
		}
	}
	if n := c.named(key); n != nil {
		return c.sandbox.wrap(n)
	}
	return nil
}
func (c *tagCollection) Has(key string) bool          { return c.Get(key) != nil }
func (c *tagCollection) Set(string, sobek.Value) bool { return false }
func (c *tagCollection) Delete(string) bool           { return false }
func (c *tagCollection) Keys() []string {
	nodes := c.nodes()
	keys := make([]string, len(nodes))
	for i := range keys {
		keys[i] = strconv.Itoa(i)
	}
	return keys
}
func (s *Sandbox) installCollections() {
	p := s.vm.NewObject()
	s.collectionProto = p
	ctor := s.vm.ToValue(func(sobek.ConstructorCall) *sobek.Object { panic(s.vm.NewTypeError("Illegal constructor")) }).(*sobek.Object)
	_ = ctor.Set("prototype", p)
	defineFrozen(p, "constructor", ctor)
	defineFrozen(s.vm.GlobalObject(), "HTMLCollection", ctor)
	_ = p.DefineDataPropertySymbol(sobek.SymToStringTag, s.vm.ToValue("HTMLCollection"), sobek.FLAG_FALSE, sobek.FLAG_FALSE, sobek.FLAG_FALSE)
	// Capture the pristine generic Array iterator before page code can replace it.
	iterator := s.vm.Get("Array").ToObject(s.vm).Get("prototype").ToObject(s.vm).Get("values")
	_ = p.DefineDataPropertySymbol(sobek.SymIterator, iterator, sobek.FLAG_FALSE, sobek.FLAG_FALSE, sobek.FLAG_FALSE)
	s.nodeListProto = s.vm.NewObject()
	listCtor := s.vm.ToValue(func(sobek.ConstructorCall) *sobek.Object { panic(s.vm.NewTypeError("Illegal constructor")) }).(*sobek.Object)
	_ = listCtor.Set("prototype", s.nodeListProto)
	defineFrozen(s.nodeListProto, "constructor", listCtor)
	defineFrozen(s.vm.GlobalObject(), "NodeList", listCtor)
	_ = s.nodeListProto.DefineDataPropertySymbol(sobek.SymToStringTag, s.vm.ToValue("NodeList"), sobek.FLAG_FALSE, sobek.FLAG_FALSE, sobek.FLAG_FALSE)
	_ = s.nodeListProto.DefineDataPropertySymbol(sobek.SymIterator, iterator, sobek.FLAG_FALSE, sobek.FLAG_FALSE, sobek.FLAG_FALSE)
	arrayProto := s.vm.Get("Array").ToObject(s.vm).Get("prototype").ToObject(s.vm)
	for _, name := range []string{"forEach", "entries", "keys", "values"} {
		defineFrozen(s.nodeListProto, name, arrayProto.Get(name))
	}

}
func (s *Sandbox) tagCollection(pin sobek.Value, root *dom.Node, tag string) sobek.Value {
	tag = strings.ToLower(tag)
	return s.liveCollection(pin, root, s.collectionProto, true, func(n *dom.Node) bool {
		return tag == "*" || n.Tag() == tag
	})
}
func (s *Sandbox) liveCollection(pin sobek.Value, root *dom.Node, proto *sobek.Object, named bool, match func(*dom.Node) bool) sobek.Value {
	c := &tagCollection{sandbox: s, root: root, rootPin: pin, match: match, namedProperties: named}
	return s.collectionObject(c, proto, named)
}
func (s *Sandbox) collectionObject(c *tagCollection, proto *sobek.Object, named bool) *sobek.Object {
	object := s.vm.NewDynamicObject(c)
	_ = object.SetPrototype(proto)
	check := func(call sobek.FunctionCall) {
		if call.This != object {
			panic(s.vm.NewTypeError("not this collection"))
		}
		if len(call.Arguments) == 0 {
			panic(s.vm.NewTypeError("missing collection argument"))
		}
	}
	c.item = s.vm.ToValue(func(call sobek.FunctionCall) sobek.Value {
		check(call)
		i := webIDLUint32(call.Argument(0))
		nodes := c.nodes()
		if uint64(i) >= uint64(len(nodes)) {
			return sobek.Null()
		}
		return s.wrap(nodes[i])
	})
	if !named {
		return object
	}
	c.namedItem = s.vm.ToValue(func(call sobek.FunctionCall) sobek.Value {
		check(call)
		return s.wrap(c.named(call.Argument(0).String()))
	})
	return object
}
