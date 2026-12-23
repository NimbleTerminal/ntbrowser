// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

package jsvm

import (
	"errors"
	"image"
	"runtime"
	"strings"
	"time"
	"weak"

	"github.com/grafana/sobek"

	"nimbleterminal.dev/ntbrowser/dom"
)

// Element wrappers are ordinary JS objects whose prototype carries the
// methods. A wrapper carries a symbol-keyed integer NodeID; event state lives
// in a private WeakMap, inaccessible to page code. Every method resolves the ID through
// the Tree on each call, so no Go pointer is ever reachable from JavaScript
// (ToValue is never called on a *dom.Node or any struct).
//
// Lifetime (browser semantics, arbitrary pages): a removed node stays alive
// while JavaScript references it and can be re-inserted. The bridge holds
// wrappers in two maps:
//
//   - weak:   every wrapper, as a weak.Pointer. JS unreachability is Go
//             unreachability in Goja, so the GC collects dropped wrappers
//             and runtime.AddCleanup reports the NodeID to the sandbox.
//   - strong: wrappers of *attached* nodes that carry listeners. A listener
//             on an attached element must keep firing even when the page
//             forgot the element, so those cannot be weak.
//
// Detaching a subtree demotes its wrappers to weak only; re-attaching
// promotes listener-bearing ones back. When a cleanup reports a node whose
// detached root has no live wrapper left, the subtree is released from the
// node budget.

func (s *Sandbox) wrap(n *dom.Node) sobek.Value {
	if n == nil {
		return sobek.Null()
	}
	if n == s.tree.Root() && s.docObj != nil {
		return s.docObj
	}
	if w := s.liveWrapper(n.ID()); w != nil {
		return w
	}
	w := s.vm.NewObject()
	_ = w.SetPrototype(s.elemProto)
	switch {
	case n.Kind() == dom.Comment || n.Kind() == dom.Text:
		_ = w.SetPrototype(s.characterProto)
	case n.Kind() == dom.Fragment:
		_ = w.SetPrototype(s.fragmentProto)
	case n.Kind() == dom.ShadowRoot:
		_ = w.SetPrototype(s.shadowProto)
	case n.TemplateContent() != nil:
		_ = w.SetPrototype(s.templateProto)
	case n.NamespaceURI() == dom.HTMLNamespace:
		_ = w.SetPrototype(s.htmlProto)
	}
	if n.Tag() == "a" {
		_ = w.SetPrototype(s.anchorProto)
	}
	if n.Tag() == "img" {
		_ = w.SetPrototype(s.imageProto)
	}
	if n.Tag() == "iframe" {
		_ = w.SetPrototype(s.iframeProto)
	}
	if n.Tag() == "video" && n.NamespaceURI() == dom.HTMLNamespace {
		_ = w.SetPrototype(s.videoProto)
	}
	if n.Kind() == dom.ShadowRoot {
		defineFrozen(w, "mode", s.vm.ToValue("open"))
		s.accessor(w, "host", func(sobek.Value) sobek.Value { return s.wrap(n.ShadowHost()) }, nil)
	}
	if n.Tag() == "link" {
		s.accessor(w, "rel", func(sobek.Value) sobek.Value { v, _ := n.Attr("rel"); return s.vm.ToValue(v) },
			func(_, v sobek.Value) { s.must(s.tree.SetAttr(n, "rel", v.String())) })
	}
	if n.Tag() == "script" {
		_ = w.SetPrototype(s.scriptProto)
	}
	_ = w.DefineDataPropertySymbol(s.nodeSym, s.vm.ToValue(int(n.ID())), sobek.FLAG_FALSE, sobek.FLAG_FALSE, sobek.FLAG_FALSE)
	s.registerEventTarget(w, n.ID())
	s.weakW[n.ID()] = weak.Make(w)
	// The cleanup closure must not reference w (it would never be collected).
	// It references the sandbox, which holds w only weakly.
	runtime.AddCleanup(w, s.collectedCleanup, n.ID())
	if _, waiting := s.parserScripts[n.ID()]; waiting {
		s.parserScripts[n.ID()] = w
	}
	return w
}

// collectedCleanup runs on the GC's cleanup goroutine; it only enqueues.
func (s *Sandbox) collectedCleanup(id dom.NodeID) {
	s.collectedMu.Lock()
	s.collected = append(s.collected, id)
	s.collectedMu.Unlock()
}

