// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

package dom

import (
	"errors"
	"slices"
)

var ErrHierarchy = errors.New("invalid node hierarchy")
var ErrNotChild = errors.New("reference is not a child")

func (n *Node) TemplateContent() *Node { return n.templateContent }
func (n *Node) InertDocument() bool    { return n.inertDocument }
func (n *Node) markupTarget() *Node {
	if n.templateContent != nil {
		return n.templateContent
	}
	return n
}

func (n *Node) setOwner(inert bool) {
	if n.inertDocument == inert {
		return
	}
	n.inertDocument = inert
	for _, c := range n.children {
		c.setOwner(inert)
	}
	if n.shadowRoot != nil {
		n.shadowRoot.setOwner(inert)
	}
}

func (t *Tree) NewFragment() (*Node, error) {
	return t.newContainer(Fragment, "#document-fragment")
}

func (t *Tree) NewInertDocument() (*Node, error) {
	n, err := t.newContainer(Element, "#document")
	if err == nil {
		n.inertDocument = true
	}
	return n, err
}

func (t *Tree) newContainer(kind Kind, tag string) (*Node, error) {
	if t.live >= t.limits.Nodes {
		return nil, ErrLimit
	}
	if err := t.charge(elementCost(tag)); err != nil {
		return nil, err
	}
	t.live++
	return t.newNode(kind, tag), nil
}

func (t *Tree) Clone(n *Node, deep, inert bool) (*Node, error) {
	if n == nil || t.nodes[n.id] != n || n.NodeType() == 9 || n.kind == ShadowRoot {
		return nil, ErrHierarchy
	}
	// Count the entire copy before allocating IDs or charging the tree.
	var count, bytes int
	var visit func(*Node)
	visit = func(v *Node) {
		count++
		bytes += nodeCost(v)
		if v.templateContent != nil {
			visit(v.templateContent)
		}
		if deep {
			for _, c := range v.children {
				visit(c)
			}
		}
	}
	visit(n)
	if t.live+count > t.limits.Nodes {
		return nil, ErrLimit
	}
	if err := t.charge(bytes); err != nil {
		return nil, err
	}
	t.live += count
	var copyNode func(*Node, bool) *Node
	copyNode = func(v *Node, owner bool) *Node {
		c := t.newNode(v.kind, v.tag)
		c.inertDocument, c.svg, c.mathML, c.text = owner, v.svg, v.mathML, v.text
		c.parserScript = v.parserScript || v.scriptStarted
		for _, a := range v.attrs {
			attr := *a
			c.attrs = append(c.attrs, &attr)
		}
		if v.form != nil {
			state := *v.form
			c.form = &state
		}
		if v.templateContent != nil {
			f := copyNode(v.templateContent, true)
			c.templateContent, f.templateHost = f, c
			delete(t.detached, f.id)
		}
		if deep {
			for _, child := range v.children {
				t.attach(c, copyNode(child, owner))
			}
		}
		return c
	}
	return copyNode(n, inert), nil
}

// Adopt changes document ownership within the current tree's accounting domain.
func (t *Tree) Adopt(n *Node, inert bool) { t.Detach(n); n.setOwner(inert) }

func (t *Tree) ChangeChildren(parent *Node, input []*Node, ref, old *Node, all bool) error {
	return t.changeChildren(parent, input, ref, old, all, false)
}

func (t *Tree) MoveBefore(parent, node, ref *Node) error {
	if node.parent == nil || t.ComposedRoot(parent) != t.ComposedRoot(node) {
		return ErrHierarchy
	}
	if node == ref && node.parent == parent {
		return nil
	}
	return t.changeChildren(parent, []*Node{node}, ref, nil, false, true)
}

