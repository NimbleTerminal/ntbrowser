// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

package jsvm

import (
	"errors"
	"image"
	"slices"

	"github.com/grafana/sobek"

	"nimbleterminal.dev/ntbrowser/dom"
)

const (
	maxResizeObservers = 64
	maxResizeHeld      = 128 // observed elements in the document; one with two observers counts twice
	maxResizeTargets   = 1024
)

// resizeFields is ResizeObserver. The renderer reports one rectangle for an
// element, its border box, so that is what every size of an entry says.
type resizeFields struct {
	resizeEntryProto *sobek.Object
	resizeObservers  []*resizeObserver // those that watch something, oldest first
	resizeTargets    int               // all, also elements that are not in the document
	resizeHeld       int
}

type resizeObserver struct {
	object   *sobek.Object // kept while it watches, as script need not hold it
	callback sobek.Callable
	targets  []*resizeTarget
}

type resizeTarget struct {
	node dom.NodeID
	// held is the element's object while the element is in the document, so
	// that script gets back the very object it observed. A removed element is
	// not held: once script has dropped it, the tree may.
	held     *sobek.Object
	reported image.Point
}

func (s *Sandbox) installResizeObserver() {
	vm := s.vm
	s.resizeEntryProto = vm.NewObject()
	s.domType("ResizeObserverEntry", s.resizeEntryProto, nil)
	proto := vm.NewObject()
	s.domType("ResizeObserver", proto, func(c sobek.ConstructorCall) *sobek.Object {
		if _, ok := sobek.AssertFunction(c.Argument(0)); !ok {
			panic(vm.NewTypeError("ResizeObserver callback must be callable"))
		}
		o := vm.NewObject()
		_ = o.SetPrototype(proto)
		st := s.record()
		_ = st.Set("kind", "ResizeObserver")
		_ = st.Set("callback", c.Argument(0))
		s.putPrivate(o, st)
		return o
	})
	element := func(v sobek.Value) *dom.Node {
		n := s.node(v)
		if n.Kind() != dom.Element {
			panic(vm.NewTypeError("expected an element"))
		}
		return n
	}
	s.method(proto, "observe", func(c sobek.FunctionCall) sobek.Value {
		st, n := s.brand(c.This, "ResizeObserver"), element(c.Argument(0))
		o := s.resizeObserver(c.This)
		if o == nil {
			if len(s.resizeObservers) >= maxResizeObservers {
				panic(s.eventException("QuotaExceededError", "too many resize observers"))
			}
			fn, _ := sobek.AssertFunction(st.Get("callback"))
			o = &resizeObserver{object: c.This.(*sobek.Object), callback: fn}
		}
		if o.target(n.ID()) >= 0 {
			return sobek.Undefined()
		}
		t := &resizeTarget{node: n.ID()}
		if s.resizeTargets >= maxResizeTargets || s.tree.Attached(n) && !s.holdResizeTarget(t, n) {
			panic(s.eventException("QuotaExceededError", "too many observed elements"))
		}
		if len(o.targets) == 0 {
			s.resizeObservers = append(s.resizeObservers, o)
		}
		o.targets = append(o.targets, t)
		s.resizeTargets++
		return sobek.Undefined()
	})
	s.method(proto, "unobserve", func(c sobek.FunctionCall) sobek.Value {
		s.brand(c.This, "ResizeObserver")
		n := element(c.Argument(0))
		if o := s.resizeObserver(c.This); o != nil {
			if i := o.target(n.ID()); i >= 0 {
				s.dropResizeTarget(o, i)
			}
		}
		return sobek.Undefined()
	})
	s.method(proto, "disconnect", func(c sobek.FunctionCall) sobek.Value {
		s.brand(c.This, "ResizeObserver")
		if o := s.resizeObserver(c.This); o != nil {
			for len(o.targets) > 0 {
				s.dropResizeTarget(o, len(o.targets)-1)
			}
		}
		return sobek.Undefined()
	})
}

// resizeObserver is the state of an observer that watches something, or nil.
func (s *Sandbox) resizeObserver(this sobek.Value) *resizeObserver {
	for _, o := range s.resizeObservers {
		if o.object == this {
			return o
		}
	}
	return nil
}

func (o *resizeObserver) target(id dom.NodeID) int {
	return slices.IndexFunc(o.targets, func(t *resizeTarget) bool { return t.node == id })
}

