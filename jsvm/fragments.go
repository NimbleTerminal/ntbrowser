// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

package jsvm

import (
	"errors"

	"github.com/grafana/sobek"
	"nimbleterminal.dev/ntbrowser/dom"
)

func (s *Sandbox) childCollection(v sobek.Value, elements bool) sobek.Value {
	holder := v.ToObject(s.vm)
	key, proto := s.childNodesSym, s.nodeListProto
	if elements {
		key, proto = s.childrenSym, s.collectionProto
	}
	if cached := holder.GetSymbol(key); cached != nil {
		return cached
	}
	c := &tagCollection{sandbox: s, root: s.node(v), rootPin: v, direct: true, elementsOnly: elements, namedProperties: elements}
	list := s.collectionObject(c, proto, elements)
	_ = holder.DefineDataPropertySymbol(key, list, sobek.FLAG_FALSE, sobek.FLAG_FALSE, sobek.FLAG_FALSE)
	return list
}

func (s *Sandbox) newFragment(inert bool) *sobek.Object {
	var n *dom.Node
	s.underPressure(func() (err error) { n, err = s.tree.NewFragment(); return err })
	if inert {
		s.tree.Adopt(n, true)
	}
	return s.wrap(n).(*sobek.Object)
}

func (s *Sandbox) domType(name string, proto *sobek.Object, makeObject func(sobek.ConstructorCall) *sobek.Object) {
	if makeObject == nil {
		makeObject = func(sobek.ConstructorCall) *sobek.Object { panic(s.vm.NewTypeError("Illegal constructor")) }
	}
	ctor := s.vm.ToValue(makeObject).(*sobek.Object)
	_ = ctor.Set("prototype", proto)
	defineFrozen(proto, "constructor", ctor)
	_ = proto.DefineDataPropertySymbol(sobek.SymToStringTag, s.vm.ToValue(name), sobek.FLAG_FALSE, sobek.FLAG_FALSE, sobek.FLAG_TRUE)
	defineFrozen(s.vm.GlobalObject(), name, ctor)
}

func (s *Sandbox) installFragmentTypes() {
	vm := s.vm
	s.childrenSym, s.childNodesSym = sobek.NewSymbol("children"), sobek.NewSymbol("childNodes")
	s.domType("Node", s.nodeProto, nil)
	for i, name := range []string{"ELEMENT_NODE", "ATTRIBUTE_NODE", "TEXT_NODE", "CDATA_SECTION_NODE", "ENTITY_REFERENCE_NODE", "ENTITY_NODE", "PROCESSING_INSTRUCTION_NODE", "COMMENT_NODE", "DOCUMENT_NODE", "DOCUMENT_TYPE_NODE", "DOCUMENT_FRAGMENT_NODE", "NOTATION_NODE"} {
		defineFrozen(s.nodeProto, name, vm.ToValue(i+1))
		defineFrozen(vm.Get("Node").ToObject(vm), name, vm.ToValue(i+1))
	}
	s.domType("Element", s.elemProto, nil)
	s.htmlProto = vm.NewObject()
	_ = s.htmlProto.SetPrototype(s.elemProto)
	s.domType("HTMLElement", s.htmlProto, nil)
	s.characterProto = vm.NewObject()
	_ = s.characterProto.SetPrototype(s.nodeProto)
	defineFrozen(s.characterProto, "remove", s.elemProto.Get("remove"))
	s.domType("DocumentFragment", s.fragmentProto, func(sobek.ConstructorCall) *sobek.Object { return s.newFragment(false) })
	s.shadowProto = vm.NewObject()
	_ = s.shadowProto.SetPrototype(s.fragmentProto)
	s.domType("ShadowRoot", s.shadowProto, nil)
	s.templateProto = vm.NewObject()
	_ = s.templateProto.SetPrototype(s.htmlProto)
	s.domType("HTMLTemplateElement", s.templateProto, nil)
	s.accessor(s.templateProto, "content", func(v sobek.Value) sobek.Value { return s.wrap(s.node(v).TemplateContent()) }, nil)
	for name, attr := range map[string]string{"htmlFor": "for", "shadowRootMode": "shadowrootmode", "shadowRootSlotAssignment": "shadowrootslotassignment", "shadowRootCustomElementRegistry": "shadowrootcustomelementregistry"} {
		s.accessor(s.templateProto, name, func(v sobek.Value) sobek.Value {
			value, _ := s.node(v).Attr(attr)
			if name == "shadowRootMode" || name == "shadowRootSlotAssignment" {
				value = toLowerASCII(value)
				if name == "shadowRootMode" && value != "open" && value != "closed" || name == "shadowRootSlotAssignment" && value != "named" && value != "manual" {
					value = ""
				}
			}
			return vm.ToValue(value)
		}, func(v, val sobek.Value) { s.must(s.tree.SetAttr(s.node(v), attr, val.String())) })
	}
	for _, name := range []string{"shadowRootDelegatesFocus", "shadowRootSerializable", "shadowRootClonable"} {
		attr := toLowerASCII(name)
		s.accessor(s.templateProto, name, func(v sobek.Value) sobek.Value { _, ok := s.node(v).Attr(attr); return vm.ToValue(ok) }, func(v, val sobek.Value) {
			n := s.node(v)
			if val.ToBoolean() {
				s.must(s.tree.SetAttr(n, attr, ""))
			} else {
				s.tree.RemoveAttr(n, attr)
			}
		})
	}
	s.accessor(s.nodeProto, "lastChild", func(v sobek.Value) sobek.Value {
		children := s.node(v).Children()
		if len(children) == 0 {
			return sobek.Null()
		}
		return s.wrap(children[len(children)-1])
	}, nil)
	s.method(s.nodeProto, "cloneNode", func(c sobek.FunctionCall) sobek.Value {
		n := s.node(c.This)
		return s.copyNode(n, c.Argument(0).ToBoolean(), n.InertDocument())
	})
	s.method(s.nodeProto, "replaceChild", func(c sobek.FunctionCall) sobek.Value {
		n, old := s.nodeArg(c.Argument(0)), s.nodeArg(c.Argument(1))
		s.changeChildren(s.node(c.This), []*dom.Node{n}, nil, old, false)
		return s.wrap(old)
	})
	for _, p := range []*sobek.Object{s.elemProto, s.fragmentProto} {
		s.parentNodeMethods(p)
	}
	for _, name := range []string{"querySelector", "querySelectorAll"} {
		defineFrozen(s.fragmentProto, name, s.elemProto.Get(name))
	}
	s.method(s.fragmentProto, "getElementById", func(c sobek.FunctionCall) sobek.Value {
		return s.wrap(s.tree.FindID(s.node(c.This), c.Argument(0).String()))
	})
	s.documentProto = vm.NewObject()
	_ = s.documentProto.SetPrototype(s.nodeProto)
	s.domType("Document", s.documentProto, nil)
	s.parentNodeMethods(s.documentProto)
	s.installDocumentCopies(s.documentProto)
}