func (t *Tree) changeChildren(parent *Node, input []*Node, ref, old *Node, all, preserveState bool) error {
	if parent == nil || t.nodes[parent.id] != parent {
		return ErrHierarchy
	}
	if parent.NodeType() != 9 && parent.NodeType() != 1 && parent.kind != Fragment && parent.kind != ShadowRoot {
		return ErrHierarchy
	}
	if ref != nil && ref.parent != parent || old != nil && old.parent != parent {
		return ErrNotChild
	}
	var added []*Node
	seen := make(map[*Node]bool)
	ancestors := make(map[*Node]bool)
	for a := parent; a != nil; a = a.ownerParent() {
		ancestors[a] = true
	}
	fragments := make(map[*Node]bool)
	taken := make(map[*Node]bool)

	for _, n := range input {
		if n == nil || t.nodes[n.id] != n || ancestors[n] || n.NodeType() == 9 || n.kind == ShadowRoot {
			return ErrHierarchy
		}
		nodes := []*Node{n}
		if n.kind == Fragment {
			if fragments[n] {
				continue
			}
			fragments[n] = true
			nodes = n.children
		}
		for _, c := range nodes {
			if n.kind == Fragment && taken[c] {
				continue
			}
			taken[c] = true
			if ancestors[c] {
				return ErrHierarchy
			}
			added = append(added, c)
		}
	}
	// A node passed more than once ends up at its last position.
	slices.Reverse(added)
	added = slices.DeleteFunc(added, func(n *Node) bool {
		if seen[n] {
			return true
		}
		seen[n] = true
		return false
	})
	slices.Reverse(added)
	depth := depthOf(parent)
	for _, n := range added {
		if depth+height(n) > t.limits.Depth {
			return ErrLimit
		}
	}
	if old != nil {
		ref = old
	}
	var removed, before, after []*Node
	at := false
	for _, c := range parent.children {
		if c == ref {
			at = true
		}
		if seen[c] {
			continue
		}
		switch {
		case all || c == old:
			removed = append(removed, c)
		case at:
			after = append(after, c)
		default:
			before = append(before, c)
		}
	}
	if parent.NodeType() == 9 {
		elements := 0
		for _, group := range [][]*Node{before, added, after} {
			for _, n := range group {
				if n.kind == Text {
					return ErrHierarchy
				}
				if n.kind == Element {
					elements++
				}
			}
		}
		if elements > 1 {
			return ErrHierarchy
		}
	}
	for _, f := range input {
		if f.kind != Fragment || len(f.children) == 0 {
			continue
		}
		kids := f.Children()
		f.children = nil
		for _, c := range kids {
			c.parent = nil
		}
		t.emitMutation(Mutation{Type: "childList", Target: f, Removed: kids})
	}
	for _, c := range added {
		if c.parent != nil {
			if preserveState {
				previous, next := c.Siblings()
				target := c.parent
				t.detach(c)
				t.emitMutation(Mutation{Type: "childList", Target: target, Removed: []*Node{c}, PreviousSibling: previous, NextSibling: next})
				continue
			}
			t.Detach(c)
		}
	}
	for _, c := range removed {
		Walk(c, func(v *Node) {
			if v.popoverOpen {
				t.SetPopoverOpen(v, false)
			}
		})
		c.parent = nil
		t.detached[c.id] = c
	}
	parent.children = before
	for _, c := range added {
		t.attach(parent, c)
	}
	parent.children = append(parent.children, after...)
	if len(added)+len(removed) > 0 {
		var prev, next *Node
		if len(before) > 0 {
			prev = before[len(before)-1]
		}
		if len(after) > 0 {
			next = after[0]
		}
		t.dirty = true
		t.emitMutation(Mutation{Type: "childList", Target: parent, Added: added, Removed: removed, PreviousSibling: prev, NextSibling: next})
		if len(added) > 0 {
			t.normalizeInsertedGroup(parent, added)
		}
	}
	return nil
}

func (t *Tree) FindID(root *Node, id string) *Node {
	if id == "" {
		return nil
	}
	return t.find(root, func(n *Node) bool { v, ok := n.Attr("id"); return n != root && ok && v == id })
}
