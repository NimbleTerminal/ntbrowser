// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

// Package dom is ntbrowser's own mutable document tree. JavaScript never sees
// these structs: the jsvm package hands scripts integer handles and proxies
// every operation through Tree methods. nthtml's document.Document is
// immutable, so a committed Tree is serialized to HTML and re-parsed by nthtml
// on every frame; this package is the single writable model.
package dom

import (
	"errors"
	"fmt"
	"image"
	"io"
	"sort"
	"strings"
	"unicode/utf8"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

// MaxExternalStyleBytes caps optional host-only stylesheet storage.
const MaxExternalStyleBytes = 4 << 20

// MaxTotalBytes is the most a host may raise TotalBytes to: nthtml's own
// input ceiling, which the serialized tree must still fit.
const MaxTotalBytes = 16 << 20

// Limits bound what scripts can grow the tree into. Zero fields use defaults.
// They are deliberately at or below nthtml's document.DefaultLimits so a
// serialized tree can never exceed the renderer's own budget: Nodes and Depth
// stay under nthtml's, and TotalBytes bounds the script-mutable serialized size (escaped
// text, tags, attributes and minted ids), so a tree inside these limits never
// makes document.Render fail with ErrLimit. An optional ExternalStyleBytes
// allowance adds host-loaded CSS; the host must raise the renderer byte cap by
// the same bounded amount. The per-node TextBytes cap alone
// would not do that (8000 × 64 KiB is far over nthtml's 1 MiB input cap).
type Limits struct {
	ExternalStyleBytes int // optional separate host stylesheet allowance; zero shares TotalBytes

	Nodes      int // total live nodes (default 8000; nthtml caps parsing at 10000)
	Depth      int // nesting depth (default 48; nthtml caps at 64)
	TextBytes  int // bytes per text node or attribute value (default 64 KiB)
	Attrs      int // attributes per element (default 32)
	TotalBytes int // upper bound of Serialize() output (default 1 MiB = nthtml DefaultLimits.Bytes)
}

var DefaultLimits = Limits{Nodes: 8000, Depth: 48, TextBytes: 64 << 10, Attrs: 32, TotalBytes: 1 << 20}

// Serialized-size accounting. Every cost is an upper bound of what write()
// emits for that node, so Σ cost ≥ len(Serialize()). Elements reserve room
// for a minted ` id="nt-h-N"` (≤ 20 bytes for ids under 10^8).
const elementOverhead = 5 + 20 // '<' + '>' + '</' + '>' + minted id reserve

func textCost(s string) int { return len(html.EscapeString(s)) }
func elementCost(tag string) int {
	extra := 0
	switch tag {
	case "iframe":
		extra = 128
	case "video":
		extra = videoCost
	}
	return 2*len(tag) + elementOverhead + extra
}
func attrCost(name, value string) int { return len(name) + 4 + textCost(value) } // ' name="value"'

func nodeCost(n *Node) int {
	if n.kind == Text || n.kind == Comment {
		return textCost(n.text)
	}
	c := elementCost(n.tag) + stateCost(n)
	for _, a := range n.attrs {
		c += attrCost(a.Name, a.Value)
	}
	return c
}

var ErrLimit = errors.New("ntbrowser/dom: resource limit exceeded")

// NodeID is the only thing JavaScript ever holds. IDs are never reused within
// one Tree, so a stale handle fails closed instead of aliasing a new node.
type NodeID int

type Kind uint8

const (
	Element Kind = iota
	Text
	Comment
	ShadowRoot
	Fragment
)

type Node struct {
	templateContent, templateHost *Node
	inertDocument                 bool
	shadowRoot, shadowHost        *Node
	popoverOpen                   bool
	parserScript                  bool
	scriptStarted                 bool
	svg                           bool
	mathML                        bool // parsed in the MathML namespace, including detached fragment nodes

	id       NodeID
	kind     Kind
	tag      string  // lower-case; empty for text nodes
	text     string  // text nodes only
	attrs    []*Attr // ordered, unique keys, lower-case names
	parent   *Node
	children []*Node
	// listeners is the set of event types JS registered on this node. The
	// serializer gives such elements a stable id attribute so nthtml's
	// Box.Anchor / Result.Anchors can be mapped back to a NodeID on hit test.
	listeners map[string]struct{}
	form      *formState  // nil until a control's state changes (forms.go)
	hasFrame  bool        // of an <iframe>: a document is in it, so it can take the focus
	videos    bool        // of the document node: the profile lets the reader focus a <video>
	shape     image.Point // of a <video>'s picture, once known (SetVideoShape)
}

type Attr struct{ Name, Value string }

func (n *Node) MarkScriptStarted() { n.scriptStarted = true }
func (n *Node) ParserScript() bool { return n.parserScript }

func (n *Node) ID() NodeID    { return n.id }
func (n *Node) Kind() Kind    { return n.kind }
func (n *Node) Tag() string   { return n.tag }
func (n *Node) Text() string  { return n.text }
func (n *Node) Parent() *Node { return n.parent }
func (n *Node) NodeType() int {
	switch {
	case n.kind == Text:
		return 3
	case n.kind == Comment:
		return 8
	case n.kind == ShadowRoot || n.kind == Fragment:
		return 11
	case n.tag == "#document":
		return 9
	default:
		return 1
	}
}
func (n *Node) NodeName() string {
	switch n.NodeType() {
	case 3:
		return "#text"
	case 8:
		return "#comment"
	case 9:
		return "#document"
	case 11:
		return "#document-fragment"
	default:
		if n.svg {
			return n.LocalName()
		}
		return strings.ToUpper(n.tag)
	}
}
func (n *Node) Children() []*Node { return append([]*Node(nil), n.children...) }

// Attributes returns the current order. Attribute identities survive value
// changes; removing and re-adding a name creates a new identity.
type AttributeHandle struct{ attr *Attr }

func (h AttributeHandle) Name() string  { return h.attr.Name }
func (h AttributeHandle) Value() string { return h.attr.Value }
func (n *Node) Attributes() []AttributeHandle {
	attrs := make([]AttributeHandle, len(n.attrs))
	for i, a := range n.attrs {
		attrs[i] = AttributeHandle{a}
	}
	return attrs
}

func (n *Node) Attr(name string) (string, bool) {
	name = strings.ToLower(name)
	for _, a := range n.attrs {
		if a.Name == name {
			return a.Value, true
		}
	}
	return "", false
}

// HasListener reports whether any JS listener of the given type is attached.
func (n *Node) HasListener(typ string) bool {
	_, ok := n.listeners[typ]
	return ok
}

// Tree is single-owner: only the VM goroutine mutates it. Serialize produces
// an immutable snapshot string that may be rendered on another goroutine.
type Tree struct {
	measurements map[NodeID]*measurement
	imageWidth   int
	imageScale   float64
	toggleHook   func(*Node, bool, bool)
	mutationHook func(Mutation)
	frames       map[NodeID]FrameImage
	limits       Limits
	root         *Node // synthetic "document" node
	nodes        map[NodeID]*Node
	// detached holds every parentless non-root node: subtree roots removed
	// from the document and nodes created but not (yet) inserted. The bridge
	// releases them once no wrapper in the subtree is alive; see Release.
	detached map[NodeID]*Node
	nextID   NodeID
	live     int
	bytes    int // Σ nodeCost over live nodes; ≥ len(Serialize())
	dirty    bool
	title    string
	// Scripts collected during Parse, in document order. They are omitted
	// from the serialized HTML so nthtml never sees them (defense in depth;
	// nthtml also never executes scripts).
	Scripts []Script
	// styles holds loaded external stylesheets keyed by the raw <link href>
	// (see styles.go); the serializer writes each as a <style> twin.
	styleBytes int
	styles     map[string]*injectedStyle
	ids        map[string]bool // Serialize's id-uniqueness table, nil outside it
	// sizeVideos says that Serialize gives videos their default size, and
	// videoRuleDue that the rule for it is still to be written.
	sizeVideos, videoRuleDue bool
}

type ScriptKind uint8

const (
	ScriptClassic ScriptKind = iota
	ScriptModule
	ScriptImportMap
)

type Script struct {
	ID                     NodeID // the script element, for document.currentScript
	Kind                   ScriptKind
	HasSrc, Async, Defer   bool
	Integrity, CrossOrigin string

	Inline string // inline source; empty when HasSrc is true
	Src    string // external src as written; the host decides whether to fetch it
}

func limits(l Limits) Limits {
	d := DefaultLimits
	d.ExternalStyleBytes = max(0, min(l.ExternalStyleBytes, MaxExternalStyleBytes))
	if l.Nodes > 0 && l.Nodes < d.Nodes {
		d.Nodes = l.Nodes
	}
	if l.Depth > 0 && l.Depth < d.Depth {
		d.Depth = l.Depth
	}
	if l.TextBytes > 0 && l.TextBytes < d.TextBytes {
		d.TextBytes = l.TextBytes
	}
	if l.Attrs > 0 && l.Attrs < d.Attrs {
		d.Attrs = l.Attrs
	}
	if l.TotalBytes > 0 {
		// The byte budget alone may be raised, up to nthtml's input ceiling:
		// a host that admits a larger page body sets it to match.
		d.TotalBytes = min(l.TotalBytes, MaxTotalBytes)
	}
	return d // other values above defaults are ignored, mirroring nthtml's policy
}

// Parse builds a Tree from HTML using golang.org/x/net/html (already a
// dependency of nthtml). Script bodies are collected into t.Scripts and
// retained in the tree but omitted from rendering. Input must already be bounded by the caller.
func Parse(r io.Reader, l Limits) (*Tree, error) {
	t := &Tree{limits: limits(l), nodes: map[NodeID]*Node{}, detached: map[NodeID]*Node{}, styles: map[string]*injectedStyle{}}
	t.root = t.newNode(Element, "#document")
	delete(t.detached, t.root.id)
	doc, err := html.Parse(r)
	if err != nil {
		return nil, err
	}
	if err := t.ingest(t.root, doc, 0); err != nil {
		return nil, err
	}
	t.normalizeDetails(t.root)
	t.dirty = true
	return t, nil
}

func (t *Tree) ingest(parent *Node, src *html.Node, depth int) error {
	for c := src.FirstChild; c != nil; c = c.NextSibling {
		switch c.Type {
		case html.DoctypeNode:
			continue
		case html.CommentNode:
			n, err := t.NewComment(c.Data)
			if err != nil {
				return err
			}
			t.attach(parent, n)
		case html.TextNode:
			// Parsed scripts may exceed the per-text-node cap. Keep exact text in
			// bounded chunks, charging every chunk to the ordinary node/byte budgets.
			if parent.tag == "script" && len(c.Data) > t.limits.TextBytes {
				text := cleanText(c.Data)
				for len(text) > 0 {
					end := min(len(text), t.limits.TextBytes)
					for end < len(text) && end > 0 && !utf8.RuneStart(text[end]) {
						end--
					}
					if end == 0 {
						return fmt.Errorf("%w: script text rune exceeds text limit", ErrLimit)
					}
					n, err := t.NewText(text[:end])
					if err != nil {
						return err
					}
					t.attach(parent, n)
					text = text[end:]
				}
				continue
			}
			if strings.TrimSpace(c.Data) == "" && parent.tag != "pre" {
				if parent.tag == "#document" || parent.tag == "html" || parent.tag == "head" {
					continue
				}
			}
			n, err := t.NewText(c.Data)
			if err != nil {
				return err
			}
			t.attach(parent, n)
		case html.ElementNode:
			switch c.DataAtom {
			case atom.Title:
				if !parent.inertDocument && c.FirstChild != nil {
					t.title = c.FirstChild.Data
				}
			}
			if depth+1 > t.limits.Depth {
				return fmt.Errorf("%w: depth %d", ErrLimit, t.limits.Depth)
			}
			n, err := t.newElement(c.Data, c.Namespace == "")
			if err != nil {
				if errors.Is(err, ErrLimit) {
					return err
				}
				// A tag name the serializer could not emit safely (framework
				// or non-ASCII custom elements): keep its content, drop the
				// element. Budget failures still abort, as nthtml's would.
				if err := t.ingest(parent, c, depth); err != nil {
					return err
				}
				continue
			}
			n.mathML = c.Namespace == "math"
			n.svg = c.Namespace == "svg"
			for _, a := range c.Attr {
				if err := t.SetAttr(n, a.Key, a.Val); err != nil {
					if errors.Is(err, ErrLimit) && !strings.Contains(err.Error(), "attributes") {
						return err // the page's byte budget, not a per-element cap
					}
					continue // @click, :class, [hidden], (input), #ref, or the 33rd attribute: dropped, page kept
				}
			}
			t.attach(parent, n)
			if err := t.ingest(n.markupTarget(), c, depth+1); err != nil {
				return err
			}
			if n.tag == "script" {
				n.parserScript = true
				typ, hasType := n.Attr("type")
				kind, ok := ClassifyScriptType(typ, hasType)
				_, noModule := n.Attr("nomodule")
				if !n.inertDocument && !n.mathML && ok && !(kind == ScriptClassic && noModule) {
					src, hasSrc := n.Attr("src")
					_, asyncAttr := n.Attr("async")
					_, deferAttr := n.Attr("defer")
					integrity, _ := n.Attr("integrity")
					cors, present := n.Attr("crossorigin")
					if !present {
						if kind == ScriptModule {
							cors = "anonymous"
						} else {
							cors = "none"
						}
					} else if !strings.EqualFold(cors, "use-credentials") {
						cors = "anonymous"
					}
					sc := Script{
						ID:          n.ID(),
						Kind:        kind,
						HasSrc:      hasSrc,
						Src:         src,
						Async:       asyncAttr,
						Defer:       deferAttr,
						Integrity:   integrity,
						CrossOrigin: cors,
					}
					if !hasSrc {
						sc.Inline = TextContent(n)
					}
					t.Scripts = append(t.Scripts, sc)
				}
			}
		}
	}
	return nil
}

// ClassifyScriptType implements the HTML script-block type rules: missing or
// empty type attributes select classic JavaScript; otherwise ASCII-trimmed,
// case-folded JavaScript MIME essences select classic, "module" selects an ES
// module, and "importmap" selects an import map. Everything else (including a
// whitespace-only non-empty type attribute or JSON data block) is inert.
func ClassifyScriptType(raw string, present bool) (ScriptKind, bool) {
	if !present || raw == "" {
		return ScriptClassic, true
	}
	trimmed := strings.ToLower(strings.Trim(raw, " \t\n\r\f"))
	switch trimmed {
	case "module":
		return ScriptModule, true
	case "importmap":
		return ScriptImportMap, true
	}
	if isClassicJSMIME(trimmed) {
		return ScriptClassic, true
	}
	return 0, false
}

func isClassicJSMIME(essence string) bool {
	switch essence {
	case "text/javascript", "application/javascript", "text/ecmascript", "application/ecmascript",
		"application/x-ecmascript", "application/x-javascript", "text/javascript1.0", "text/javascript1.1",
		"text/javascript1.2", "text/javascript1.3", "text/javascript1.4", "text/javascript1.5",
		"text/jscript", "text/livescript", "text/x-ecmascript", "text/x-javascript":
		return true
	}
	return false
}

func (t *Tree) newNode(k Kind, tag string) *Node {
	t.nextID++
	n := &Node{id: t.nextID, kind: k, tag: tag}
	t.nodes[n.id] = n
	t.detached[n.id] = n // parentless until attached
	return n
}

// charge reserves delta serialized bytes or fails with ErrLimit.
func (t *Tree) charge(delta int) error {
	if delta > 0 && t.contentBytes()+delta > t.limits.TotalBytes {
		return fmt.Errorf("%w: serialized size over %d bytes", ErrLimit, t.limits.TotalBytes)
	}
	t.bytes += delta
	return nil
}

// ---- mutation API: the only entry points the JS bridge is allowed to call ----

func (t *Tree) Root() *Node          { return t.root }
func (t *Tree) Dirty() bool          { return t.dirty }
func (t *Tree) ClearDirty()          { t.dirty = false }
func (t *Tree) Node(id NodeID) *Node { return t.nodes[id] }

// Title is the document's title: the text of its first HTML <title> element
// as it is now (a script may have retitled the page), else the title parsed
// from the source. Page-controlled: the host cleans it at the terminal.
func (t *Tree) Title() string {
	if el := t.TitleElement(); el != nil {
		return TextContent(el)
	}
	return t.title
}

// TitleElement is the document's first HTML <title> element (not an SVG or
// MathML title, nor one in inert template content), or nil.
func (t *Tree) TitleElement() *Node {
	return t.find(t.root, func(n *Node) bool {
		return n.kind == Element && n.tag == "title" && !n.svg && !n.mathML && !n.inertDocument
	})
}

func (t *Tree) Body() *Node {
	return t.find(t.root, func(n *Node) bool { return n.tag == "body" })
}

func (t *Tree) NewElement(tag string) (*Node, error) { return t.newElement(tag, true) }
func (t *Tree) newElement(tag string, html bool) (*Node, error) {
	tag = strings.ToLower(tag)
	if tag == "" || tag == "#document" || !validName(tag) {
		return nil, fmt.Errorf("ntbrowser/dom: invalid tag %q", tag)
	}
	if t.live+1 > t.limits.Nodes {
		return nil, fmt.Errorf("%w: %d nodes", ErrLimit, t.limits.Nodes)
	}
	if err := t.charge(elementCost(tag)); err != nil {
		return nil, err
	}
	t.live++
	n := t.newNode(Element, tag)
	if html && tag == "template" {
		content, err := t.NewFragment()
		if err != nil {
			t.Release(n)
			return nil, err
		}
		n.templateContent, content.templateHost = content, n
		content.inertDocument = true
		delete(t.detached, content.id)
	}
	return n, nil
}

// cleanText makes page text safe to carry: invalid UTF-8 becomes U+FFFD and
// NUL is dropped, so the serializer's output is always valid UTF-8 nthtml
// accepts.
func cleanText(s string) string {
	if utf8.ValidString(s) && !strings.ContainsRune(s, 0) {
		return s
	}
	return strings.ReplaceAll(strings.ToValidUTF8(s, "\uFFFD"), "\x00", "")
}

func (t *Tree) NewText(s string) (*Node, error)    { return t.newCharacterData(Text, s) }
func (t *Tree) NewComment(s string) (*Node, error) { return t.newCharacterData(Comment, s) }

func (t *Tree) newCharacterData(kind Kind, s string) (*Node, error) {
	s = cleanText(s)
	if len(s) > t.limits.TextBytes {
		return nil, fmt.Errorf("%w: text over %d bytes", ErrLimit, t.limits.TextBytes)
	}
	if t.live+1 > t.limits.Nodes {
		return nil, fmt.Errorf("%w: %d nodes", ErrLimit, t.limits.Nodes)
	}
	if err := t.charge(textCost(s)); err != nil {
		return nil, err
	}
	t.live++
	n := t.newNode(kind, "")
	n.text = s
	return n, nil
}

func (t *Tree) SetAttr(n *Node, name, value string) error {
	name = strings.ToLower(name)
	value = cleanText(value)
	if n.kind != Element || !validName(name) {
		return errors.New("ntbrowser/dom: invalid attribute name")
	}
	if len(value) > t.limits.TextBytes {
		return fmt.Errorf("%w: attribute over %d bytes", ErrLimit, t.limits.TextBytes)
	}
	// Event-handler attributes are inert: the only way to run code is
	// addEventListener through the bridge, which the loop controls.
	if strings.HasPrefix(name, "on") {
		return nil
	}
	for i := range n.attrs {
		if n.attrs[i].Name == name {
			if err := t.charge(textCost(value) - textCost(n.attrs[i].Value)); err != nil {
				return err
			}
			old := n.attrs[i].Value
			n.attrs[i].Value = value
			t.dirty = true
			t.styleMediaDelta(n)
			t.emitMutation(Mutation{Type: "attributes", Target: n, AttributeName: name, OldValue: old, OldPresent: true})
			if name != "popover" || old != value {
				t.disclosureAttr(n, name, true)
			}
			return nil
		}
	}
	if len(n.attrs) >= t.limits.Attrs {
		return fmt.Errorf("%w: %d attributes", ErrLimit, t.limits.Attrs)
	}
	if err := t.charge(attrCost(name, value)); err != nil {
		return err
	}
	n.attrs = append(n.attrs, &Attr{name, value})
	t.dirty = true
	t.styleMediaDelta(n)
	t.emitMutation(Mutation{Type: "attributes", Target: n, AttributeName: name})
	t.disclosureAttr(n, name, false)
	return nil
}

func (t *Tree) RemoveAttr(n *Node, name string) {
	name = strings.ToLower(name)
	for i := range n.attrs {
		if n.attrs[i].Name == name {
			old := n.attrs[i].Value
			t.bytes -= attrCost(n.attrs[i].Name, n.attrs[i].Value)
			n.attrs = append(n.attrs[:i], n.attrs[i+1:]...)
			t.dirty = true
			t.styleMediaDelta(n)
			t.emitMutation(Mutation{Type: "attributes", Target: n, AttributeName: name, OldValue: old, OldPresent: true})
			if name == "open" && n.tag == "details" {
				t.toggled(n, true, false)
			}
			if name == "popover" && n.popoverOpen {
				n.popoverOpen = false
				t.toggled(n, true, false)
			}
			return
		}
	}
}

func (t *Tree) SetText(n *Node, s string) error {
	if len(s) > t.limits.TextBytes {
		return fmt.Errorf("%w: text over %d bytes", ErrLimit, t.limits.TextBytes)
	}
	s = cleanText(s)
	m := Mutation{Target: n}
	switch n.kind {
	case Text, Comment:
		if err := t.charge(textCost(s) - textCost(n.text)); err != nil {
			return err
		}
		m.Type = "characterData"
		m.OldValue = n.text
		m.OldPresent = true
		n.text = s
	case Element, ShadowRoot, Fragment: // textContent setter semantics: replace all children
		// Allocate first so a failed write leaves the children in place
		// (the bridge may retry after a GC). An empty string just clears, as
		// in browsers, and costs no node.
		var c *Node
		if s != "" {
			var err error
			if c, err = t.NewText(s); err != nil {
				return err
			}
		}
		m.Type = "childList"
		m.Removed = n.Children()
		for _, old := range n.children {
			Walk(old, func(v *Node) {
				if v.popoverOpen {
					t.SetPopoverOpen(v, false)
				}
			})
			old.parent = nil
			t.detached[old.id] = old // the bridge releases them once unreferenced
		}
		n.children = nil
		if c != nil {
			t.attach(n, c)
			m.Added = []*Node{c}
		}
	}
	t.dirty = true
	if m.Type != "childList" || len(m.Added)+len(m.Removed) > 0 {
		t.emitMutation(m)
	}
	return nil
}

// TextContent concatenates descendant text, like the DOM getter.
func TextContent(n *Node) string {
	if n.kind == Text || n.kind == Comment {
		return n.text
	}
	var b strings.Builder
	var walk func(*Node)
	walk = func(n *Node) {
		if n.kind == Text {
			b.WriteString(n.text)
		}
		for _, c := range n.children {
			walk(c)
		}
	}
	walk(n)
	return b.String()
}

func (t *Tree) Append(parent, child *Node) error {
	return t.InsertBefore(parent, child, nil)
}

func (t *Tree) InsertBefore(parent, child, ref *Node) error {
	if child.kind == Fragment || parent.NodeType() == 9 {
		return t.ChangeChildren(parent, []*Node{child}, ref, nil, false)
	}
	if (parent.kind != Element && parent.kind != ShadowRoot && parent.kind != Fragment) || parent == child || child.NodeType() == 9 || child.kind == ShadowRoot {
		return errors.New("ntbrowser/dom: invalid parent")
	}
	for a := parent; a != nil; a = a.ownerParent() {
		if a == child {
			return errors.New("ntbrowser/dom: cycle")
		}
	}
	if depthOf(parent)+height(child) > t.limits.Depth {
		return fmt.Errorf("%w: depth %d", ErrLimit, t.limits.Depth)
	}
	if ref != nil && ref.parent != parent {
		return errors.New("ntbrowser/dom: reference node is not a child")
	}
	if ref == child {
		return nil // insertBefore(node, node) is a move to its own place: no-op
	}
	if child.parent != nil {
		t.Detach(child)
	}
	if ref == nil {
		t.attach(parent, child)
		t.dirty = true
		previous, next := child.Siblings()
		t.emitMutation(Mutation{Type: "childList", Target: parent, Added: []*Node{child}, PreviousSibling: previous, NextSibling: next})
		t.normalizeInsertedDetails(child)
		return nil
	}
	for i, c := range parent.children {
		if c == ref {
			parent.children = append(parent.children[:i], append([]*Node{child}, parent.children[i:]...)...)
			child.setOwner(parent.inertDocument)
			child.parent = parent
			delete(t.detached, child.id)
			t.dirty = true
			previous, next := child.Siblings()
			t.emitMutation(Mutation{Type: "childList", Target: parent, Added: []*Node{child}, PreviousSibling: previous, NextSibling: next})
			t.normalizeInsertedDetails(child)
			return nil
		}
	}
	// Unreachable after the checks above; if it ever happens the child is
	// parentless and must stay reapable.
	t.detached[child.id] = child
	return errors.New("ntbrowser/dom: reference node is not a child")
}

// Detach removes the subtree from its parent but keeps it alive: browser
// semantics, where a removed node stays usable through JS references and can
// be re-inserted. Detached roots count toward the node budget until Release.
func (t *Tree) Detach(n *Node) {
	if n == t.root || n.parent == nil {
		return
	}
	parent := n.parent
	previous, next := n.Siblings()
	Walk(n, func(c *Node) {
		if c.popoverOpen {
			t.SetPopoverOpen(c, false)
		}
	})
	t.detach(n)
	t.detached[n.id] = n
	t.dirty = true
	t.emitMutation(Mutation{Type: "childList", Target: parent, Removed: []*Node{n}, PreviousSibling: previous, NextSibling: next})
}

// Release frees a detached subtree. The bridge calls it when no JS wrapper
// for any node in the subtree is alive any more (or never existed).
func (t *Tree) Release(n *Node) {
	if n.ownerParent() != nil || n == t.root {
		return // attached nodes are never released
	}
	delete(t.detached, n.id)
	t.release(n)
}

// Attached reports whether n is reachable from the document root.
func (t *Tree) Attached(n *Node) bool { return t.RootOf(n) == t.root }

// RootOf returns the topmost ancestor: the document root, or a detached root.
func (t *Tree) RootOf(n *Node) *Node {
	for n.parent != nil {
		n = n.parent
	}
	return n
}

// Live is the number of nodes counted against the budget, attached or not.
func (t *Tree) Live() int { return t.live }

// Walk visits n and its descendants in document order.
func Walk(n *Node, fn func(*Node)) {
	fn(n)
	for _, c := range n.children {
		Walk(c, fn)
	}
}

func (t *Tree) AddListener(n *Node, typ string) {
	if n.listeners == nil {
		n.listeners = map[string]struct{}{}
	}
	if _, had := n.listeners[typ]; !had {
		n.listeners[typ] = struct{}{}
		// An element that can be clicked needs an anchor name in the raster.
		if _, hasID := n.Attr("id"); !hasID && n.kind == Element {
			t.dirty = true
		}
	}
}

func (t *Tree) RemoveListener(n *Node, typ string) { delete(n.listeners, typ) }

// ByID resolves an id attribute (including synthetic ones from Serialize).
func (t *Tree) ByID(id string) *Node {
	if n, ok := parseSynthetic(id); ok {
		if node := t.nodes[n]; node != nil && t.Attached(node) {
			return node
		}
		return nil
	}
	return t.find(t.root, func(n *Node) bool { v, ok := n.Attr("id"); return ok && v == id })
}

// maxSelectorWork bounds the nodes one Query may visit inside :has()
// subtree searches, on top of the single tree walk; past it the query fails
// instead of running quadratically on a deep page.
const maxSelectorWork = 1 << 20

// queryState carries the per-Query :has() work budget to predicates.
type queryState struct {
	work     int
	exceeded bool
}

// Query supports tag, #id, .class, attribute presence and value suffixes
// ([a], [a=v], [a~=v], [a|=v], [a^=v], [a$=v], [a*=v]), a trailing
// :has(relative selector) with descendant or leading-child combinators,
// descendant combinations and comma-separated selector lists. Anything
// richer throws in JS. Results are in tree order and never repeat an element.
func (t *Tree) Query(from *Node, selector string, all bool) ([]*Node, error) {
	groups, splitErr := selectorGroups(selector)
	if splitErr != nil {
		return nil, errors.New("ntbrowser/dom: unsupported selector")
	}
	q := &queryState{}
	chains := make([]selectorChain, 0, len(groups))
	for _, group := range groups {
		preds, err := compoundChain(group, q, true)
		if err != nil {
			return nil, err
		}
		chains = append(chains, preds)
	}
	matches := func(c *Node) bool {
		for _, preds := range chains {
			if preds.matches(c, from, false) {
				return true
			}
		}
		return false
	}
	var out []*Node
	var walk func(n *Node) bool
	walk = func(n *Node) bool {
		for _, c := range n.children {
			if c.kind == Element && matches(c) {
				out = append(out, c)
				if !all {
					return true
				}
			}
			if walk(c) {
				return true
			}
		}
		return false
	}
	walk(from)
	if q.exceeded {
		return nil, fmt.Errorf("%w: selector work over %d nodes", ErrLimit, maxSelectorWork)
	}
	return out, nil
}

// A chain consists of groups of direct-child compounds separated by
// descendant combinators. Both selectors and relative :has queries use it.
type selectorChain [][]func(*Node) bool

func compoundChain(group string, q *queryState, allowHas bool) (selectorChain, error) {
	parts, err := selectorParts(group)
	if err != nil {
		return nil, err
	}
	var chain selectorChain
	direct := false
	count := 0
	for _, p := range parts {
		if p == ">" {
			if direct || count == 0 {
				return nil, errors.New("unexpected child combinator")
			}
			direct = true
			continue
		}
		count++
		if count > 8 {
			return nil, errors.New("too many selector compounds")
		}
		pred, err := compoundPredicate(p, q, allowHas)
		if err != nil {
			return nil, err
		}
		if !direct {
			chain = append(chain, nil)
		}
		chain[len(chain)-1] = append(chain[len(chain)-1], pred)
		direct = false
	}
	if direct || count == 0 {
		return nil, errors.New("incomplete selector")
	}
	return chain, nil
}

func (chain selectorChain) matches(n, stop *Node, anchoredChild bool) bool {
	for i := len(chain) - 1; i >= 0; i-- {
		group := chain[i]
		for {
			if n == nil || n == stop {
				return false
			}
			parent := n
			matched := true
			for j := len(group) - 1; j >= 0; j-- {
				if parent == nil || parent == stop || !group[j](parent) {
					matched = false
					break
				}
				parent = parent.parent
			}
			if matched && (i != 0 || !anchoredChild || parent == stop) {
				n = parent
				break
			}
			if i == len(chain)-1 {
				return false
			}
			n = n.parent
		}
	}
	return true
}

// compoundPredicate handles an optional trailing :has(...) on a compound and
// delegates the rest to simplePredicate.
func compoundPredicate(p string, q *queryState, allowHas bool) (func(*Node) bool, error) {
	// Parentheses inside a quoted attribute value are ordinary text.
	at := -1
	for i := 0; i < len(p); i++ {
		if p[i] == '[' {
			end := closingBracket(p[i:])
			if end < 0 {
				return nil, errors.New("unclosed attribute selector")
			}
			i += end
		} else if strings.HasPrefix(p[i:], ":has(") {
			at = i
			break
		}
	}
	if at < 0 {
		return simplePredicate(p)
	}
	if !allowHas || !strings.HasSuffix(p, ")") || strings.Contains(p[at+5:], ":has(") {
		return nil, fmt.Errorf("ntbrowser/dom: unsupported selector %q", p)
	}
	base := p[:at]
	if base == "" {
		base = "*"
	}
	basePred, err := simplePredicate(base)
	if err != nil {
		return nil, err
	}
	arg := strings.Trim(p[at+5:len(p)-1], " \t\r\n\f")
	child := false
	if rest, ok := strings.CutPrefix(arg, ">"); ok {
		child = true
		arg = strings.TrimLeft(rest, " \t\r\n\f")
	}
	if arg == "" || strings.ContainsAny(arg, ",>+~()") {
		return nil, fmt.Errorf("ntbrowser/dom: unsupported selector %q", p)
	}
	chain, err := compoundChain(arg, q, false)
	if err != nil {
		return nil, err
	}
	h := hasTest{preds: chain, child: child, q: q}
	return func(n *Node) bool { return basePred(n) && h.match(n) }, nil
}

// hasTest is a :has() argument: a descendant chain that must occur inside
// the candidate, anchored on a direct child when the argument began with >.
type hasTest struct {
	preds selectorChain
	child bool
	q     *queryState
}

func (h hasTest) match(root *Node) bool {

	var walk func(n *Node) bool
	walk = func(n *Node) bool {
		for _, c := range n.children {
			h.q.work++
			if h.q.work > maxSelectorWork {
				h.q.exceeded = true
				return false
			}
			if c.kind == Element && h.preds.matches(c, root, h.child) {
				return true
			}
			if walk(c) {
				return true
			}
			if h.q.exceeded {
				return false
			}
		}
		return false
	}
	return walk(root)
}

func simplePredicate(p string) (func(*Node) bool, error) {
	for _, pseudo := range []string{":popover-open", ":open"} {
		if strings.HasSuffix(p, pseudo) {
			base := strings.TrimSuffix(p, pseudo)
			if base == "" {
				base = "*"
			}
			if strings.Contains(base, ":") {
				return nil, errors.New("unsupported compound pseudo-class")
			}
			pred, err := simplePredicate(base)
			if err != nil {
				return nil, err
			}
			return func(n *Node) bool {
				if !pred(n) {
					return false
				}
				if pseudo == ":popover-open" {
					return n.popoverOpen
				}
				_, open := n.Attr("open")
				return open && (n.tag == "details" || n.tag == "dialog")
			}, nil
		}
	}

	if first := strings.IndexByte(p, '['); first >= 0 {
		base := p[:first]
		if base == "" {
			base = "*"
		}
		pred, err := simplePredicate(base)
		if err != nil {
			return nil, err
		}
		var attrs []attrTest
		rest := p[first:]
		for len(rest) > 0 {
			if rest[0] != '[' || len(attrs) >= 8 {
				return nil, fmt.Errorf("ntbrowser/dom: unsupported selector %q", p)
			}
			end := closingBracket(rest)
			if end < 0 {
				return nil, fmt.Errorf("ntbrowser/dom: unsupported selector %q", p)
			}
			test, ok := parseAttrTest(rest[1:end])
			if !ok {
				return nil, fmt.Errorf("ntbrowser/dom: unsupported selector %q", p)
			}
			attrs = append(attrs, test)
			rest = rest[end+1:]
		}
		return func(n *Node) bool {
			if !pred(n) {
				return false
			}
			for _, a := range attrs {
				if !a.match(n) {
					return false
				}
			}
			return true
		}, nil
	}
	if strings.ContainsAny(p, "[]()") {
		return nil, fmt.Errorf("ntbrowser/dom: unsupported selector %q", p)
	}

	// A compound: optional tag or *, then any number of #id and .class
	// tests (div.box, a#top.active, .one.two). Each piece must be a name.
	rest := p
	var tests []func(*Node) bool
	if cut := strings.IndexAny(rest, "#."); cut != 0 {
		head := rest
		if cut > 0 {
			head, rest = rest[:cut], rest[cut:]
		} else {
			rest = ""
		}
		switch {
		case head == "*":
		case validName(head) && !strings.ContainsAny(head, ":|"): // pseudo-classes and namespaces are not supported
			tag := strings.ToLower(head)
			tests = append(tests, func(n *Node) bool { return n.tag == tag })
		default:
			return nil, fmt.Errorf("ntbrowser/dom: unsupported selector %q", p)
		}
	}
	for len(rest) > 0 && len(tests) < 8 {
		kind := rest[0]
		end := strings.IndexAny(rest[1:], "#.")
		var name string
		if end < 0 {
			name, rest = rest[1:], ""
		} else {
			name, rest = rest[1:end+1], rest[end+1:]
		}
		if !validName(name) || strings.ContainsAny(name, ":|") {
			return nil, fmt.Errorf("ntbrowser/dom: unsupported selector %q", p)
		}
		if kind == '#' {
			tests = append(tests, func(n *Node) bool { v, ok := n.Attr("id"); return ok && v == name })
		} else {
			tests = append(tests, func(n *Node) bool { return hasClass(n, name) })
		}
	}
	if len(rest) > 0 {
		return nil, fmt.Errorf("ntbrowser/dom: unsupported selector %q", p)
	}
	return func(n *Node) bool {
		for _, test := range tests {
			if !test(n) {
				return false
			}
		}
		return true
	}, nil
}

// attrTest is one bracketed attribute condition: presence when op is empty,
// otherwise a CSS attribute value comparison. Values are case-sensitive.
type attrTest struct {
	name, op, value string
}

func (a attrTest) match(n *Node) bool {
	v, ok := n.Attr(a.name)
	if !ok {
		return false
	}
	switch a.op {
	case "":
		return true
	case "=":
		return v == a.value
	case "~=":
		if a.value == "" || strings.ContainsAny(a.value, " \t\r\n\f") {
			return false
		}
		for _, word := range strings.Fields(v) {
			if word == a.value {
				return true
			}
		}
		return false
	case "|=":
		return v == a.value || strings.HasPrefix(v, a.value+"-")
	case "^=":
		return a.value != "" && strings.HasPrefix(v, a.value)
	case "$=":
		return a.value != "" && strings.HasSuffix(v, a.value)
	case "*=":
		return a.value != "" && strings.Contains(v, a.value)
	}
	return false
}

// closingBracket finds the ']' that ends the condition opened at rest[0],
// skipping brackets inside a quoted value; -1 when the condition never closes.
func closingBracket(rest string) int {
	var quote byte
	for i := 1; i < len(rest); i++ {
		c := rest[i]
		switch {
		case quote != 0:
			if c == quote {
				quote = 0
			}
		case c == '"' || c == '\'':
			quote = c
		case c == ']':
			return i
		}
	}
	return -1
}

// parseAttrTest reads the inside of one bracket pair: a name, optionally an
// operator and a value that is either a quoted string or an identifier.
// Backslash escapes, namespaces and case flags are not supported.
func parseAttrTest(body string) (attrTest, bool) {
	const space = " \t\r\n\f"
	body = strings.Trim(body, space)
	eq := strings.IndexByte(body, '=')
	if eq < 0 {
		if !validName(body) || strings.ContainsAny(body, ":|") {
			return attrTest{}, false
		}
		return attrTest{name: strings.ToLower(body)}, true
	}
	name, op := body[:eq], "="
	if eq > 0 && strings.IndexByte("~|^$*", body[eq-1]) >= 0 {
		name, op = body[:eq-1], body[eq-1:eq+1]
	}
	name = strings.TrimRight(name, space)
	if !validName(name) || strings.ContainsAny(name, ":|") {
		return attrTest{}, false
	}
	value := strings.TrimLeft(body[eq+1:], space)
	switch {
	case value == "":
		return attrTest{}, false
	case value[0] == '"' || value[0] == '\'':
		if len(value) < 2 || value[len(value)-1] != value[0] || strings.ContainsAny(value[1:len(value)-1], "\\\n") {
			return attrTest{}, false
		}
		value = value[1 : len(value)-1]
	case !validName(value) || strings.ContainsAny(value, ":|"):
		return attrTest{}, false
	}
	return attrTest{name: strings.ToLower(name), op: op, value: value}, true
}

func hasClass(n *Node, cls string) bool {
	v, _ := n.Attr("class")
	for _, c := range strings.Fields(v) {
		if c == cls {
			return true
		}
	}
	return false
}

// ---- serialization: the frame handed to nthtml ----

// Serialize writes the tree as HTML that nthtml's document.Parse accepts.
// <script> nodes are omitted from rendering. Elements with listeners,
// and focusable elements, that have no id get a synthetic id so nthtml's
// Result.Anchors / Box.Anchor can be mapped back to NodeIDs for hit testing
// and focus. Form controls are written with their current state (forms.go).
// Text and attribute values are escaped by x/net/html, so a script cannot
// smuggle markup through textContent or setAttribute.
func (t *Tree) Serialize() string {
	html, _ := t.serializePresentation()
	return html
}

func (t *Tree) serializePresentation() (string, []string) {
	var openPopovers []string
	var b strings.Builder
	seen := map[string]bool{} // hrefs whose <style> twin was written in this call
	t.ids = map[string]bool{} // ids already written in this call (frameID)
	t.sizeVideos = t.root.videos && t.find(t.root, func(n *Node) bool { return n.tag == "video" }) != nil
	t.videoRuleDue = t.sizeVideos
	t.write(&b, t.root, seen, false, &openPopovers)
	t.ids = nil
	t.releaseOrphanStyles(seen)
	return b.String(), openPopovers
}

// inSVG is true inside an <svg> subtree (SVG namespace), where names are
// written with their SVG spelling (svgcase.go).
func (t *Tree) write(b *strings.Builder, n *Node, seen map[string]bool, inSVG bool, openPopovers *[]string) {
	switch n.kind {
	case Text:
		if n.parent != nil && (n.parent.tag == "style") {
			b.WriteString(sanitizeCSS(n.text)) // style text is raw, not escaped
			return
		}
		b.WriteString(html.EscapeString(n.text))
		return
	case Element:
		if f, ok := t.frames[n.id]; ok && n.tag == "iframe" {
			t.writeFrame(b, n, f, openPopovers)
			return
		}
		if n.unwritten() {
			return
		}
		inSVG = inSVG || n.tag == "svg"
		tag := svgName(svgTagNames, n.tag, inSVG)
		if n.tag != "#document" {
			b.WriteByte('<')
			b.WriteString(tag)
			own, _ := n.Attr("id")
			id := frameID(n, t.ids[own])
			if m := t.measurements[n.id]; m != nil {
				if id == "" || t.ids[own] || strings.HasPrefix(own, syntheticPrefix) {
					id = syntheticID(n.id)
				}
				m.anchor = id
			}
			if n.popoverOpen {
				*openPopovers = append(*openPopovers, id)
			}
			if own != "" {
				t.ids[own] = true
			}
			selected := ""
			if n.tag == "img" && t.imageWidth > 0 {
				src, _ := n.Attr("src")
				if best, _ := t.ImageSource(n); best != src {
					selected = best
				}
			}
			attrs := n.attrs
			if n.tag == "video" && t.sizeVideos && !inSVG {
				attrs = videoAttrs(n)
			}
			for _, a := range attrs {
				if selected != "" {
					// The selected URL is charged to srcset. Emit it once.
					switch a.Name {
					case "src":
						continue
					case "srcset":
						a = &Attr{Name: "src", Value: selected}
					}
				}
				if skipState(n, a.Name) || (a.Name == "id" && a.Value != id) {
					continue // a replaced id is written below, as frameID decided
				}
				b.WriteByte(' ')
				b.WriteString(svgName(svgAttrNames, a.Name, inSVG))
				b.WriteString(`="`)
				b.WriteString(html.EscapeString(a.Value))
				b.WriteByte('"')
			}
			writeState(b, n)
			if id != "" && id != own {
				b.WriteString(` id="`)
				b.WriteString(html.EscapeString(id))
				b.WriteByte('"')
			}
			b.WriteByte('>')
			if n.tag == "head" && t.videoRuleDue {
				t.videoRuleDue = false
				b.WriteString(videoRule)
			}
		}
		if n.tag == "textarea" && n.form != nil && n.form.dirtyValue {
			if strings.HasPrefix(n.form.value, "\n") {
				b.WriteByte('\n') // the parser drops one leading newline in <textarea>
			}
			b.WriteString(html.EscapeString(n.form.value))
			b.WriteString("</textarea>")
			return
		}
		childSVG := inSVG && n.tag != "foreignobject" // foreignObject content is HTML again
		for _, c := range n.children {
			t.write(b, c, seen, childSVG, openPopovers)
		}
		if n.tag != "#document" && !voidElement(n.tag) {
			b.WriteString("</")
			b.WriteString(tag)
			b.WriteByte('>')
		}
		if n.tag == "link" {
			t.writeStyleTwin(b, n, seen)
		}
	}
}

// unwritten reports an element that no frame has, with all that is in it.
// Scripting is on: <noscript> content is never shown (decision 18).
func (n *Node) unwritten() bool { return n.tag == "script" || n.tag == "noscript" }

// sanitizeCSS only prevents a </style> break-out, for inline <style> text and
// for injected external sheets alike; nthtml's own CSS parser enforces rule
// budgets, and url() resources reach it only through Options.BackgroundImages.
func sanitizeCSS(s string) string { return strings.ReplaceAll(s, "</", "<\\/") }

const syntheticPrefix = "nt-h-"

func syntheticID(id NodeID) string { return fmt.Sprintf("%s%d", syntheticPrefix, int(id)) }

func parseSynthetic(s string) (NodeID, bool) {
	if !strings.HasPrefix(s, syntheticPrefix) {
		return 0, false
	}
	var n int
	if _, err := fmt.Sscanf(s[len(syntheticPrefix):], "%d", &n); err != nil {
		return 0, false
	}
	return NodeID(n), true
}

// ---- internals ----

func (t *Tree) attach(p, c *Node) {
	c.setOwner(p.inertDocument)
	c.parent = p
	p.children = append(p.children, c)
	delete(t.detached, c.id)
}

func (t *Tree) detach(c *Node) {
	p := c.parent
	for i, s := range p.children {
		if s == c {
			p.children = append(p.children[:i], p.children[i+1:]...)
			break
		}
	}
	c.parent = nil
}

func (t *Tree) release(n *Node) {
	if n.templateContent != nil {
		t.release(n.templateContent)
	}
	delete(t.measurements, n.id)
	delete(t.nodes, n.id)
	delete(t.detached, n.id)
	t.live--
	t.bytes -= nodeCost(n)
	if n.shadowRoot != nil {
		t.release(n.shadowRoot)
	}
	for _, c := range n.children {
		t.release(c)
	}
}

// Bytes is the accounted upper bound of len(Serialize()).
func (t *Tree) Bytes() int { return t.bytes }

func (t *Tree) find(from *Node, pred func(*Node) bool) *Node {
	if pred(from) {
		return from
	}
	for _, c := range from.children {
		if r := t.find(c, pred); r != nil {
			return r
		}
	}
	return nil
}

func depthOf(n *Node) int {
	d := 0
	for ; n != nil; n = n.ownerParent() {
		d++
	}
	return d
}

func height(n *Node) int {
	h := 0
	if n.templateContent != nil {
		h = height(n.templateContent)
	}
	if n.shadowRoot != nil {
		h = max(h, height(n.shadowRoot))
	}
	for _, c := range n.children {
		h = max(h, height(c))
	}
	return h + 1
}

func validName(s string) bool {
	if s == "" || len(s) > 64 {
		return false
	}
	for i, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z':
		case i > 0 && (r >= '0' && r <= '9' || r == '-' || r == '_' || r == ':'):
		default:
			return false
		}
	}
	return true
}

func voidElement(tag string) bool {
	switch tag {
	case "br", "hr", "img", "meta", "link", "input", "col", "wbr":
		return true
	}
	return false
}

// DetachedRoots lists subtree roots removed from the document and not released.
func (t *Tree) DetachedRoots() []*Node {
	out := make([]*Node, 0, len(t.detached))
	for _, n := range t.detached {
		out = append(out, n)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].id < out[j].id })
	return out
}

// Listeners lists nodes that registered a listener of typ, in document order.
// The loop uses it to decide whether a terminal event is worth forwarding.
func (t *Tree) Listeners(typ string) []*Node {
	var out []*Node
	for _, n := range t.nodes {
		if n.HasListener(typ) {
			out = append(out, n)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].id < out[j].id })
	return out
}

// contentBytes excludes host-only sheets only when a separate allowance exists.
func (t *Tree) contentBytes() int {
	if t.limits.ExternalStyleBytes > 0 {
		return t.bytes - t.styleBytes
	}
	return t.bytes
}
