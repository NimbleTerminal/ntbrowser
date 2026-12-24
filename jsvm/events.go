// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial
package jsvm

import (
	"cmp"
	"errors"
	"fmt"
	"runtime"
	"strconv"
	"strings"
	"weak"

	"github.com/grafana/sobek"
	"nimbleterminal.dev/ntbrowser/dom"
)

func value(o *sobek.Object, key string) sobek.Value {
	if o == nil {
		return sobek.Undefined()
	}
	v := o.Get(key)
	if v == nil {
		return sobek.Undefined()
	}
	return v
}
func flag(o *sobek.Object, key string) bool { return value(o, key).ToBoolean() }
func (s *Sandbox) record() *sobek.Object    { o := s.vm.NewObject(); _ = o.SetPrototype(nil); return o }
func (s *Sandbox) private(v sobek.Value) *sobek.Object {
	r, err := s.privateGet(s.eventPrivate, v)
	if err != nil {
		panic(err)
	}
	o, _ := r.(*sobek.Object)
	return o
}
func (s *Sandbox) putPrivate(key sobek.Value, state *sobek.Object) {
	if _, err := s.privateSet(s.eventPrivate, key, state); err != nil {
		panic(err)
	}
}
func (s *Sandbox) brand(v sobek.Value, kind string) *sobek.Object {
	state := s.private(v)
	if state == nil || value(state, "kind").String() != kind {
		panic(s.vm.NewTypeError("not a " + kind))
	}
	return state
}
func (s *Sandbox) registerEventTarget(w *sobek.Object, id dom.NodeID) {
	if s.private(w) != nil {
		return
	}
	if id == 0 {
		if len(s.extraTargets) >= s.cfg.MaxListeners {
			s.collectNow()
			if len(s.extraTargets) >= s.cfg.MaxListeners {
				panic(s.vm.NewTypeError("too many EventTargets"))
			}
		}
		s.extraTargetNext++
		id = -s.extraTargetNext
		s.extraTargets[id] = true
		s.weakW[id] = weak.Make(w)
		runtime.AddCleanup(w, s.collectedCleanup, id)
	}
	state := s.record()
	_ = state.Set("kind", "EventTarget")
	_ = state.Set("id", int64(id))
	_ = state.Set("listeners", s.record())
	_ = state.Set("handlers", s.record())
	s.putPrivate(w, state)
}
func (s *Sandbox) listenerList(w *sobek.Object, typ string, create bool) *sobek.Object {
	state := s.brand(w, "EventTarget")
	bag := state.Get("listeners").(*sobek.Object)
	arr, _ := bag.Get(typ).(*sobek.Object)
	if arr == nil && create {
		arr = s.vm.NewArray()
		_ = arr.SetPrototype(nil)
		_ = bag.Set(typ, arr)
	}
	return arr
}
func arrayValues(arr *sobek.Object) []sobek.Value {
	if arr == nil {
		return nil
	}
	n := int(arr.Get("length").ToInteger())
	out := make([]sobek.Value, 0, n)
	for i := 0; i < n; i++ {
		out = append(out, arr.Get(strconv.Itoa(i)))
	}
	return out
}
func (s *Sandbox) eventTargetThis(v sobek.Value) *sobek.Object {
	if sobek.IsNull(v) || sobek.IsUndefined(v) {
		v = s.vm.GlobalObject()
	}
	s.brand(v, "EventTarget")
	return v.(*sobek.Object)
}
func (s *Sandbox) bindEventTarget(p *sobek.Object) {
	s.method(p, "addEventListener", func(c sobek.FunctionCall) sobek.Value {
		target := s.eventTargetThis(c.This)
		if len(c.Arguments) < 2 {
			panic(s.vm.NewTypeError("missing event listener arguments"))
		}
		s.addEventListener(target, c.Argument(0).String(), c.Argument(1), c.Argument(2))
		return sobek.Undefined()
	})
	s.method(p, "removeEventListener", func(c sobek.FunctionCall) sobek.Value {
		target := s.eventTargetThis(c.This)
		if len(c.Arguments) < 2 {
			panic(s.vm.NewTypeError("missing event listener arguments"))
		}
		capture := false
		if o, ok := c.Argument(2).(*sobek.Object); ok {
			capture = flag(o, "capture")
		} else {
			capture = c.Argument(2).ToBoolean()
		}
		s.removeEventListener(target, c.Argument(0).String(), c.Argument(1), capture)
		return sobek.Undefined()
	})
	s.method(p, "dispatchEvent", func(c sobek.FunctionCall) sobek.Value {
		target := s.eventTargetThis(c.This)
		state := s.brand(c.Argument(0), "Event")
		if flag(state, "dispatching") || !flag(state, "initialized") {
			panic(s.eventException("InvalidStateError", "event is already dispatching or uninitialized"))
		}
		_ = state.Set("trusted", false)
		canceled, err := s.dispatchEvent(target, c.Argument(0).(*sobek.Object))
		if err != nil {
			panic(err)
		}
		return s.vm.ToValue(!canceled)
	})
}
func (s *Sandbox) addEventListener(w *sobek.Object, typ string, callback, options sobek.Value) {
	if sobek.IsNull(callback) || sobek.IsUndefined(callback) {
		return
	}
	if _, ok := callback.(*sobek.Object); !ok {
		panic(s.vm.NewTypeError("listener must be an object or function"))
	}
	capture, once, passive := false, false, false
	signal := sobek.Undefined()
	if o, ok := options.(*sobek.Object); ok {
		capture = flag(o, "capture")
		once = flag(o, "once")
		if v := value(o, "passive"); !sobek.IsUndefined(v) {
			passive = v.ToBoolean()
		} else {
			passive = s.defaultPassive(w, typ)
		}
		signal = value(o, "signal")
	} else {
		capture = options.ToBoolean()
		passive = s.defaultPassive(w, typ)
	}
	if !sobek.IsUndefined(signal) && !sobek.IsNull(signal) {
		st := s.brand(signal, "EventTarget")
		if !flag(st, "signal") {
			panic(s.vm.NewTypeError("signal must be AbortSignal"))
		}
		if flag(st, "aborted") {
			return
		}
	}
	for _, v := range arrayValues(s.listenerList(w, typ, false)) {
		r := v.(*sobek.Object)
		if flag(r, "capture") == capture && value(r, "callback").StrictEquals(callback) {
			return
		}
	}
	if s.nListen >= s.cfg.MaxListeners {
		s.collectNow()
		if s.nListen >= s.cfg.MaxListeners {
			panic(s.vm.NewTypeError("too many event listeners"))
		}
	}
	r := s.record()
	_ = r.Set("callback", callback)
	_ = r.Set("capture", capture)
	_ = r.Set("once", once)
	_ = r.Set("passive", passive)
	_ = r.Set("signal", signal)
	arr := s.listenerList(w, typ, true)
	_ = arr.Set(strconv.Itoa(int(arr.Get("length").ToInteger())), r)
	id := dom.NodeID(s.brand(w, "EventTarget").Get("id").ToInteger())
	s.nListen++
	if s.listenCount[id] == nil {
		s.listenCount[id] = map[string]int{}
	}
	s.listenCount[id][typ]++
	s.typeCount[typ]++
	if typ == "abort" {
		s.refreshSignalPin(w)
	}
	if n := s.tree.Node(id); n != nil {
		s.tree.AddListener(n, typ)
		if s.tree.ComposedRoot(n) == s.tree.Root() {
			s.strong[id] = w
		}
	}
}
func (s *Sandbox) removeRecord(w *sobek.Object, typ string, record *sobek.Object) {
	if flag(record, "removed") {
		return
	}
	_ = record.Set("removed", true)
	arr := s.listenerList(w, typ, false)
	kept := s.vm.NewArray()
	_ = kept.SetPrototype(nil)
	for _, v := range arrayValues(arr) {
		if v != record {
			_ = kept.Set(strconv.Itoa(int(kept.Get("length").ToInteger())), v)
		}
	}
	bag := s.brand(w, "EventTarget").Get("listeners").(*sobek.Object)
	if kept.Get("length").ToInteger() == 0 {
		_ = bag.Delete(typ)
	} else {
		_ = bag.Set(typ, kept)
	}
	id := dom.NodeID(s.brand(w, "EventTarget").Get("id").ToInteger())
	s.nListen--
	s.typeCount[typ]--
	if s.typeCount[typ] <= 0 {
		delete(s.typeCount, typ)
	}
	if counts := s.listenCount[id]; counts != nil {
		counts[typ]--
		if counts[typ] <= 0 {
			delete(counts, typ)
			if n := s.tree.Node(id); n != nil {
				s.tree.RemoveListener(n, typ)
			}
		}
		if len(counts) == 0 {
			delete(s.listenCount, id)
			delete(s.strong, id)
		}
	}
	if typ == "abort" {
		s.refreshSignalPin(w)
	}
}
func (s *Sandbox) removeEventListener(w *sobek.Object, typ string, callback sobek.Value, capture bool) {
	for _, v := range arrayValues(s.listenerList(w, typ, false)) {
		r := v.(*sobek.Object)
		if flag(r, "capture") == capture && value(r, "callback").StrictEquals(callback) {
			s.removeRecord(w, typ, r)
			return
		}
	}
}