func (s *Sandbox) templateDocument() *sobek.Object {
	if s.inertDoc != nil {
		return s.inertDoc
	}
	var n *dom.Node
	s.underPressure(func() (err error) { n, err = s.tree.NewInertDocument(); return err })
	d := s.wrap(n).(*sobek.Object)
	_ = d.SetPrototype(s.documentProto)
	s.inertDoc = d
	defineFrozen(d, "defaultView", sobek.Null())
	defineFrozen(d, "ownerDocument", sobek.Null())

	s.method(d, "getElementById", func(c sobek.FunctionCall) sobek.Value { return s.wrap(s.tree.FindID(n, c.Argument(0).String())) })
	for _, name := range []string{"querySelector", "querySelectorAll"} {
		defineFrozen(d, name, s.elemProto.Get(name))
	}
	s.accessor(d, "documentElement", func(v sobek.Value) sobek.Value { return d.Get("firstElementChild") }, nil)
	return d
}

func (s *Sandbox) parentNodeMethods(p *sobek.Object) {
	s.accessor(p, "children", func(v sobek.Value) sobek.Value { return s.childCollection(v, true) }, nil)
	for _, name := range []string{"firstElementChild", "lastElementChild", "childElementCount"} {
		s.accessor(p, name, func(v sobek.Value) sobek.Value {
			var match *dom.Node
			count := 0
			for _, child := range s.node(v).Children() {
				if child.Kind() == dom.Element {
					count++
					match = child
					if name == "firstElementChild" {
						break
					}
				}
			}
			if name == "childElementCount" {
				return s.vm.ToValue(count)
			}
			return s.wrap(match)
		}, nil)
	}
	for _, name := range []string{"append", "prepend", "replaceChildren"} {
		s.method(p, name, func(c sobek.FunctionCall) sobek.Value {
			parent := s.node(c.This)
			nodes := make([]*dom.Node, len(c.Arguments))
			strings := make([]string, len(nodes))
			for i, v := range c.Arguments {
				if obj, ok := v.(*sobek.Object); ok && obj.GetSymbol(s.nodeSym) != nil {
					nodes[i] = s.node(obj)
				} else {
					strings[i] = v.String()
				}
			}
			var temporary []*dom.Node
			defer func() {
				for _, n := range temporary {
					if n.Parent() == nil && s.tree.Node(n.ID()) == n && !s.anyLiveWrapper(n) {
						s.tree.Release(n)
					}
				}
			}()
			for i, n := range nodes {
				if n == nil {
					v, err := s.tree.NewText(strings[i])
					s.must(err)
					temporary = append(temporary, v)
					nodes[i] = v
				}
			}
			var ref *dom.Node
			if kids := parent.Children(); name == "prepend" && len(kids) > 0 {
				ref = kids[0]
			}
			s.changeChildren(parent, nodes, ref, nil, name == "replaceChildren")
			return sobek.Undefined()
		})
	}
	s.method(p, "moveBefore", func(c sobek.FunctionCall) sobek.Value {
		parent, child := s.node(c.This), s.nodeArg(c.Argument(0))
		if len(c.Arguments) < 2 {
			panic(s.vm.NewTypeError("expected a reference child"))
		}
		var ref *dom.Node
		if !sobek.IsNull(c.Argument(1)) {
			ref = s.nodeArg(c.Argument(1))
		}
		s.checkTreeChange(s.tree.MoveBefore(parent, child, ref))
		return sobek.Undefined()
	})
}

