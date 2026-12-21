// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

package jsvm

import (
	"reflect"

	"github.com/grafana/sobek"
)

const maxMessageCloneBytes = 1 << 20
const maxMessageCloneNodes = 4096
const maxMessageCloneDepth = 64

// makeMessageCloner captures intrinsics before page code runs. It never exports
// an arbitrary object, preserves graph identity, and rejects host capabilities.
// Transfers and less common structured-clone types are deliberately unsupported.
func (s *Sandbox) makeMessageCloner() func(sobek.Value) (sobek.Value, int) {
	vm := s.vm
	ctors := map[string]*sobek.Object{}
	for _, name := range []string{"ArrayBuffer", "DataView", "Date", "Map", "Set", "Uint8Array", "Uint8ClampedArray", "Int8Array", "Uint16Array", "Int16Array", "Uint32Array", "Int32Array", "Float16Array", "Float32Array", "Float64Array", "BigInt64Array", "BigUint64Array"} {
		if o, ok := vm.Get(name).(*sobek.Object); ok {
			ctors[name] = o
		}
	}
	getDescriptor, _ := sobek.AssertFunction(vm.Get("Object").(*sobek.Object).Get("getOwnPropertyDescriptor"))
	getter := func(proto *sobek.Object, key sobek.Value) sobek.Callable {
		d, err := getDescriptor(sobek.Undefined(), proto, key)
		if err != nil {
			panic(err)
		}
		f, _ := sobek.AssertFunction(d.(*sobek.Object).Get("get"))
		return f
	}
	method := func(name, key string) sobek.Callable {
		f, _ := sobek.AssertFunction(ctors[name].Get("prototype").(*sobek.Object).Get(key))
		return f
	}
	typedProto := ctors["Uint8Array"].Get("prototype").(*sobek.Object).Prototype()
	typedTag := getter(typedProto, sobek.SymToStringTag)
	typedBuffer := getter(typedProto, vm.ToValue("buffer"))
	typedOffset := getter(typedProto, vm.ToValue("byteOffset"))
	typedLength := getter(typedProto, vm.ToValue("length"))
	dataProto := ctors["DataView"].Get("prototype").(*sobek.Object)
	dataBuffer := getter(dataProto, vm.ToValue("buffer"))
	dataOffset := getter(dataProto, vm.ToValue("byteOffset"))
	dataLength := getter(dataProto, vm.ToValue("byteLength"))
	dateTime, mapEach, mapSet, setEach, setAdd := method("Date", "getTime"), method("Map", "forEach"), method("Map", "set"), method("Set", "forEach"), method("Set", "add")
	call := func(f sobek.Callable, this sobek.Value, args ...sobek.Value) sobek.Value {
		v, err := f(this, args...)
		if err != nil {
			panic(err)
		}
		return v
	}
	construct := func(name string, args ...sobek.Value) *sobek.Object {
		o, err := vm.New(ctors[name], args...)
		if err != nil {
			panic(err)
		}
		return o
	}
	proxyType := reflect.TypeOf(sobek.Proxy{})
	bufferType := reflect.TypeOf(sobek.ArrayBuffer{})
	plainType := reflect.TypeOf(map[string]interface{}{})
	objectProto := vm.Get("Object").(*sobek.Object).Get("prototype").(*sobek.Object)
	mapSize := getter(ctors["Map"].Get("prototype").(*sobek.Object), vm.ToValue("size"))
	setSize := getter(ctors["Set"].Get("prototype").(*sobek.Object), vm.ToValue("size"))
	weakHas := []sobek.Callable{}
	for _, name := range []string{"WeakMap", "WeakSet"} {
		f, _ := sobek.AssertFunction(vm.Get(name).(*sobek.Object).Get("prototype").(*sobek.Object).Get("has"))
		weakHas = append(weakHas, f)
	}
	return func(input sobek.Value) (sobek.Value, int) {
		seen := map[*sobek.Object]sobek.Value{}
		bytes, nodes := 0, 0
		fail := func() { panic(s.eventException("DataCloneError", "unsupported message data")) }
		charge := func(n int) {
			if n > min(maxMessageCloneBytes, s.cfg.MaxMessageBytes)-bytes {
				s.messageQuota()
			}
			bytes += n
		}
		var clone func(sobek.Value, int) sobek.Value
		clone = func(v sobek.Value, depth int) sobek.Value {
			nodes++
			if nodes > maxMessageCloneNodes || depth > maxMessageCloneDepth {
				s.messageQuota()
			}
			charge(16)
			if _, ok := v.(*sobek.Symbol); ok {
				fail()
			}
			if str, ok := v.(sobek.String); ok {
				if str.Length() > maxMessageCloneBytes/2 {
					s.messageQuota()
				}
				charge(str.Length() * 2)
				return str
			}
			o, object := v.(*sobek.Object)
			if !object {
				if v.ExportType() != nil && v.ExportType().Kind() == reflect.Pointer {
					fail()
				}
				return v
			}
			if copied, ok := seen[o]; ok {
				return copied
			}
			if o.ExportType() == proxyType {
				fail()
			}
			if _, ok := sobek.AssertFunction(o); ok {
				fail()
			}
			if b := s.subtle; b != nil {
				state, err := s.privateGet(b.handles, o)
				if err != nil {
					panic(err)
				}
				if !sobek.IsUndefined(state) {
					k := b.key(o)
					// Key bytes remain in the native handle. Charge storage retained by the clone.
					charge(k.StorageBytes())
					out := b.result(k)
					seen[o] = out
					return out
				}
			}
			if s.private(o) != nil {
				fail()
			}
			if o.ExportType() == bufferType {
				ab := o.Export().(sobek.ArrayBuffer)
				if ab.Detached() {
					fail()
				}
				charge(len(ab.Bytes()))
				out := vm.ToValue(vm.NewArrayBuffer(append([]byte(nil), ab.Bytes()...)))
				seen[o] = out
				return out
			}
			// Native getters validate view brands; own shadow properties are ignored.
			tag := call(typedTag, o)
			var buffer, offset, length sobek.Value
			name := ""
			if !sobek.IsUndefined(tag) {
				name = tag.String()
				buffer = call(typedBuffer, o)
				offset = call(typedOffset, o)
				length = call(typedLength, o)
			} else if b, err := dataBuffer(o); err == nil {
				name = "DataView"
				buffer = b
				offset = call(dataOffset, o)
				length = call(dataLength, o)
			}
			if name != "" {
				copied := clone(buffer, depth+1)
				out := construct(name, copied, offset, length)
				seen[o] = out
				return out
			}
			class := o.ClassName()
			if _, err := mapSize(o); err == nil {
				class = "Map"
			} else if _, err := setSize(o); err == nil {
				class = "Set"
			}
			for _, has := range weakHas {
				if _, err := has(o, o); err == nil {
					fail()
				}
			}
			switch class {
			case "Date":
				out := construct("Date", call(dateTime, o))
				seen[o] = out
				return out
			case "Map", "Set":
				name := class
				out := construct(name)
				seen[o] = out
				// Snapshot before recursively cloning values, whose getters may mutate
				// the source collection. Bound even an adversarially growing collection.
				var entries [][2]sobek.Value
				each := mapEach
				if name == "Set" {
					each = setEach
				}
				call(each, o, vm.ToValue(func(c sobek.FunctionCall) sobek.Value {
					if len(entries) >= maxMessageCloneNodes {
						s.messageQuota()
					}
					charge(16)
					entries = append(entries, [2]sobek.Value{c.Argument(1), c.Argument(0)})
					return sobek.Undefined()
				}))
				for _, entry := range entries {
					if name == "Map" {
						call(mapSet, out, clone(entry[0], depth+1), clone(entry[1], depth+1))
					} else {
						call(setAdd, out, clone(entry[1], depth+1))
					}
				}
				return out
			case "Array", "Object":
				var out *sobek.Object
				if o.ClassName() == "Array" {
					length := value(o, "length").ToInteger()
					if length > maxMessageCloneNodes {
						s.messageQuota()
					}
					out = vm.NewArray()
					_ = out.Set("length", length)
				} else {
					if o.ExportType() != plainType || o.Prototype() != nil && o.Prototype() != objectProto {
						fail()
					}
					out = vm.NewObject()
				}
				seen[o] = out
				keys := o.Keys()
				if len(keys) > maxMessageCloneNodes {
					s.messageQuota()
				}
				for _, key := range keys {
					charge(len(key) * 2)
					v := clone(value(o, key), depth+1)
					_ = out.DefineDataProperty(key, v, sobek.FLAG_TRUE, sobek.FLAG_TRUE, sobek.FLAG_TRUE)
				}
				return out
			default:
				fail()
			}
			return sobek.Undefined()
		}
		out := clone(input, 0)
		return out, bytes
	}
}
