// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

package jsvm

import (
	"github.com/grafana/sobek"

	"nimbleterminal.dev/ntbrowser/dom"
)

// FormData is a container for script: names and string values, with the bounds
// of URLSearchParams. Nothing can send one; fetch refuses it (fetch.go).
type formData struct {
	entries []dom.FormEntry
	bytes   int
}

func entryBytes(e dom.FormEntry) int { return len(e.Name) + len(e.Value) + 2 }

// replace installs entries if they fit, else it leaves the old ones and throws.
func (d *formData) replace(s *Sandbox, entries []dom.FormEntry) {
	bytes := 0
	for _, e := range entries {
		bytes += entryBytes(e)
	}
	if len(entries) > maxSearchParams || bytes > maxSearchParamBytes {
		panic(s.eventException("QuotaExceededError", "FormData is too large"))
	}
	d.entries, d.bytes = entries, bytes
}

func (d *formData) add(s *Sandbox, e dom.FormEntry) {
	if len(d.entries) >= maxSearchParams || d.bytes+entryBytes(e) > maxSearchParamBytes {
		panic(s.eventException("QuotaExceededError", "FormData is too large"))
	}
	d.entries, d.bytes = append(d.entries, e), d.bytes+entryBytes(e)
}

func (s *Sandbox) formDataOf(v sobek.Value) (*formData, bool) {
	o, ok := v.(*sobek.Object)
	if !ok {
		return nil, false
	}
	held := o.GetSymbol(s.formDataSym)
	if held == nil {
		return nil, false
	}
	d, ok := held.Export().(*formData)
	return d, ok
}

func (s *Sandbox) installFormData() {
	vm := s.vm
	s.formDataSym = sobek.NewSymbol("ntbrowser.formData")
	p := vm.NewObject()
	of := func(v sobek.Value) *formData {
		d, ok := s.formDataOf(v)
		if !ok {
			panic(vm.NewTypeError("not a FormData"))
		}
		return d
	}
	entry := func(c sobek.FunctionCall) dom.FormEntry {
		if len(c.Arguments) < 2 {
			panic(vm.NewTypeError("a name and a value are required"))
		}
		return dom.FormEntry{Name: c.Argument(0).String(), Value: c.Argument(1).String()}
	}
	s.domType("FormData", p, func(c sobek.ConstructorCall) *sobek.Object {
		d := &formData{}
		if from := c.Argument(0); !sobek.IsUndefined(from) {
			form := s.node(from)
			if form.Tag() != "form" {
				panic(vm.NewTypeError("not a form"))
			}
			d.replace(s, dom.FormDataSet(s.tree, form, nil))
		}
		o := vm.NewObject()
		_ = o.SetPrototype(p)
		_ = o.DefineDataPropertySymbol(s.formDataSym, vm.ToValue(d), sobek.FLAG_FALSE, sobek.FLAG_FALSE, sobek.FLAG_FALSE)
		return o
	})
	s.method(p, "append", func(c sobek.FunctionCall) sobek.Value {
		of(c.This).add(s, entry(c))
		return sobek.Undefined()
	})
	s.method(p, "set", func(c sobek.FunctionCall) sobek.Value {
		d, e := of(c.This), entry(c)
		kept, placed := make([]dom.FormEntry, 0, len(d.entries)+1), false
		for _, old := range d.entries {
			switch {
			case old.Name != e.Name:
				kept = append(kept, old)
			case !placed:
				kept, placed = append(kept, e), true
			}
		}
		if !placed {
			kept = append(kept, e)
		}
		d.replace(s, kept)
		return sobek.Undefined()
	})
	s.method(p, "delete", func(c sobek.FunctionCall) sobek.Value {
		d, name := of(c.This), c.Argument(0).String()
		var kept []dom.FormEntry
		for _, e := range d.entries {
			if e.Name != name {
				kept = append(kept, e)
			}
		}
		d.replace(s, kept)
		return sobek.Undefined()
	})
	values := func(c sobek.FunctionCall) (out []any) {
		name := c.Argument(0).String()
		for _, e := range of(c.This).entries {
			if e.Name == name {
				out = append(out, e.Value)
			}
		}
		return out
	}
	s.method(p, "get", func(c sobek.FunctionCall) sobek.Value {
		if all := values(c); len(all) > 0 {
			return vm.ToValue(all[0])
		}
		return sobek.Null()
	})
	s.method(p, "getAll", func(c sobek.FunctionCall) sobek.Value { return vm.NewArray(values(c)...) })
	s.method(p, "has", func(c sobek.FunctionCall) sobek.Value { return vm.ToValue(len(values(c)) > 0) })
	s.method(p, "forEach", func(c sobek.FunctionCall) sobek.Value {
		d := of(c.This)
		fn, ok := sobek.AssertFunction(c.Argument(0))
		if !ok {
			panic(vm.NewTypeError("forEach callback must be a function"))
		}
		for i := 0; i < len(d.entries); i++ {
			e := d.entries[i]
			if _, err := fn(c.Argument(1), vm.ToValue(e.Value), vm.ToValue(e.Name), c.This); err != nil {
				panic(err)
			}
		}
		return sobek.Undefined()
	})
	iterate := func(pick func(dom.FormEntry) any) func(sobek.FunctionCall) sobek.Value {
		return func(c sobek.FunctionCall) sobek.Value {
			d := of(c.This)
			items := make([]any, len(d.entries))
			for i, e := range d.entries {
				items[i] = pick(e)
			}
			return s.arrayIterator(items)
		}
	}
	s.method(p, "entries", iterate(func(e dom.FormEntry) any { return vm.NewArray(e.Name, e.Value) }))
	s.method(p, "keys", iterate(func(e dom.FormEntry) any { return e.Name }))
	s.method(p, "values", iterate(func(e dom.FormEntry) any { return e.Value }))
	_ = p.DefineDataPropertySymbol(sobek.SymIterator, p.Get("entries"), sobek.FLAG_TRUE, sobek.FLAG_FALSE, sobek.FLAG_TRUE)
}
