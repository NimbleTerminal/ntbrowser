// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

package jsvm

import (
	"errors"

	"github.com/grafana/sobek"
)

// fetch(url, init?) returns a Promise. The sandbox never touches a socket:
// it builds a FetchRequest out of plain strings, hands it to Host.Fetch, and
// settles the promise when the host calls back on the VM goroutine. Only the
// subset of the Fetch API that reader-mode pages need is modelled: method,
// headers, body, and a Response with ok/status/headers/text()/json().
func (s *Sandbox) fetch(call sobek.FunctionCall) sobek.Value {
	vm := s.vm
	promise, resolve, reject := vm.NewPromise()
	req := FetchRequest{URL: call.Argument(0).String(), Method: "GET", Headers: map[string]string{}}
	if init, ok := call.Argument(1).(*sobek.Object); ok {
		if v := init.Get("credentials"); v != nil && !sobek.IsUndefined(v) {
			switch v.String() {
			case "omit":
				req.OmitCookies = true
			case "same-origin", "include":
			default:
				_ = reject(vm.NewTypeError("invalid fetch credentials"))
				return vm.ToValue(promise)
			}
		}
		if m := init.Get("method"); m != nil && !sobek.IsUndefined(m) {
			req.Method = m.String()
		}
		if b := init.Get("body"); b != nil && !sobek.IsUndefined(b) && !sobek.IsNull(b) {
			if _, ok := s.formDataOf(b); ok {
				_ = reject(vm.NewTypeError("sending FormData is not supported"))
				return vm.ToValue(promise)
			}
			req.Body = b.String() // only string bodies; no Blob/FormData/streams
		}
		if h, ok := init.Get("headers").(*sobek.Object); ok {
			for _, k := range h.Keys() {
				if len(req.Headers) >= 8 {
					break
				}
				req.Headers[k] = h.Get(k).String()
			}
		}
	}
	err := s.host.Fetch(req, func(resp FetchResponse, err error) {
		// Runs on the VM goroutine, outside any Run slice, so settle under one.
		_ = s.Run(func(vm *sobek.Runtime) error {
			if err != nil {
				return reject(jsError(vm, err))
			}
			return resolve(s.responseObject(resp, req.Method))
		})
	})
	if err != nil {
		_ = reject(jsError(vm, err))
	}
	return vm.ToValue(promise)
}

func (s *Sandbox) responseObject(r FetchResponse, method string) *sobek.Object {
	vm := s.vm
	o := vm.NewObject()
	defineFrozen(o, "ok", vm.ToValue(r.Status >= 200 && r.Status < 300))
	defineFrozen(o, "status", vm.ToValue(r.Status))
	defineFrozen(o, "statusText", vm.ToValue(r.StatusText))
	defineFrozen(o, "url", vm.ToValue(r.URL))
	headers := vm.NewObject()
	defineFrozen(headers, "get", vm.ToValue(func(c sobek.FunctionCall) sobek.Value {
		if v, ok := r.Headers[toLowerASCII(c.Argument(0).String())]; ok {
			return vm.ToValue(v)
		}
		return sobek.Null()
	}))
	defineFrozen(o, "headers", headers)
	buffer := sobek.Null()
	if toLowerASCII(method) != "head" && r.Status != 204 && r.Status != 205 && r.Status != 304 {
		buffer = vm.ToValue(vm.NewArrayBuffer([]byte(r.Body)))
	}
	claim, err := s.responseBody(sobek.Undefined(), o, buffer)
	if err != nil {
		panic(err)
	}
	consume, _ := sobek.AssertFunction(claim)
	body := func(parse bool) func(sobek.FunctionCall) sobek.Value {
		return func(sobek.FunctionCall) sobek.Value {
			p, resolve, reject := vm.NewPromise()
			available, err := consume(sobek.Undefined())
			if err != nil || !available.ToBoolean() {
				_ = reject(vm.NewTypeError("body already consumed"))
				return vm.ToValue(p)
			}
			if !parse {
				_ = resolve(vm.ToValue(r.Body))
				return vm.ToValue(p)
			}
			// Use the JSON.parse captured at startup, not whatever the page
			// has since assigned to globalThis.JSON.parse.
			v, err := s.jsonParse(sobek.Undefined(), vm.ToValue(r.Body))
			if err != nil {
				_ = reject(errValue(vm, err))
			} else {
				_ = resolve(v)
			}
			return vm.ToValue(p)
		}
	}
	defineFrozen(o, "text", vm.ToValue(body(false)))
	defineFrozen(o, "json", vm.ToValue(body(true)))
	return o
}

func errValue(vm *sobek.Runtime, err error) sobek.Value {
	var ex *sobek.Exception
	if errors.As(err, &ex) {
		return ex.Value()
	}
	return jsError(vm, err)
}

func toLowerASCII(s string) string {
	b := []byte(s)
	for i, c := range b {
		if c >= 'A' && c <= 'Z' {
			b[i] = c + 32
		}
	}
	return string(b)
}