func (s *Sandbox) liveWrapper(id dom.NodeID) *sobek.Object {
	if w, ok := s.strong[id]; ok {
		return w
	}
	if wp, ok := s.weakW[id]; ok {
		if w := wp.Value(); w != nil {
			return w
		}
		delete(s.weakW, id)
	}
	return nil
}

// reap drains cleanup reports (on the VM goroutine) and releases detached
// subtrees that no wrapper keeps alive. Called at the start of every Run and
// after a budget-triggered GC.
func (s *Sandbox) reap() {
	s.collectedMu.Lock()
	ids := s.collected
	s.collected = nil
	s.collectedMu.Unlock()
	for _, id := range ids {
		if wp, ok := s.weakW[id]; ok && wp.Value() == nil {
			delete(s.weakW, id)
			s.forgetCounts(id)
		}
	}
	for _, root := range s.tree.DetachedRoots() {
		if !s.anyLiveWrapper(root) {
			dom.WalkOwned(root, func(n *dom.Node) { s.forgetCounts(n.ID()); delete(s.weakW, n.ID()); delete(s.images, n.ID()) })
			s.tree.Release(root)
		}
	}
	for id := range s.scripts {
		if s.tree.Node(id) == nil {
			delete(s.scripts, id)
		}
	}
	for id := range s.videos {
		if s.tree.Node(id) == nil {
			delete(s.videos, id)
		}
	}
	if s.active != 0 && s.tree.Node(s.active) == nil {
		s.active = 0
	}
}

func (s *Sandbox) anyLiveWrapper(root *dom.Node) bool {
	alive := false
	dom.WalkOwned(root, func(n *dom.Node) {
		if s.foreignPins[n.ID()] > 0 || s.mutationPins[n.ID()] > 0 {
			alive = true
		}
		if st := s.images[n.ID()]; st != nil && st.pin != nil {
			alive = true
		}
		if !alive && s.liveWrapper(n.ID()) != nil {
			alive = true
		}
	})
	return alive
}

// onDetach/onAttach keep the strong map consistent with attachment.
func (s *Sandbox) onDetach(root *dom.Node) {
	dom.WalkOwned(root, func(n *dom.Node) { delete(s.strong, n.ID()) })
	if s.active != 0 && s.tree.Node(s.active) != nil && s.tree.RootOf(s.tree.Node(s.active)) == root {
		s.active = 0 // focus leaves with the subtree, as in browsers
	}
}

func (s *Sandbox) onAttach(root *dom.Node) {
	dom.WalkOwned(root, func(n *dom.Node) {
		if len(s.listenCount[n.ID()]) > 0 && s.tree.ComposedRoot(n) == s.tree.Root() {
			if w := s.liveWrapper(n.ID()); w != nil {
				s.strong[n.ID()] = w
			}
		}
	})
}

// node resolves `this` to a live node or throws a TypeError into JS.
func (s *Sandbox) node(this sobek.Value) *dom.Node {
	obj, ok := this.(*sobek.Object)
	if !ok {
		panic(s.vm.NewTypeError("Illegal invocation"))
	}
	idv := obj.GetSymbol(s.nodeSym)
	if idv == nil {
		panic(s.vm.NewTypeError("Illegal invocation"))
	}
	n := s.tree.Node(dom.NodeID(idv.ToInteger()))
	if n == nil {
		panic(s.vm.NewTypeError("node has been released"))
	}
	return n
}

func (s *Sandbox) nodeArg(v sobek.Value) *dom.Node {
	if sobek.IsUndefined(v) || sobek.IsNull(v) {
		panic(s.vm.NewTypeError("parameter is not a Node"))
	}
	return s.node(v)
}

func (s *Sandbox) throw(err error) {
	panic(jsError(s.vm, err)) // catchable by the page; a budget failure reads like a RangeError
}

// collectNow is the budget-pressure path: force a GC, give the cleanup
// goroutine a bounded window to report collected wrappers, and reap. It runs
// only when a budget is exceeded, so steady-state pages pay nothing, and the
// window (10 ms) fits inside the default 50 ms slice.
func (s *Sandbox) collectNow() {
	if s.running {
		defer s.wd.pause()() // Go-side GC time is not billed to the script
	}
	runtime.GC()
	deadline := time.Now().Add(10 * time.Millisecond)
	for time.Now().Before(deadline) {
		s.reap()
		time.Sleep(500 * time.Microsecond)
	}
	s.reap()
}

// underPressure retries a budget-limited tree operation once after a forced
// collection, so a page that dropped its references is not punished for the
// GC not having run yet.
func (s *Sandbox) underPressure(op func() error) {
	err := op()
	if errors.Is(err, dom.ErrLimit) {
		s.collectNow()
		err = op()
	}
	s.must(err)
}

