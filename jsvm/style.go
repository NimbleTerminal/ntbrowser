// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial
package jsvm

import (
	"github.com/grafana/sobek"
	"nimbleterminal.dev/ntbrowser/dom"
	"strconv"
	"strings"
)

func (s *Sandbox) styleOwner(v sobek.Value) *sobek.Object {
	return s.brand(v, "CSSStyleDeclaration").Get("owner").(*sobek.Object)
}
func (s *Sandbox) styleRead(v sobek.Value) string {
	owner := s.styleOwner(v)
	if ref, ok := s.foreignRefs[owner]; ok {
		return s.domRequest(DOMRequest{Ref: ref, Op: "getAttribute", Key: "style"}).Text
	}
	text, _ := s.node(owner).Attr("style")
	return text
}
func (s *Sandbox) styleWrite(v sobek.Value, text string) {
	owner := s.styleOwner(v)
	if ref, ok := s.foreignRefs[owner]; ok {
		s.domRequest(DOMRequest{Ref: ref, Op: "setAttribute", Key: "style", Text: text})
		return
	}
	s.must(s.tree.SetAttr(s.node(owner), "style", text))
}
func (s *Sandbox) styleString(v sobek.Value) string {
	if sobek.IsNull(v) {
		return ""
	}
	return s.foreignText(v, dom.MaxFragmentBytes)
}
func (s *Sandbox) styleGet(v sobek.Value, name string, priority bool) string {
	for _, d := range dom.ParseInlineStyle(s.styleRead(v)) {
		if d.Name == dom.StyleName(name) {
			if priority {
				return d.Priority
			}
			return d.Value
		}
	}
	return ""
}

// A computed declaration reads the last committed renderer snapshot lazily.
// The renderer currently provides a small set of html/body properties.
func (s *Sandbox) installComputedStyle() {
	vm := s.vm
	s.method(vm.GlobalObject(), "getComputedStyle", func(c sobek.FunctionCall) sobek.Value {
		owner := c.Argument(0)
		n := s.nodeArg(owner)
		if n.Kind() != dom.Element || n == s.tree.Root() {
			panic(vm.NewTypeError("expected an element"))
		}
		pseudo := c.Argument(1)
		plain := sobek.IsUndefined(pseudo) || sobek.IsNull(pseudo) || pseudo.String() == ""
		read := func(property string) string {
			if !plain || s.cfg.RootStyleProperty == nil {
				return ""
			}
			node := s.node(owner) // pin and recheck the element while the declaration lives
			tag := node.Tag()
			parent := node.Parent()
			if tag == "html" && parent == s.tree.Root() || tag == "body" && parent != nil && parent.Tag() == "html" && parent.Parent() == s.tree.Root() {
				return s.cfg.RootStyleProperty(tag, property)
			}
			return ""
		}
		obj := vm.NewObject()
		s.method(obj, "getPropertyValue", func(call sobek.FunctionCall) sobek.Value {
			return vm.ToValue(read(s.foreignText(call.Argument(0), 1024)))
		})
		for _, prop := range []string{"display", "direction", "font-size", "opacity"} {
			key := prop
			if prop == "font-size" {
				key = "fontSize"
			}
			s.accessor(obj, key, func(sobek.Value) sobek.Value { return vm.ToValue(read(prop)) }, nil)
		}
		return obj
	})
}

