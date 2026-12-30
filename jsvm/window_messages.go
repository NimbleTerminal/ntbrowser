// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

package jsvm

import (
	"github.com/grafana/sobek"
	weburl "github.com/nationallibraryofnorway/whatwg-url/url"
)

// Window messaging stays inside this document realm. Capture its actual origin
// once; Location writes, document.domain expandos and payload fields cannot
// change event.origin or authorize another receiver. Opaque origins retain
// same-realm identity for '/', but never match another parsed opaque URL.
func (s *Sandbox) installWindowMessages() {
	vm := s.vm
	global := vm.GlobalObject()
	s.messageOrigin = "null"
	if u := s.locationURL(); u != nil {
		s.messageOrigin = anchorOrigin(u)
	}
	if s.cfg.FrameOpaque {
		s.messageOrigin = "null"
	}
	s.method(global, "postMessage", func(c sobek.FunctionCall) sobek.Value {
		if !sobek.IsUndefined(c.This) && !sobek.IsNull(c.This) && c.This != global {
			panic(vm.NewTypeError("not a Window"))
		}
		if len(c.Arguments) == 0 {
			panic(vm.NewTypeError("message required"))
		}
		targetValue := vm.ToValue("/")
		transfer := sobek.Undefined()
		second := c.Argument(1)
		if len(c.Arguments) < 3 && (sobek.IsUndefined(second) || sobek.IsNull(second)) {
			// The optional dictionary defaults to an empty dictionary.
		} else if options, ok := second.(*sobek.Object); ok && len(c.Arguments) < 3 {
			transfer = value(options, "transfer")
			targetValue = value(options, "targetOrigin")
			if sobek.IsUndefined(targetValue) {
				targetValue = vm.ToValue("/")
			}
		} else {
			targetValue = second
			transfer = c.Argument(2)
		}
		target := s.postMessageOriginString(targetValue)
		deliver := target == "*" || target == "/"
		if !deliver {
			parsed, err := weburl.Parse(target)
			if err != nil {
				panic(s.eventException("SyntaxError", "invalid target origin"))
			}
			origin := anchorOrigin(parsed)
			deliver = origin != "null" && origin == s.messageOrigin
		}
		if !sobek.IsUndefined(transfer) {
			vm.ForOf(transfer, func(sobek.Value) bool {
				panic(s.eventException("DataCloneError", "message transfers are not supported"))
			})
		}
		copied, size := s.cloneMessage(c.Argument(0))
		// Getters invoked during cloning may enqueue recursively. Admission must
		// use the current shared queue totals, including origin-mismatched posts.
		if len(s.portMessages) >= s.cfg.MaxMessages || size > s.cfg.MaxMessageBytes-s.messageBytes {
			s.messageQuota()
		}
		s.ensureMessageTask()
		s.portMessages = append(s.portMessages, portMessage{data: copied, bytes: size, window: true, deliver: deliver})
		s.messageBytes += size
		return sobek.Undefined()
	})
}
func (s *Sandbox) postMessageOriginString(v sobek.Value) string {
	v = v.ToString()
	if _, ok := v.(*sobek.Symbol); ok {
		panic(s.vm.NewTypeError("target origin cannot be a Symbol"))
	}
	if str, ok := v.(sobek.String); ok && str.Length() > 2048 {
		panic(s.eventException("SyntaxError", "target origin exceeds 2048 characters"))
	}
	out := v.String()
	if len(out) > 8192 {
		panic(s.eventException("SyntaxError", "target origin too large"))
	}
	return out
}