func (s *Sandbox) must(err error) {
	if err != nil {
		s.throw(err)
	}
}

func (s *Sandbox) method(obj *sobek.Object, name string, fn func(call sobek.FunctionCall) sobek.Value) {
	defineFrozen(obj, name, s.vm.ToValue(fn))
}

func (s *Sandbox) accessor(obj *sobek.Object, name string, get func(sobek.Value) sobek.Value, set func(sobek.Value, sobek.Value)) {
	s.accessorWith(obj, name, get, set, false)
}

// accessorWith defines an accessor; configurable ones let page script
// redefine the property, which a top-level `function onclick() {}` must be
// able to do on the global object (hn.js declares one) just as it shadows
// the inherited handler in a browser.
func (s *Sandbox) accessorWith(obj *sobek.Object, name string, get func(sobek.Value) sobek.Value, set func(sobek.Value, sobek.Value), configurable bool) {
	var setter sobek.Value
	if set != nil {
		setter = s.vm.ToValue(func(call sobek.FunctionCall) sobek.Value { set(call.This, call.Argument(0)); return sobek.Undefined() })
	}
	getter := s.vm.ToValue(func(call sobek.FunctionCall) sobek.Value { return get(call.This) })
	conf := sobek.FLAG_FALSE
	if configurable {
		conf = sobek.FLAG_TRUE
	}
	_ = obj.DefineAccessorProperty(name, getter, setter, conf, sobek.FLAG_TRUE)
}

