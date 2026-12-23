// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial
package jsvm

import (
	"errors"
	"fmt"
	"strings"

	"github.com/grafana/sobek"
	"nimbleterminal.dev/ntbrowser/dom"
)

const MaxDynamicScripts = 256
const MaxPendingScripts = 32

type ScriptRequest struct {
	ID          dom.NodeID
	Kind        dom.ScriptKind
	HasSrc      bool
	URL, Inline string
	Integrity   string
	CrossOrigin string
	Async       bool
}
type scriptState struct {
	started, ordered bool
	pin              *sobek.Object
}

func (s *Sandbox) scriptNode(v sobek.Value) *dom.Node {
	n := s.node(v)
	if n.Tag() != "script" {
		panic(s.vm.NewTypeError("not an HTMLScriptElement"))
	}
	return n
}
func (s *Sandbox) scriptState(n *dom.Node) *scriptState {
	st := s.scripts[n.ID()]
	if st == nil {
		st = &scriptState{}
		s.scripts[n.ID()] = st
	}
	return st
}
func (s *Sandbox) installScripts() {
	s.scripts = map[dom.NodeID]*scriptState{}
	p := s.vm.NewObject()
	s.scriptProto = p
	_ = p.SetPrototype(s.htmlProto)
	ctor := s.vm.ToValue(func(sobek.ConstructorCall) *sobek.Object { panic(s.vm.NewTypeError("Illegal constructor")) }).(*sobek.Object)
	_ = ctor.Set("prototype", p)
	defineFrozen(p, "constructor", ctor)
	defineFrozen(s.vm.GlobalObject(), "HTMLScriptElement", ctor)
	// The sandbox supports classic, module and import-map scripts. Exact match,
	// as specified by HTMLScriptElement.supports(): no trimming or case folding.
	defineFrozen(ctor, "supports", s.vm.ToValue(func(c sobek.FunctionCall) sobek.Value {
		if len(c.Arguments) == 0 {
			panic(s.vm.NewTypeError("type required"))
		}
		switch c.Argument(0).String() {
		case "classic", "module", "importmap":
			return s.vm.ToValue(true)
		}
		return s.vm.ToValue(false)
	}))
	for _, name := range []string{"src", "type", "integrity", "crossOrigin", "referrerPolicy", "nonce"} {
		attr := strings.ToLower(name)
		s.accessor(p, name, func(t sobek.Value) sobek.Value {
			value, present := s.scriptNode(t).Attr(attr)
			if name == "src" && present {
				value = s.imageURL(value)
			}
			return s.vm.ToValue(value)
		}, func(t, v sobek.Value) {
			n := s.scriptNode(t)
			s.must(s.tree.SetAttr(n, attr, v.String()))
			if name == "src" {
				s.prepareScript(n)
			}
		})
	}
	for _, name := range []string{"defer", "noModule"} {
		attr := strings.ToLower(name)
		s.accessor(p, name, func(t sobek.Value) sobek.Value { _, ok := s.scriptNode(t).Attr(attr); return s.vm.ToValue(ok) }, func(t, v sobek.Value) {
			n := s.scriptNode(t)
			if v.ToBoolean() {
				s.must(s.tree.SetAttr(n, attr, ""))
			} else {
				s.tree.RemoveAttr(n, attr)
			}
		})
	}
	s.accessor(p, "text", func(t sobek.Value) sobek.Value { return s.vm.ToValue(dom.TextContent(s.scriptNode(t))) }, s.setText)
	s.accessor(p, "async", func(t sobek.Value) sobek.Value {
		n := s.scriptNode(t)
		_, attr := n.Attr("async")
		return s.vm.ToValue(!s.scriptState(n).ordered || attr)
	}, func(t, v sobek.Value) {
		n := s.scriptNode(t)
		s.scriptState(n).ordered = true
		if v.ToBoolean() {
			s.must(s.tree.SetAttr(n, "async", ""))
		} else {
			s.tree.RemoveAttr(n, "async")
		}
	})

}