func (s *Sandbox) copyNode(n *dom.Node, deep, inert bool) sobek.Value {
	if n.NodeType() == 9 || n.Kind() == dom.ShadowRoot {
		panic(s.eventException("NotSupportedError", "unsupported node for copying"))
	}
	var copy *dom.Node
	s.underPressure(func() (err error) { copy, err = s.tree.Clone(n, deep, inert); return err })
	return s.wrap(copy)
}

func (s *Sandbox) installDocumentCopies(d *sobek.Object) {
	owner := func(c sobek.FunctionCall) bool {
		if c.This == s.docObj {
			return false
		}
		if s.inertDoc != nil && c.This == s.inertDoc {
			return true
		}
		panic(s.vm.NewTypeError("expected a Document receiver"))
	}
	for name, makeNode := range map[string]func(string) (*dom.Node, error){"createElement": s.tree.NewElement, "createTextNode": s.tree.NewText, "createComment": s.tree.NewComment} {
		s.method(d, name, func(c sobek.FunctionCall) sobek.Value {
			inert := owner(c)
			if len(c.Arguments) == 0 {
				panic(s.vm.NewTypeError("missing argument"))
			}
			arg := c.Argument(0).String()
			var n *dom.Node
			s.underPressure(func() (err error) { n, err = makeNode(arg); return err })
			if inert {
				s.tree.Adopt(n, true)
			}
			return s.wrap(n)
		})
	}
	s.method(d, "createElementNS", func(c sobek.FunctionCall) sobek.Value {
		inert := owner(c)
		if len(c.Arguments) < 2 {
			panic(s.vm.NewTypeError("createElementNS requires a namespace and name"))
		}
		ns, name := c.Argument(0).String(), c.Argument(1).String()
		var n *dom.Node
		switch ns {
		case dom.HTMLNamespace:
			s.underPressure(func() (err error) { n, err = s.tree.NewElement(name); return err })
		case dom.SVGNamespace:
			s.underPressure(func() (err error) { n, err = s.tree.NewSVGElement(name); return err })
		default:
			panic(s.eventException("NotSupportedError", "unsupported element namespace"))
		}
		if inert {
			s.tree.Adopt(n, true)
		}
		return s.wrap(n)
	})
	s.method(d, "createDocumentFragment", func(c sobek.FunctionCall) sobek.Value { return s.newFragment(owner(c)) })
	s.method(d, "importNode", func(c sobek.FunctionCall) sobek.Value {
		inert := owner(c)
		n := s.nodeArg(c.Argument(0))
		options := c.Argument(1)
		deep := options.ToBoolean()
		if o, ok := options.(*sobek.Object); ok {
			if r := value(o, "customElementRegistry"); !sobek.IsUndefined(r) {
				panic(s.eventException("NotSupportedError", "custom element registries are unsupported"))
			}
			deep = !flag(o, "selfOnly")
		}
		return s.copyNode(n, deep, inert)
	})
	s.method(d, "adoptNode", func(c sobek.FunctionCall) sobek.Value {
		inert := owner(c)
		n := s.nodeArg(c.Argument(0))
		if n.NodeType() == 9 {
			panic(s.eventException("NotSupportedError", "cannot adopt a document"))
		}
		if n.Kind() == dom.ShadowRoot {
			panic(s.eventException("HierarchyRequestError", "cannot adopt a shadow root"))
		}
		s.onDetach(n)
		s.tree.Adopt(n, inert)
		return s.wrap(n)
	})
}

func (s *Sandbox) changeChildren(parent *dom.Node, nodes []*dom.Node, ref, old *dom.Node, all bool) {
	var inserted, removed []*dom.Node
	seen := make(map[*dom.Node]bool)
	for _, n := range nodes {
		if seen[n] {
			continue
		}
		seen[n] = true
		if n.Kind() == dom.Fragment {
			inserted = append(inserted, n.Children()...)
		} else {
			inserted = append(inserted, n)
		}
	}
	if all {
		removed = parent.Children()
	} else if old != nil {
		removed = []*dom.Node{old}
	}
	err := s.tree.ChangeChildren(parent, nodes, ref, old, all)
	s.checkTreeChange(err)
	for _, n := range removed {
		if n.Parent() == nil {
			s.onDetach(n)
		}
	}
	for _, n := range inserted {
		if s.tree.ComposedRoot(n) == s.tree.Root() {
			s.onAttach(n)
		} else {
			s.onDetach(n)
		}
		dom.Walk(n, s.prepareScript)
	}
	s.prepareScript(parent)
}

func (s *Sandbox) checkTreeChange(err error) {
	if errors.Is(err, dom.ErrHierarchy) {
		panic(s.eventException("HierarchyRequestError", err.Error()))
	}
	if errors.Is(err, dom.ErrNotChild) {
		panic(s.eventException("NotFoundError", err.Error()))
	}
	s.must(err)
}