func (s *Sandbox) buildElementProto() *sobek.Object {
	vm := s.vm
	p := vm.NewObject()
	s.nodeProto = vm.NewObject()
	_ = s.nodeProto.SetPrototype(s.eventTargetProto)
	s.fragmentProto = vm.NewObject()
	_ = s.fragmentProto.SetPrototype(s.nodeProto)
	s.accessor(p, "tagName", func(t sobek.Value) sobek.Value {
		n := s.node(t)
		if n.Kind() != dom.Element {
			return vm.ToValue("")
		}
		return vm.ToValue(n.NodeName())
	}, nil)
	s.accessor(p, "namespaceURI", func(t sobek.Value) sobek.Value {
		ns := s.node(t).NamespaceURI()
		if ns == "" {
			return sobek.Null()
		}
		return vm.ToValue(ns)
	}, nil)
	s.accessor(p, "localName", func(t sobek.Value) sobek.Value {
		n := s.node(t)
		if n.NodeType() != 1 {
			return sobek.Null()
		}
		return vm.ToValue(n.LocalName())
	}, nil)
	s.method(p, "getBoundingClientRect", func(c sobek.FunctionCall) sobek.Value {
		n := s.node(c.This)
		if n.Kind() != dom.Element {
			panic(vm.NewTypeError("expected an element"))
		}
		rect := image.Rectangle{}
		if s.cfg.ClientRect != nil {
			known := false
			if rect, known = s.cfg.ClientRect(n.ID()); !known && s.tree.Attached(n) {
				s.tree.MeasureElement(n)
			}
		}
		o := vm.NewObject()
		for key, number := range map[string]int{"x": rect.Min.X, "y": rect.Min.Y, "top": rect.Min.Y, "right": rect.Max.X, "bottom": rect.Max.Y, "left": rect.Min.X, "width": rect.Dx(), "height": rect.Dy()} {
			_ = o.Set(key, number)
		}
		return o
	})
	s.accessor(s.nodeProto, "nodeName", func(t sobek.Value) sobek.Value {
		return vm.ToValue(s.node(t).NodeName())
	}, nil)
	s.accessor(s.nodeProto, "nextSibling", func(t sobek.Value) sobek.Value {
		_, next := s.node(t).Siblings()
		return s.wrap(next)
	}, nil)
	s.accessor(s.nodeProto, "previousSibling", func(t sobek.Value) sobek.Value {
		prev, _ := s.node(t).Siblings()
		return s.wrap(prev)
	}, nil)
	s.accessor(p, "shadowRoot", func(v sobek.Value) sobek.Value { return s.wrap(s.node(v).ShadowRoot()) }, nil)
	s.method(p, "attachShadow", func(c sobek.FunctionCall) sobek.Value {
		n := s.node(c.This)
		opts, ok := c.Argument(0).(*sobek.Object)
		if !ok {
			panic(vm.NewTypeError("expected shadow root options"))
		}
		if value(opts, "mode").String() != "open" {
			panic(s.eventException("NotSupportedError", "only open shadow roots are supported"))
		}
		var root *dom.Node
		s.underPressure(func() (err error) { root, err = s.tree.AttachOpenShadow(n); return err })
		return s.wrap(root)
	})
	s.method(s.nodeProto, "getRootNode", func(c sobek.FunctionCall) sobek.Value {
		n := s.node(c.This)
		if opts, ok := c.Argument(0).(*sobek.Object); ok && flag(opts, "composed") {
			return s.wrap(s.tree.ComposedRoot(n))
		}
		return s.wrap(s.tree.RootOf(n))
	})
	s.accessor(s.nodeProto, "nodeType", func(t sobek.Value) sobek.Value {
		return vm.ToValue(s.node(t).NodeType())
	}, nil)
	for _, key := range []string{"data", "nodeValue"} {
		s.accessor(s.nodeProto, key, func(t sobek.Value) sobek.Value {
			n := s.node(t)
			if n.Kind() != dom.Text && n.Kind() != dom.Comment {
				if key == "nodeValue" {
					return sobek.Null()
				}
				return sobek.Undefined()
			}
			return vm.ToValue(n.Text())
		}, func(t, v sobek.Value) {
			if n := s.node(t); n.Kind() == dom.Text || n.Kind() == dom.Comment {
				if key == "nodeValue" && sobek.IsNull(v) {
					v = vm.ToValue("")
				}
				s.setText(t, v)
			}
		})
	}
	s.accessor(s.nodeProto, "ownerDocument", func(t sobek.Value) sobek.Value {
		if s.node(t).InertDocument() {
			return s.templateDocument()
		}
		return s.docObj
	}, nil)
	s.accessor(s.nodeProto, "isConnected", func(t sobek.Value) sobek.Value { return vm.ToValue(s.tree.ComposedRoot(s.node(t)).NodeType() == 9) }, nil)
	s.accessor(p, "id", func(t sobek.Value) sobek.Value { v, _ := s.node(t).Attr("id"); return vm.ToValue(v) },
		func(t, v sobek.Value) { s.must(s.tree.SetAttr(s.node(t), "id", v.String())) })
	s.accessor(p, "className", func(t sobek.Value) sobek.Value { v, _ := s.node(t).Attr("class"); return vm.ToValue(v) },
		func(t, v sobek.Value) { s.must(s.tree.SetAttr(s.node(t), "class", v.String())) })
	s.accessor(s.nodeProto, "textContent", func(t sobek.Value) sobek.Value {
		if s.node(t).NodeType() == 9 {
			return sobek.Null()
		}
		return vm.ToValue(dom.TextContent(s.node(t)))
	}, func(t, v sobek.Value) {
		if s.node(t).NodeType() != 9 {
			s.setText(t, v)
		}
	})
	s.accessor(p, "innerText", func(t sobek.Value) sobek.Value { return vm.ToValue(dom.TextContent(s.node(t))) }, s.setText)
	s.accessor(p, "innerHTML", func(v sobek.Value) sobek.Value { return vm.ToValue(s.tree.InnerHTML(s.node(v))) }, s.setInnerHTML)
	s.accessor(s.nodeProto, "parentElement", func(t sobek.Value) sobek.Value {
		p := s.node(t).Parent()
		if p == nil || p.NodeType() != 1 {
			return sobek.Null()
		}
		return s.wrap(p)
	}, nil)
	s.accessor(s.nodeProto, "parentNode", func(t sobek.Value) sobek.Value { return s.wrap(s.node(t).Parent()) }, nil)
	s.method(s.nodeProto, "contains", func(c sobek.FunctionCall) sobek.Value {
		n := s.node(c.This)
		if other := c.Argument(0); !sobek.IsNull(other) && !sobek.IsUndefined(other) {
			for o := s.node(other); o != nil; o = o.Parent() {
				if o == n {
					return vm.ToValue(true)
				}
			}
		}
		return vm.ToValue(false)
	})
	s.accessor(s.nodeProto, "firstChild", func(t sobek.Value) sobek.Value {
		kids := s.node(t).Children()
		if len(kids) == 0 {
			return sobek.Null()
		}
		return s.wrap(kids[0])
	}, nil)
	s.accessor(s.nodeProto, "childNodes", func(t sobek.Value) sobek.Value { return s.childCollection(t, false) }, nil)

	s.accessor(p, "classList", func(t sobek.Value) sobek.Value { return s.classList(s.node(t)) }, nil)

	s.accessor(p, "dataset", s.dataset, nil)
	s.accessor(p, "attributes", func(v sobek.Value) sobek.Value {
		if s.node(v).Kind() != dom.Element {
			return sobek.Undefined()
		}
		return s.attributeMap(v)
	}, nil)
	s.method(p, "removeAttributeNode", func(c sobek.FunctionCall) sobek.Value {
		n := s.node(c.This)
		if n.Kind() != dom.Element {
			panic(vm.NewTypeError("expected an element"))
		}
		m := s.attributeMap(c.This).Export().(*attributeMap)
		for _, attr := range n.Attributes() {
			if obj := m.handles[attr]; obj != nil && obj == c.Argument(0) {
				s.tree.RemoveAttr(n, attr.Name())
				delete(m.handles, attr)
				s.attributeChanged(n, attr.Name())
				return obj
			}
		}
		panic(s.eventException("NotFoundError", "attribute does not belong to this element"))
	})

	s.method(p, "getAttribute", func(c sobek.FunctionCall) sobek.Value {
		v, ok := s.node(c.This).Attr(c.Argument(0).String())
		if !ok {
			return sobek.Null()
		}
		return vm.ToValue(v)
	})
	s.method(p, "hasAttribute", func(c sobek.FunctionCall) sobek.Value {
		_, ok := s.node(c.This).Attr(c.Argument(0).String())
		return vm.ToValue(ok)
	})
	s.method(p, "setAttribute", func(c sobek.FunctionCall) sobek.Value {
		n := s.node(c.This)
		name := c.Argument(0).String()
		s.must(s.tree.SetAttr(n, name, c.Argument(1).String()))
		s.attributeChanged(n, name)
		if n.Tag() == "script" && strings.EqualFold(name, "async") {
			s.scriptState(n).ordered = true
		}
		if strings.EqualFold(name, "src") {
			s.prepareScript(n)
		}
		return sobek.Undefined()
	})
	s.method(p, "removeAttribute", func(c sobek.FunctionCall) sobek.Value {
		n := s.node(c.This)
		name := c.Argument(0).String()
		s.tree.RemoveAttr(n, name)
		s.attributeChanged(n, name)
		return sobek.Undefined()
	})
	s.method(s.nodeProto, "appendChild", func(c sobek.FunctionCall) sobek.Value {
		child := s.nodeArg(c.Argument(0))
		s.insert(s.node(c.This), child, nil)
		return s.wrap(child)
	})
	s.method(s.nodeProto, "insertBefore", func(c sobek.FunctionCall) sobek.Value {
		child := s.nodeArg(c.Argument(0))
		var ref *dom.Node
		if r := c.Argument(1); !sobek.IsNull(r) && !sobek.IsUndefined(r) {
			ref = s.node(r)
		}
		s.insert(s.node(c.This), child, ref)
		return s.wrap(child)
	})
	s.method(s.nodeProto, "removeChild", func(c sobek.FunctionCall) sobek.Value {
		child := s.nodeArg(c.Argument(0))
		if child.Parent() != s.node(c.This) {
			panic(vm.NewTypeError("node is not a child of this element"))
		}
		s.detach(child)
		return s.wrap(child)
	})
	s.method(p, "remove", func(c sobek.FunctionCall) sobek.Value { s.detach(s.node(c.This)); return sobek.Undefined() })
	s.method(p, "getElementsByTagName", func(c sobek.FunctionCall) sobek.Value {
		if len(c.Arguments) == 0 {
			panic(vm.NewTypeError("missing tag name"))
		}
		return s.tagCollection(c.This, s.node(c.This), c.Argument(0).String())
	})
	s.method(p, "getElementsByClassName", func(c sobek.FunctionCall) sobek.Value {
		return s.classCollection(s.node(c.This), c.Argument(0).String())
	})
	s.method(p, "querySelector", func(c sobek.FunctionCall) sobek.Value { return s.query(s.node(c.This), c.Argument(0).String(), false) })
	s.method(p, "querySelectorAll", func(c sobek.FunctionCall) sobek.Value { return s.query(s.node(c.This), c.Argument(0).String(), true) })
	s.method(p, "matches", func(c sobek.FunctionCall) sobek.Value {
		ok, err := s.tree.Matches(s.node(c.This), c.Argument(0).String())
		s.must(err)
		return vm.ToValue(ok)
	})
	s.method(p, "closest", func(c sobek.FunctionCall) sobek.Value {
		if len(c.Arguments) == 0 {
			panic(vm.NewTypeError("missing selector"))
		}
		n, err := s.tree.Closest(s.node(c.This), c.Argument(0).String())
		s.selectorError(err)
		return s.wrap(n)
	})
	s.bindEventTarget(p)

	s.method(p, "focus", func(c sobek.FunctionCall) sobek.Value {
		if n := s.node(c.This); dom.Focusable(n) && s.tree.Attached(n) {
			_ = s.SetFocus(n.ID()) // listener errors are logged inside
		}
		return sobek.Undefined()
	})
	s.method(p, "blur", func(c sobek.FunctionCall) sobek.Value {
		if s.active == s.node(c.This).ID() {
			_ = s.SetFocus(0)
		}
		return sobek.Undefined()
	})
	s.installFormBindings(p)
	s.installDisclosureBindings(p)
	_ = p.SetPrototype(s.nodeProto)
	s.bindEventHandlers(p)
	return p
}