// holdResizeTarget has the element measured from the next frame on. It fails
// when as many are measured as can be; a place may be free by a later frame.
func (s *Sandbox) holdResizeTarget(t *resizeTarget, n *dom.Node) bool {
	if s.resizeHeld >= maxResizeHeld || !s.tree.ObserveElement(n) {
		return false
	}
	s.resizeHeld++
	t.held = s.wrap(n).(*sobek.Object)
	return true
}

func (s *Sandbox) releaseResizeTarget(t *resizeTarget) {
	if t.held != nil {
		t.held = nil
		s.resizeHeld--
		s.tree.UnobserveElement(t.node)
	}
}

func (s *Sandbox) dropResizeTarget(o *resizeObserver, i int) {
	s.releaseResizeTarget(o.targets[i])
	o.targets = slices.Delete(o.targets, i, i+1)
	s.resizeTargets--
	if len(o.targets) == 0 {
		s.resizeObservers = slices.DeleteFunc(s.resizeObservers, func(other *resizeObserver) bool { return other == o })
	}
}

type resizeReport struct {
	observer *resizeObserver
	entries  []resizeChange
}

type resizeChange struct {
	target *resizeTarget
	object *sobek.Object
	size   image.Point
}

// DeliverResizes tells observers about sizes that the last frame changed. The
// loop calls it once for every frame, so a callback that changes a size again
// hears of it with the next one.
func (s *Sandbox) DeliverResizes() error {
	if s.disabled || len(s.resizeObservers) == 0 {
		return nil
	}
	var reports []resizeReport
	for _, o := range slices.Clone(s.resizeObservers) {
		r := resizeReport{observer: o}
		for i := len(o.targets) - 1; i >= 0; i-- {
			t := o.targets[i]
			n := s.tree.Node(t.node)
			if n == nil { // removed, and dropped by script
				s.dropResizeTarget(o, i)
				continue
			}
			var size image.Point
			var object *sobek.Object
			switch attached := s.tree.Attached(n); {
			case attached && t.held == nil:
				s.holdResizeTarget(t, n) // back in the document: the next frame has its size
				continue
			case attached:
				object = t.held
				if s.cfg.ClientRect != nil {
					rect, _ := s.cfg.ClientRect(t.node)
					size = rect.Size()
				}
			default:
				object = s.liveWrapper(t.node)
				s.releaseResizeTarget(t)
			}
			if size != t.reported && object != nil {
				r.entries = append(r.entries, resizeChange{t, object, size})
			}
		}
		if len(r.entries) > 0 {
			slices.Reverse(r.entries) // targets were walked backwards, to remove some
			reports = append(reports, r)
		}
	}
	if len(reports) == 0 {
		return nil
	}
	return s.Run(func(*sobek.Runtime) error {
		for _, r := range reports {
			if err := s.reportResize(r); err != nil {
				return err
			}
		}
		return nil
	})
}

func (s *Sandbox) reportResize(r resizeReport) error {
	var entries []any
	for _, e := range r.entries {
		if !slices.Contains(r.observer.targets, e.target) {
			continue // an earlier callback stopped watching it
		}
		e.target.reported = e.size
		entries = append(entries, s.resizeEntry(e))
	}
	if len(entries) == 0 {
		return nil
	}
	_, err := r.observer.callback(r.observer.object, s.vm.NewArray(entries...), r.observer.object)
	var interrupted *sobek.InterruptedError
	var overflow *sobek.StackOverflowError
	if err == nil || errors.As(err, &interrupted) || errors.As(err, &overflow) {
		return err
	}
	return s.reportEventError(err, "ResizeObserver")
}

func (s *Sandbox) resizeEntry(e resizeChange) *sobek.Object {
	vm := s.vm
	entry := vm.NewObject()
	_ = entry.SetPrototype(s.resizeEntryProto)
	defineFrozen(entry, "target", e.object)
	rect := vm.NewObject()
	for _, side := range []struct {
		name  string
		value int
	}{{"x", 0}, {"y", 0}, {"width", e.size.X}, {"height", e.size.Y}, {"top", 0}, {"right", e.size.X}, {"bottom", e.size.Y}, {"left", 0}} {
		_ = rect.Set(side.name, side.value)
	}
	defineFrozen(entry, "contentRect", rect)
	for _, name := range []string{"borderBoxSize", "contentBoxSize"} {
		size := vm.NewObject()
		_ = size.Set("inlineSize", e.size.X)
		_ = size.Set("blockSize", e.size.Y)
		defineFrozen(entry, name, vm.NewArray(size))
	}
	return entry
}