func (s *Sandbox) forgetCounts(id dom.NodeID) {
	s.forgetMessagePort(id)
	for typ, count := range s.listenCount[id] {
		s.nListen -= count
		s.typeCount[typ] -= count
		if s.typeCount[typ] <= 0 {
			delete(s.typeCount, typ)
		}
	}
	delete(s.listenCount, id)
	delete(s.strong, id)
	delete(s.extraTargets, id)
	if timer, ok := s.abortTimers[id]; ok {
		s.host.ClearTimer(timer)
		delete(s.abortTimers, id)
	}
}

type Event struct {
	Type   string
	Target dom.NodeID // 0 targets the focused element (keyboard) or the document
	Key    string     // keydown: DOM KeyboardEvent.key where known
	Href   string     // click: the resolved href of the target or its nearest <a>, if any
	// NoBubble suppresses the bubbling phase (focus, blur); capture still runs.
	NoBubble bool
	// AllowDetached is reserved for host-delivered image load/error events.
	AllowDetached bool
	NonCancelable bool
	// Press is the reader's act behind a click. While the page handles that
	// click, play() may start one video.
	Press Press
}

// Dispatch is host-only. Synthetic dispatch never enters default-action code.
func (s *Sandbox) Dispatch(ev Event) (prevented bool, err error) {
	if s.disabled {
		return false, ErrDisabled
	}
	target := s.tree.Root()
	if ev.Target != 0 {
		target = s.tree.Node(ev.Target)
		if target == nil || !s.tree.Attached(target) && !ev.AllowDetached {
			return false, nil
		}
	} else if ev.Type == "keydown" || ev.Type == "keyup" {
		if n := s.tree.Node(s.active); n != nil && s.tree.Attached(n) {
			target = n
		}
	}
	run := func(*sobek.Runtime) error {
		proto := s.eventProto
		switch ev.Type {
		case "keydown", "keyup", "keypress":
			proto = s.specialEventProtos["KeyboardEvent"]
		case "click":
			proto = s.specialEventProtos["MouseEvent"]
		case "focus", "blur", "focusin", "focusout":
			proto = s.specialEventProtos["FocusEvent"]
		}
		event := s.newEvent(ev.Type, !ev.NoBubble, !ev.NonCancelable, false, proto)
		s.initializeSpecialEvent(event, proto, nil)
		state := s.brand(event, "Event")
		_ = state.Set("trusted", true)
		_ = state.Set("key", ev.Key)
		_ = state.Set("href", ev.Href)
		prevented, err = s.dispatchEvent(s.wrap(target).(*sobek.Object), event)
		return err
	}
	if s.running {
		err = run(s.vm)
	} else {
		if ev.Type == "click" {
			s.press = ev.Press // until Run returns
		}
		err = s.Run(run)
	}
	return
}
func (s *Sandbox) dispatchEvent(target, event *sobek.Object) (bool, error) {
	state := s.brand(event, "Event")
	if flag(state, "dispatching") || !flag(state, "initialized") {
		panic(s.eventException("InvalidStateError", "event is already dispatching or uninitialized"))
	}
	if s.eventDepth >= 64 {
		panic(s.vm.NewTypeError("event dispatch depth limit exceeded"))
	}
	s.eventDepth++
	defer func() { s.eventDepth-- }()
	typ := value(state, "type").String()
	path := []*sobek.Object{target}
	id := dom.NodeID(s.brand(target, "EventTarget").Get("id").ToInteger())
	if n := s.tree.Node(id); n != nil {
		for parent := n.Parent(); parent != nil; parent = parent.Parent() {
			path = append(path, s.wrap(parent).(*sobek.Object))
		}
		if s.tree.Attached(n) && typ != "load" {
			path = append(path, s.vm.GlobalObject())
		}
	}
	vals := make([]any, len(path))
	for i, p := range path {
		vals[i] = p
	}
	_ = state.Set("path", s.vm.NewArray(vals...))
	_ = state.Set("dispatching", true)
	_ = state.Set("target", target)
	if flag(state, "documentLoad") {
		_ = state.Set("target", s.docObj)
	}
	defer func() {
		_ = state.Set("dispatching", false)
		_ = state.Set("currentTarget", sobek.Null())
		_ = state.Set("phase", 0)
		_ = state.Set("stop", false)
		_ = state.Set("immediate", false)
		_ = state.Set("passive", false)
		_ = state.Set("path", s.vm.NewArray())
	}()
	invoke := func(w *sobek.Object, capture bool, phase int) error {
		_ = state.Set("currentTarget", w)
		_ = state.Set("phase", phase)
		for _, v := range arrayValues(s.listenerList(w, typ, false)) {
			r := v.(*sobek.Object)
			if flag(state, "immediate") {
				break
			}
			if flag(r, "removed") || flag(r, "capture") != capture {
				continue
			}
			if flag(r, "once") {
				s.removeRecord(w, typ, r)
			}
			_ = state.Set("passive", flag(r, "passive"))
			err := s.invokeEventListener(value(r, "callback"), w, event)
			_ = state.Set("passive", false)
			if err != nil {
				var interrupted *sobek.InterruptedError
				var overflow *sobek.StackOverflowError
				if errors.As(err, &interrupted) || errors.As(err, &overflow) {
					return err
				}
				if reportErr := s.reportEventError(err, typ); reportErr != nil {
					return reportErr
				}
			}
		}
		return nil
	}
	for i := len(path) - 1; i > 0 && !flag(state, "stop"); i-- {
		if err := invoke(path[i], true, 1); err != nil {
			return flag(state, "canceled"), err
		}
	}
	if !flag(state, "stop") {
		if err := invoke(target, true, 2); err != nil {
			return flag(state, "canceled"), err
		}
		if err := invoke(target, false, 2); err != nil {
			return flag(state, "canceled"), err
		}
	}
	if flag(state, "bubbles") {
		for i := 1; i < len(path) && !flag(state, "stop"); i++ {
			if err := invoke(path[i], false, 3); err != nil {
				return flag(state, "canceled"), err
			}
		}
	}
	return flag(state, "canceled"), nil
}
func (s *Sandbox) invokeEventListener(callback sobek.Value, target, event *sobek.Object) (err error) {
	exception := s.vm.Try(func() {
		fn, ok := sobek.AssertFunction(callback)
		this := sobek.Value(target)
		if !ok {
			object := callback.(*sobek.Object)
			fn, ok = sobek.AssertFunction(object.Get("handleEvent"))
			this = object
		}
		if !ok {
			panic(s.vm.NewTypeError("listener.handleEvent is not callable"))
		}
		_, err = fn(this, event)
	})
	if exception != nil {
		return exception
	}
	return err
}
func (s *Sandbox) reportEventError(err error, typ string) error {
	message := err.Error()
	filename := ""
	line, column := 0, 0
	thrown := sobek.Value(sobek.Null())
	var exception *sobek.Exception
	if errors.As(err, &exception) {
		thrown = exception.Value()
		message = safeString(thrown)
		filename, line, column = exceptionPosition(exception)
	}
	canceled, reportErr := false, error(nil)
	if exception != nil {
		canceled, reportErr = s.fireUncaught(exception)
	} else {
		canceled, reportErr = s.fireErrorEvent(message, "", 0, 0, thrown)
	}
	if reportErr != nil {
		return reportErr
	}
	if !canceled {
		if line > 0 {
			message += fmt.Sprintf(" at %s:%d:%d", filename, line, column)
		}
		s.host.Log("error", "uncaught in "+typ+" listener: "+safeString(s.vm.ToValue(message)))
	}
	return nil
}