// insert/detach wrap Tree mutations with the wrapper bookkeeping.
func (s *Sandbox) insert(parent, child, ref *dom.Node) {
	if child.Kind() == dom.Fragment {
		s.changeChildren(parent, []*dom.Node{child}, ref, nil, false)
		return
	}
	wasAttached := s.tree.ComposedRoot(child) == s.tree.Root()
	s.must(s.tree.InsertBefore(parent, child, ref))
	if !wasAttached && s.tree.ComposedRoot(child) == s.tree.Root() {
		s.onAttach(child)
	} else if wasAttached && s.tree.ComposedRoot(child) != s.tree.Root() {
		s.onDetach(child)
	}
	dom.Walk(child, s.prepareScript)
	s.prepareScript(parent)
}

func (s *Sandbox) detach(n *dom.Node) {
	if n.Parent() == nil {
		return
	}
	s.onDetach(n)
	s.tree.Detach(n)
	if !s.anyLiveWrapper(n) {
		s.tree.Release(n) // nothing can ever reach it again
	}
}

// setText implements the textContent/innerText setter. Replaced children
// become detached roots; those without live wrappers are released at once.
func (s *Sandbox) setText(t, v sobek.Value) {
	n := s.node(t)
	prev := append([]*dom.Node(nil), n.Children()...)
	// SetText is transactional in dom: on failure the children stay attached,
	// so their strong pins must only be dropped after it succeeds.
	s.underPressure(func() error { return s.tree.SetText(n, v.String()) })
	for _, c := range prev {
		if !s.tree.Attached(c) {
			s.onDetach(c)
		}
	}
	for _, root := range s.tree.DetachedRoots() {
		if !s.anyLiveWrapper(root) {
			dom.WalkOwned(root, func(n *dom.Node) { s.forgetCounts(n.ID()) })
			s.tree.Release(root)
		}
	}
	s.prepareScript(n)
	s.prepareScript(n.Parent())
}