// prepareScript is called at insertion/connected src or text mutation, never by
// the renderer. Started state prevents moves, removals and src edits replaying it.
func (s *Sandbox) prepareScript(n *dom.Node) {
	if n == nil || n.Tag() != "script" || n.ParserScript() || !s.tree.Attached(n) || !s.cfg.DynamicScripts || s.disabled {
		return
	}
	st := s.scriptState(n)
	if st.started {
		return
	}
	typ, hasType := n.Attr("type")
	kind, ok := dom.ClassifyScriptType(typ, hasType)
	if !ok {
		return // data blocks remain inert
	}
	src, external := n.Attr("src")
	text := dom.TextContent(n)
	if !external && text == "" {
		return
	}
	if kind == dom.ScriptClassic {
		if _, noModule := n.Attr("nomodule"); noModule {
			st.started = true
			n.MarkScriptStarted()
			return
		}
	}
	if s.scriptCount >= MaxDynamicScripts {
		panic(s.vm.NewTypeError("dynamic script limit exceeded"))
	}
	if kind == dom.ScriptImportMap {
		st.started = true
		n.MarkScriptStarted()
		s.scriptCount++
		if external {
			s.host.Log("warn", "external importmap scripts are not supported")
			_, err := s.Dispatch(Event{Type: "error", Target: n.ID(), NoBubble: true, AllowDetached: true, NonCancelable: true})
			if err != nil {
				s.host.Log("error", err.Error())
			}
			return
		}
		if err := s.AddImportMap(text, s.cfg.Location); err != nil {
			s.host.Log("error", err.Error())
		}
		return
	}
	if kind == dom.ScriptModule && !external && !s.cfg.AllowDynamicCode {
		st.started = true
		n.MarkScriptStarted()
		s.scriptCount++
		s.host.Log("warn", "dynamic inline module script blocked: dynamic-code is off")
		return
	}
	if external || kind == dom.ScriptModule {
		pending := 0
		for _, state := range s.scripts {
			if state.pin != nil {
				pending++
			}
		}
		if pending >= MaxPendingScripts {
			panic(s.vm.NewTypeError("too many pending dynamic scripts"))
		}
	}
	st.started = true
	n.MarkScriptStarted()
	s.scriptCount++
	if !external && kind == dom.ScriptClassic {
		if !s.cfg.AllowDynamicCode {
			s.host.Log("warn", "dynamic inline script blocked: dynamic-code is off")
			return
		}
		// Reuse the caller's watchdog; do not rearm or clear its interrupt.
		previous := s.currentScript
		s.currentScript = n.ID()
		defer func() { s.currentScript = previous }()
		err := s.evalInserted(s.cfg.Location+"#dynamic-inline", text)
		if err != nil {
			if uncatchable(err) {
				panic(err)
			}
			s.host.Log("error", err.Error())
		}
		return
	}
	st.pin = s.wrap(n).(*sobek.Object)
	integrity, _ := n.Attr("integrity")
	_, asyncAttr := n.Attr("async")
	if s.cfg.LoadScript == nil {
		if kind == dom.ScriptModule {
			s.CompleteModuleScript(n.ID(), "", external, fmt.Errorf("dynamic script loading disabled"), nil)
		} else {
			s.CompleteScript(n.ID(), "", "", fmt.Errorf("dynamic script loading disabled"))
		}
		return
	}
	resolvedSrc := ""
	if external {
		if strings.TrimSpace(src) != "" {
			resolvedSrc = s.imageURL(src)
		}
	}
	corsMode, present := n.Attr("crossorigin")
	if !present {
		if kind == dom.ScriptModule {
			corsMode = "anonymous"
		} else {
			corsMode = "none"
		}
	} else if !strings.EqualFold(corsMode, "use-credentials") {
		corsMode = "anonymous"
	}
	req := ScriptRequest{
		Kind:        kind,
		HasSrc:      external,
		CrossOrigin: corsMode,
		ID:          n.ID(),
		URL:         resolvedSrc,
		Integrity:   integrity,
		Async:       !st.ordered || asyncAttr,
	}
	if !external {
		req.Inline = text
	}
	s.cfg.LoadScript(req)
}