// fireErrorEvent dispatches a trusted ErrorEvent at window and reports whether
// a listener canceled it, which marks the error handled. It runs inside an
// active Run, under its watchdog; a returned error is an interrupt or stack
// overflow for the strike path. An error thrown while one is being reported
// fires no further event. The page may not learn what a muted script holds.
func (s *Sandbox) fireErrorEvent(message, filename string, line, column int, thrown sobek.Value) (canceled bool, err error) {
	if s.eventErrorReporting {
		return false, nil
	}
	s.eventErrorReporting = true
	defer func() { s.eventErrorReporting = false }()
	if s.mutedScripts[filename] {
		message, filename, line, column, thrown = "Script error.", "", 0, 0, sobek.Null()
	}
	e := s.newEvent("error", false, true, false, s.specialEventProtos["ErrorEvent"])
	st := s.private(e)
	for _, internal := range []string{"#inline-", "#dynamic-inline"} {
		// Logs tell inline scripts apart by a suffix; to the page they are the document.
		if i := strings.LastIndex(filename, internal); i > 0 {
			filename = filename[:i]
		}
	}
	for k, v := range map[string]any{"message": message, "filename": filename, "lineno": line, "colno": column, "error": thrown, "trusted": true} {
		_ = st.Set(k, v)
	}
	return s.dispatchEvent(s.vm.GlobalObject(), e)
}