func (s *Sandbox) wrapAll(nodes []*dom.Node, elementsOnly bool) sobek.Value {
	out := make([]any, 0, len(nodes))
	for _, n := range nodes {
		if elementsOnly && n.Kind() != dom.Element {
			continue
		}
		out = append(out, s.wrap(n))
	}
	return s.vm.NewArray(out...)
}

// selectorError throws what a selector failed with, if it did.
func (s *Sandbox) selectorError(err error) {
	if err == nil {
		return
	}
	if errors.Is(err, dom.ErrLimit) {
		s.throw(err)
	}
	panic(s.eventException("SyntaxError", err.Error()))
}

func (s *Sandbox) query(from *dom.Node, sel string, all bool) sobek.Value {
	nodes, err := s.tree.Query(from, sel, all)
	s.selectorError(err)
	if !all {
		if len(nodes) == 0 {
			return sobek.Null()
		}
		return s.wrap(nodes[0])
	}
	var pins []sobek.Value
	for _, n := range nodes {
		pins = append(pins, s.wrap(n))
	}
	c := &tagCollection{sandbox: s, snapshot: nodes, pins: pins}
	return s.collectionObject(c, s.nodeListProto, false)
}

func (s *Sandbox) classList(n *dom.Node) sobek.Value {
	vm := s.vm
	o := vm.NewObject()
	classes := func() []string { v, _ := n.Attr("class"); return strings.Fields(v) }
	write := func(cs []string) { s.must(s.tree.SetAttr(n, "class", strings.Join(cs, " "))) }
	s.method(o, "contains", func(c sobek.FunctionCall) sobek.Value { return vm.ToValue(contains(classes(), c.Argument(0).String())) })
	s.method(o, "add", func(c sobek.FunctionCall) sobek.Value {
		cs := classes()
		for _, a := range c.Arguments {
			if k := a.String(); !contains(cs, k) && k != "" {
				cs = append(cs, k)
			}
		}
		write(cs)
		return sobek.Undefined()
	})
	s.method(o, "remove", func(c sobek.FunctionCall) sobek.Value {
		cs := classes()
		for _, a := range c.Arguments {
			cs = without(cs, a.String())
		}
		write(cs)
		return sobek.Undefined()
	})
	s.method(o, "toggle", func(c sobek.FunctionCall) sobek.Value {
		k := c.Argument(0).String()
		cs := classes()
		if contains(cs, k) {
			write(without(cs, k))
			return vm.ToValue(false)
		}
		write(append(cs, k))
		return vm.ToValue(true)
	})
	return o
}

