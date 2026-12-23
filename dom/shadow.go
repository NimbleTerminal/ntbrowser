// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

package dom

import (
	"errors"
	"strings"
)

func (n *Node) ShadowRoot() *Node { return n.shadowRoot }
func (n *Node) ShadowHost() *Node { return n.shadowHost }
func (n *Node) ownerParent() *Node {
	if n.templateHost != nil {
		return n.templateHost
	}
	if n.shadowHost != nil {
		return n.shadowHost
	}
	return n.parent
}

// ComposedRoot follows shadow hosts. Ordinary queries, mutations, script
// discovery and serialization continue to walk only the node's own tree.
func (t *Tree) ComposedRoot(n *Node) *Node { return n.composedRoot() }

func (n *Node) composedRoot() *Node {
	for n.templateHost == nil && n.ownerParent() != nil {
		n = n.ownerParent()
	}
	return n
}

// WalkOwned includes shadow trees for memory and wrapper lifetime bookkeeping.
func WalkOwned(n *Node, fn func(*Node)) {
	fn(n)
	if n.templateContent != nil {
		WalkOwned(n.templateContent, fn)
	}
	if n.shadowRoot != nil {
		WalkOwned(n.shadowRoot, fn)
	}
	for _, c := range n.children {
		WalkOwned(c, fn)
	}
}

func (t *Tree) AttachOpenShadow(host *Node) (*Node, error) {
	if host == nil || t.nodes[host.id] != host || host.kind != Element || host.shadowRoot != nil {
		return nil, errors.New("invalid shadow host")
	}
	switch host.tag {
	case "article", "aside", "blockquote", "body", "div", "footer", "h1", "h2", "h3", "h4", "h5", "h6", "header", "main", "nav", "p", "section", "span":
	case "annotation-xml", "color-profile", "font-face", "font-face-src", "font-face-uri", "font-face-format", "font-face-name", "missing-glyph":
		return nil, errors.New("unsupported shadow host")
	default:
		if !strings.Contains(host.tag, "-") {
			return nil, errors.New("unsupported shadow host")
		}
	}
	if t.live >= t.limits.Nodes || depthOf(host)+1 > t.limits.Depth {
		return nil, ErrLimit
	}
	if err := t.charge(elementCost("#shadow-root")); err != nil {
		return nil, err
	}
	t.live++
	root := t.newNode(ShadowRoot, "#shadow-root")
	root.inertDocument = host.inertDocument
	root.shadowHost, host.shadowRoot = host, root
	delete(t.detached, root.id)
	return root, nil
}