// MuteErrors keeps what is in the script fetched from url out of the page's
// error events, as browsers do for another site's script without CORS consent.
// The console, which only the reader sees, still gets the details.
func (s *Sandbox) MuteErrors(url string) {
	if s.mutedScripts == nil {
		s.mutedScripts = map[string]bool{}
	}
	if url != "" {
		s.mutedScripts[url] = true
	}
}

// exceptionPosition is where an exception was thrown, by the captured frames.
func exceptionPosition(exception *sobek.Exception) (filename string, line, column int) {
	for _, frame := range exception.Stack() {
		if p := frame.Position(); p.Line > 0 {
			return p.Filename, p.Line, p.Column
		}
	}
	return "", 0, 0
}

// fireUncaught reports an exception that escaped a script, module, timer,
// listener or other callback.
func (s *Sandbox) fireUncaught(exception *sobek.Exception) (canceled bool, err error) {
	filename, line, column := exceptionPosition(exception)
	named := false
	for _, frame := range exception.Stack() {
		// Evaluated code belongs to the script that called eval.
		if name := frame.Position().Filename; name != "" && !strings.HasPrefix(name, "<") {
			if s.mutedScripts[name] {
				filename = name
			}
			named = true
			break
		}
	}
	if !named && s.evaluating != nil {
		filename = cmp.Or(s.mutedInGraph(s.evaluating), filename)
	}
	return s.fireErrorEvent(safeString(exception.Value()), filename, line, column, exception.Value())
}