func contains(cs []string, k string) bool {
	for _, c := range cs {
		if c == k {
			return true
		}
	}
	return false
}

func without(cs []string, k string) []string {
	out := cs[:0]
	for _, c := range cs {
		if c != k {
			out = append(out, c)
		}
	}
	return out
}

// ---- document ----

func (s *Sandbox) documentObject() *sobek.Object {
	vm := s.vm
	d := vm.NewObject()
	s.docObj = d
	defineFrozen(d, "nodeName", vm.ToValue("#document"))
	s.accessor(d, "firstChild", func(sobek.Value) sobek.Value {
		children := s.tree.Root().Children()
		if len(children) == 0 {
			return sobek.Null()
		}
		return s.wrap(children[0])
	}, nil)
	defineFrozen(d, "nodeType", vm.ToValue(9))
	defineFrozen(d, "ownerDocument", sobek.Null())
	s.documentReady = "loading"
	s.accessor(d, "readyState", func(sobek.Value) sobek.Value { return vm.ToValue(s.documentReady) }, nil)
	_ = d.SetPrototype(s.documentProto)
	s.method(d, "createEvent", func(c sobek.FunctionCall) sobek.Value {
		if len(c.Arguments) == 0 {
			panic(vm.NewTypeError("missing event interface"))
		}
		return s.createLegacyEvent(c.Argument(0).String())
	})
	// The document object participates in event dispatch like a wrapper for
	// the root node, so it gets the same node symbol.
	_ = d.DefineDataPropertySymbol(s.nodeSym, vm.ToValue(int(s.tree.Root().ID())), sobek.FLAG_FALSE, sobek.FLAG_FALSE, sobek.FLAG_FALSE)
	s.strong[s.tree.Root().ID()] = d
	s.weakW[s.tree.Root().ID()] = weak.Make(d)
	s.method(d, "getElementsByName", func(c sobek.FunctionCall) sobek.Value {
		if c.This != d || len(c.Arguments) == 0 {
			panic(vm.NewTypeError("getElementsByName requires a document and a name"))
		}
		name := c.Argument(0).String()
		return s.liveCollection(d, s.tree.Root(), s.nodeListProto, false, func(n *dom.Node) bool {
			v, ok := n.Attr("name")
			return ok && v == name
		})
	})
	s.method(d, "getElementsByClassName", func(c sobek.FunctionCall) sobek.Value {
		return s.classCollection(s.tree.Root(), c.Argument(0).String())
	})
	s.method(d, "getElementsByTagName", func(c sobek.FunctionCall) sobek.Value {
		if c.This != d {
			panic(vm.NewTypeError("not a Document"))
		}
		if len(c.Arguments) == 0 {
			panic(vm.NewTypeError("missing tag name"))
		}
		return s.tagCollection(d, s.tree.Root(), c.Argument(0).String())
	})
	s.method(d, "getElementById", func(c sobek.FunctionCall) sobek.Value { return s.wrap(s.tree.ByID(c.Argument(0).String())) })
	s.method(d, "querySelector", func(c sobek.FunctionCall) sobek.Value { return s.query(s.tree.Root(), c.Argument(0).String(), false) })
	s.method(d, "querySelectorAll", func(c sobek.FunctionCall) sobek.Value { return s.query(s.tree.Root(), c.Argument(0).String(), true) })
	s.registerEventTarget(d, s.tree.Root().ID())
	s.bindEventTarget(d)
	s.bindEventHandlers(d)

	s.accessor(d, "currentScript", func(sobek.Value) sobek.Value { return s.wrap(s.tree.Node(s.currentScript)) }, nil)
	s.method(d, "write", func(c sobek.FunctionCall) sobek.Value { s.documentWrite(c.Arguments, false); return sobek.Undefined() })
	s.method(d, "writeln", func(c sobek.FunctionCall) sobek.Value { s.documentWrite(c.Arguments, true); return sobek.Undefined() })
	s.method(d, "open", func(c sobek.FunctionCall) sobek.Value { return d })
	s.method(d, "close", func(c sobek.FunctionCall) sobek.Value { return sobek.Undefined() })
	s.accessor(d, "head", func(sobek.Value) sobek.Value { return s.query(s.tree.Root(), "head", false) }, nil)
	s.accessor(d, "body", func(sobek.Value) sobek.Value { return s.wrap(s.tree.Body()) }, nil)
	s.accessor(d, "documentElement", func(sobek.Value) sobek.Value {
		for _, c := range s.tree.Root().Children() {
			if c.Tag() == "html" {
				return s.wrap(c)
			}
		}
		return sobek.Null()
	}, nil)
	s.accessor(d, "activeElement", func(sobek.Value) sobek.Value {
		if n := s.tree.Node(s.active); n != nil && s.tree.Attached(n) {
			return s.wrap(n)
		}
		return s.wrap(s.tree.Body())
	}, nil)
	s.accessor(d, "cookie", func(sobek.Value) sobek.Value {
		v := ""
		if s.cfg.CookieRead != nil {
			v = s.cfg.CookieRead()
		}
		return vm.ToValue(v)
	}, func(_ sobek.Value, v sobek.Value) {
		if s.cfg.CookieWrite != nil {
			s.cfg.CookieWrite(v.String())
		}
	})
	// Setting document.title replaces the <title> element's text through
	// setText (budgets, pins, observers). With no <title> it does nothing:
	// creating one is new node allocation the host has no use for yet.
	s.accessor(d, "title", func(sobek.Value) sobek.Value { return vm.ToValue(s.tree.Title()) }, func(_ sobek.Value, v sobek.Value) {
		if el := s.tree.TitleElement(); el != nil {
			s.setText(s.wrap(el), v)
		}
	})
	return d
}