func (s *Sandbox) evalInserted(name, src string) error {
	if len(src) > maxScriptBytes {
		return fmt.Errorf("ntbrowser/jsvm: script over %d bytes", maxScriptBytes)
	}
	ast, err := sobek.Parse(name, src, sandboxParserOptions()...)
	if err != nil {
		return s.reportSyntaxError(classifyCompileError(err))
	}
	program, err := sobek.CompileAST(ast, false)
	if err != nil {
		return s.reportSyntaxError(classifyCompileError(err))
	}
	if s.running {
		_, err = s.vm.RunProgram(program)
		var uncaught *sobek.Exception
		if errors.As(err, &uncaught) {
			canceled, fireErr := s.fireUncaught(uncaught)
			if fireErr != nil {
				return fireErr
			}
			if canceled {
				return nil
			}
		}
		return err
	}
	return s.Run(func(vm *sobek.Runtime) error { _, err := vm.RunProgram(program); return err })
}

// uncatchable reports an error that must unwind to Run and count as a strike.
func uncatchable(err error) bool {
	var interrupted *sobek.InterruptedError
	var overflow *sobek.StackOverflowError
	return errors.As(err, &interrupted) || errors.As(err, &overflow)
}

// awaitParserScripts keeps the wrappers of the external scripts in the page's
// HTML, and so the listeners on them, until each has had its event: the page
// may remove the element and forget it.
func (s *Sandbox) awaitParserScripts() {
	s.parserScripts = map[dom.NodeID]*sobek.Object{}
	for _, script := range s.tree.Scripts {
		if script.HasSrc {
			s.parserScripts[script.ID] = nil
		}
	}
}

// FinishParserScript fires load or error at an external script of the page's
// HTML, also when it was removed.
func (s *Sandbox) FinishParserScript(id dom.NodeID, event string) error {
	defer delete(s.parserScripts, id)
	if s.disabled {
		return nil
	}
	_, err := s.Dispatch(Event{Type: event, Target: id, NoBubble: true, AllowDetached: true, NonCancelable: true})
	return err
}

// CompleteScript runs only on the owning VM goroutine. The loop discards stale
// page completions before calling it. Pending pins retain detached handlers.
func (s *Sandbox) CompleteScript(id dom.NodeID, name, source string, loadErr error) {
	if s.disabled {
		return
	}
	st := s.scripts[id]
	if st == nil || st.pin == nil {
		return
	}
	defer func() { st.pin = nil }()
	event := "load"
	if loadErr != nil {
		event = "error"
	} else {
		previous := s.currentScript
		s.currentScript = id
		err := s.Eval(name, source)
		s.currentScript = previous
		if err != nil {
			s.host.Log("error", err.Error())
		}
	}
	if !s.disabled {
		_, err := s.Dispatch(Event{Type: event, Target: id, NoBubble: true, AllowDetached: true, NonCancelable: true})
		if err != nil {
			s.host.Log("error", err.Error())
		}
	}
}

// logModuleError reports a gap in this browser as a warning, not an error.
func (s *Sandbox) logModuleError(err error) {
	level := "error"
	if errors.Is(err, ErrUnsupportedAPI) || errors.Is(err, ErrUnsupportedSyntax) {
		level = "warn"
	}
	s.host.Log(level, err.Error())
}

// CompleteModuleScript evaluates a dynamically inserted module script after its
// static dependency graph has been loaded on the VM goroutine, then fires its
// element event (error on graph failure, load on external module completion)
// and invokes done once evaluation settles.
func (s *Sandbox) CompleteModuleScript(id dom.NodeID, moduleKey string, external bool, loadErr error, done func()) {
	if done == nil {
		done = func() {}
	}
	if s.disabled {
		done()
		return
	}
	st := s.scripts[id]
	if st == nil || st.pin == nil {
		done()
		return
	}
	if loadErr != nil {
		st.pin = nil
		s.logModuleError(loadErr)
		if !s.disabled {
			_, err := s.Dispatch(Event{Type: "error", Target: id, NoBubble: true, AllowDetached: true, NonCancelable: true})
			if err != nil {
				s.host.Log("error", err.Error())
			}
		}
		done()
		return
	}
	s.EvaluateModule(moduleKey, func(evalErr error) {
		st.pin = nil
		if evalErr != nil {
			s.logModuleError(evalErr)
		}
		if external && !s.disabled {
			_, err := s.Dispatch(Event{Type: "load", Target: id, NoBubble: true, AllowDetached: true, NonCancelable: true})
			if err != nil {
				s.host.Log("error", err.Error())
			}
		}
		done()
	})
}