func (s *Sandbox) installStyle() {
	s.installComputedStyle()
	vm := s.vm
	p := vm.NewObject()
	s.styleProto = p
	s.styleSym = sobek.NewSymbol("ntbrowser.style")
	ctor := vm.ToValue(func(sobek.ConstructorCall) *sobek.Object { panic(vm.NewTypeError("Illegal constructor")) }).(*sobek.Object)
	_ = ctor.Set("prototype", p)
	defineFrozen(p, "constructor", ctor)
	defineFrozen(vm.GlobalObject(), "CSSStyleDeclaration", ctor)
	s.accessor(p, "cssText", func(v sobek.Value) sobek.Value {
		return vm.ToValue(dom.SerializeInlineStyle(dom.ParseInlineStyle(s.styleRead(v))))
	}, func(t, v sobek.Value) {
		s.styleWrite(t, dom.SerializeInlineStyle(dom.ParseInlineStyle(s.styleString(v))))
	})
	s.accessor(p, "length", func(v sobek.Value) sobek.Value { return vm.ToValue(len(dom.ParseInlineStyle(s.styleRead(v)))) }, nil)
	s.accessor(p, "parentRule", func(v sobek.Value) sobek.Value { s.styleOwner(v); return sobek.Null() }, nil)
	s.method(p, "item", func(c sobek.FunctionCall) sobek.Value {
		ds := dom.ParseInlineStyle(s.styleRead(c.This))
		i := webIDLUint32(c.Argument(0))
		if uint64(i) >= uint64(len(ds)) {
			return vm.ToValue("")
		}
		return vm.ToValue(ds[i].Name)
	})
	for _, method := range []string{"getPropertyValue", "getPropertyPriority"} {
		s.method(p, method, func(c sobek.FunctionCall) sobek.Value {
			return vm.ToValue(s.styleGet(c.This, c.Argument(0).String(), method == "getPropertyPriority"))
		})
	}
	s.method(p, "setProperty", func(c sobek.FunctionCall) sobek.Value {
		s.styleOwner(c.This)
		name := s.foreignText(c.Argument(0), 1024)
		val := s.styleString(c.Argument(1))
		priority := ""
		if !sobek.IsUndefined(c.Argument(2)) {
			priority = s.styleString(c.Argument(2))
		}
		if text, ok := dom.SetInlineProperty(s.styleRead(c.This), name, val, priority); ok {
			s.styleWrite(c.This, text)
		}
		return sobek.Undefined()
	})
	s.method(p, "removeProperty", func(c sobek.FunctionCall) sobek.Value {
		name := s.foreignText(c.Argument(0), 1024)
		old := s.styleGet(c.This, name, false)
		if text, ok := dom.SetInlineProperty(s.styleRead(c.This), name, "", ""); ok {
			s.styleWrite(c.This, text)
		}
		return vm.ToValue(old)
	})
	s.accessor(s.elemProto, "style", func(v sobek.Value) sobek.Value { s.node(v); return s.elementStyle(v.(*sobek.Object)) }, func(t, v sobek.Value) {
		style := s.elementStyle(t.(*sobek.Object))
		s.styleWrite(style, dom.SerializeInlineStyle(dom.ParseInlineStyle(s.styleString(v))))
	})
}
func (s *Sandbox) elementStyle(owner *sobek.Object) sobek.Value {
	if cached := owner.GetSymbol(s.styleSym); cached != nil {
		return cached
	}
	vm := s.vm
	target := vm.NewObject()
	_ = target.SetPrototype(s.styleProto)
	state := s.record()
	_ = state.Set("kind", "CSSStyleDeclaration")
	_ = state.Set("owner", owner)
	s.putPrivate(target, state)
	aliases := map[string]string{"cssFloat": "float"}
	for _, name := range dom.SupportedStyleProperties {
		aliases[name] = name
		var b strings.Builder
		upper := false
		for _, c := range name {
			if c == '-' {
				upper = true
				continue
			}
			if upper {
				b.WriteString(strings.ToUpper(string(c)))
				upper = false
			} else {
				b.WriteRune(c)
			}
		}
		aliases[b.String()] = name
	}
	index := func(key string) (int, bool) {
		i, e := strconv.Atoi(key)
		return i, e == nil && i >= 0 && strconv.Itoa(i) == key
	}
	proxy := vm.NewProxy(target, &sobek.ProxyTrapConfig{
		Get: func(t *sobek.Object, key string, _ sobek.Value) sobek.Value {
			if name, ok := aliases[key]; ok {
				return vm.ToValue(s.styleGet(target, name, false))
			}
			if i, ok := index(key); ok {
				ds := dom.ParseInlineStyle(s.styleRead(target))
				if i < len(ds) {
					return vm.ToValue(ds[i].Name)
				}
				return sobek.Undefined()
			}
			v := t.Get(key)
			if v == nil {
				return sobek.Undefined()
			}
			return v
		},
		Set: func(t *sobek.Object, key string, v, _ sobek.Value) bool {
			if name, ok := aliases[key]; ok {
				val := s.styleString(v)
				if text, ok := dom.SetInlineProperty(s.styleRead(target), name, val, ""); ok {
					s.styleWrite(target, text)
				}
				return true
			}
			if _, ok := index(key); ok {
				return false
			}
			if key == "length" || key == "parentRule" {
				return false
			}
			s.must(t.Set(key, v))
			return true
		},
		Has: func(t *sobek.Object, key string) bool {
			if _, ok := aliases[key]; ok {
				return true
			}
			if i, ok := index(key); ok {
				return i < len(dom.ParseInlineStyle(s.styleRead(target)))
			}
			return t.Get(key) != nil
		},
		DefineProperty:    func(*sobek.Object, string, sobek.PropertyDescriptor) bool { return false },
		PreventExtensions: func(*sobek.Object) bool { return false },
		GetOwnPropertyDescriptor: func(_ *sobek.Object, key string) sobek.PropertyDescriptor {
			if i, ok := index(key); ok {
				ds := dom.ParseInlineStyle(s.styleRead(target))
				if i < len(ds) {
					return sobek.PropertyDescriptor{Value: vm.ToValue(ds[i].Name), Writable: sobek.FLAG_FALSE, Enumerable: sobek.FLAG_TRUE, Configurable: sobek.FLAG_TRUE}
				}
			}
			return sobek.PropertyDescriptor{}
		},
		OwnKeys: func(*sobek.Object) *sobek.Object {
			ds := dom.ParseInlineStyle(s.styleRead(target))
			keys := make([]any, len(ds))
			for i := range ds {
				keys[i] = strconv.Itoa(i)
			}
			return vm.NewArray(keys...)
		},
	})
	style := vm.ToValue(proxy)
	s.putPrivate(style, state)
	_ = owner.DefineDataPropertySymbol(s.styleSym, style, sobek.FLAG_FALSE, sobek.FLAG_FALSE, sobek.FLAG_FALSE)
	return style
}