// HasListeners lets the loop skip input delivery when no target listens.
func (s *Sandbox) HasListeners(typ string) bool { return s.typeCount[typ] > 0 }

// Active reports the focused element (0 = none).
func (s *Sandbox) Active() dom.NodeID { return s.active }

// Focus sets the focused element from the host (e.g. after a click hit a
// focusable element). Non-focusable targets clear focus to the body.
func (s *Sandbox) Focus(id dom.NodeID) { _ = s.SetFocus(id) }

// SetFocus moves focus to id (0 or a non-focusable or detached element
// clears it) and dispatches blur/focusout on the old element and
// focus/focusin on the new, each only when the page listens for it, so a
// listener-free page never enters the VM.
func (s *Sandbox) SetFocus(id dom.NodeID) error {
	if n := s.tree.Node(id); n == nil || !s.tree.Attached(n) || !focusable(n) {
		id = 0
	}
	old := s.active
	if id == old {
		return nil
	}
	s.active = id
	var errs []error
	fire := func(target dom.NodeID, typ string, noBubble bool) {
		if target == 0 || !s.HasListeners(typ) {
			return
		}
		if n := s.tree.Node(target); n == nil || !s.tree.Attached(n) {
			return
		}
		if _, err := s.Dispatch(Event{Type: typ, Target: target, NoBubble: noBubble}); err != nil {
			errs = append(errs, err)
		}
	}
	fire(old, "blur", true)
	fire(old, "focusout", false)
	fire(id, "focus", true)
	fire(id, "focusin", false)
	return errors.Join(errs...)
}

func focusable(n *dom.Node) bool { return dom.Focusable(n) }

// classCollection returns the descendants of root carrying every class in
// the whitespace-separated list, as a static array (hn.js and most pages
// only index or iterate the result). An empty list matches nothing.
func (s *Sandbox) classCollection(root *dom.Node, classes string) sobek.Value {
	want := strings.Fields(classes)
	if len(want) == 0 {
		return s.vm.NewArray()
	}
	var out []any
	dom.WalkOwned(root, func(n *dom.Node) {
		if n == root || n.Tag() == "" {
			return
		}
		attr, _ := n.Attr("class")
		have := strings.Fields(attr)
		for _, w := range want {
			found := false
			for _, h := range have {
				if h == w {
					found = true
					break
				}
			}
			if !found {
				return
			}
		}
		out = append(out, s.wrap(n))
	})
	return s.vm.NewArray(out...)
}