// reportSyntaxError fires the error event for a script that did not parse and
// returns the error to log, or nil when a listener handled it. Syntax this
// engine lacks is a gap of the browser, not an error of the page.
func (s *Sandbox) reportSyntaxError(err error) error {
	var syntax *sobek.CompilerSyntaxError
	if errors.Is(err, ErrUnsupportedSyntax) || !errors.As(err, &syntax) {
		return err
	}
	fire := func(vm *sobek.Runtime) error {
		message, filename, line, column := "SyntaxError: "+safeString(vm.ToValue(syntax.Message)), "", 0, 0
		if syntax.File != nil {
			p := syntax.File.Position(syntax.Offset)
			filename, line, column = p.Filename, p.Line, p.Column
		}
		thrown := sobek.Value(sobek.Null())
		if obj, newErr := vm.New(vm.Get("SyntaxError"), vm.ToValue(syntax.Message)); newErr == nil {
			thrown = obj
		}
		canceled, fireErr := s.fireErrorEvent(message, filename, line, column, thrown)
		if canceled {
			err = nil
		}
		return fireErr
	}
	var fireErr error
	if s.running {
		fireErr = fire(s.vm)
	} else {
		fireErr = s.Run(fire)
	}
	if fireErr != nil {
		return fireErr
	}
	return err
}

func (s *Sandbox) defaultPassive(w *sobek.Object, typ string) bool {
	if typ != "touchstart" && typ != "touchmove" && typ != "wheel" && typ != "mousewheel" {
		return false
	}
	if w == s.vm.GlobalObject() || w == s.docObj {
		return true
	}
	id := dom.NodeID(s.brand(w, "EventTarget").Get("id").ToInteger())
	n := s.tree.Node(id)
	return n != nil && (n == s.tree.Body() || n.Tag() == "html" && n.Parent() == s.tree.Root())
}
