// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial
package jsvm

import (
	"github.com/grafana/sobek"
	"math"
)

func (s *Sandbox) installScroll() {
	if s.cfg.ScrollPosition == nil || s.cfg.Scroll == nil {
		return
	}
	s.installScrollOn(s.vm.GlobalObject(), s.cfg.ScrollPosition, s.cfg.Scroll)
}

func (s *Sandbox) installScrollOn(g *sobek.Object, position func() (float64, float64), scroll func(float64, float64, bool)) {
	for _, key := range []string{"scrollX", "scrollY", "pageXOffset", "pageYOffset"} {
		s.accessor(g, key, func(sobek.Value) sobek.Value {
			x, y := position()
			if key == "scrollX" || key == "pageXOffset" {
				return s.vm.ToValue(x)
			}
			return s.vm.ToValue(y)
		}, nil)
	}
	for _, name := range []string{"scroll", "scrollTo", "scrollBy"} {
		s.method(g, name, func(c sobek.FunctionCall) sobek.Value {
			relative := name == "scrollBy"
			x, y := position()
			if relative {
				x, y = 0, 0
			}
			number := func(v sobek.Value) float64 {
				n := v.ToFloat()
				if math.IsNaN(n) || math.IsInf(n, 0) {
					return 0
				}
				return math.Max(-1e7, math.Min(1e7, n))
			}
			if len(c.Arguments) < 2 && (sobek.IsNull(c.Argument(0)) || sobek.IsUndefined(c.Argument(0))) {
				return sobek.Undefined()
			}
			if o, ok := c.Argument(0).(*sobek.Object); ok && len(c.Arguments) < 2 {
				if v := o.Get("left"); v != nil && !sobek.IsUndefined(v) {
					x = number(v)
				}
				if v := o.Get("top"); v != nil && !sobek.IsUndefined(v) {
					y = number(v)
				}
				if v := o.Get("behavior"); v != nil && !sobek.IsUndefined(v) {
					b := v.String()
					if b != "auto" && b != "instant" && b != "smooth" {
						panic(s.vm.NewTypeError("invalid scroll behavior"))
					}
				}
			} else if len(c.Arguments) > 0 {
				x, y = number(c.Argument(0)), number(c.Argument(1))
			}
			scroll(x, y, relative)
			return sobek.Undefined()
		})
	}
}
