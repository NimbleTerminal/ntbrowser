// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

package dom

import (
	"math"
	"strconv"
	"strings"
)

// SetImageViewport updates the CSS width and device pixel ratio used for img
// source selection. The author attributes remain available through the DOM.
func (t *Tree) SetImageViewport(width int, scale float64) bool {
	if width == t.imageWidth && scale == t.imageScale {
		return false
	}
	t.imageWidth, t.imageScale = width, scale
	t.dirty = true
	return true
}

// ImageSource selects a width or density candidate. Unsupported lists fall
// back to src. URLs are only selected here; the loader vets each request.
func (t *Tree) ImageSource(n *Node) (string, bool) {
	src, hasSrc := n.Attr("src")
	set, _ := n.Attr("srcset")
	if set == "" || t.imageWidth <= 0 {
		return src, hasSrc
	}
	sizes, _ := n.Attr("sizes")
	slot := imageSlotWidth(sizes, float64(t.imageWidth))
	target := max(1, t.imageScale)
	best, density := "", 0.0
	choose := func(url string, d float64) {
		if density == 0 || (density < target && d > density) || (d >= target && d < density) {
			best, density = url, d
		}
	}
	var kind byte
	has1x := false
	const space = " \t\r\n\f"
	for count := 0; ; count++ {
		set = strings.TrimLeft(set, space+",")
		if set == "" {
			break
		}
		if count >= 128 {
			return src, hasSrc
		}
		// Commas within a URL are data. Trailing commas terminate a
		// descriptorless candidate, as does the end of the list.
		end := strings.IndexAny(set, space)
		if end < 0 {
			end = len(set)
		}
		url := set[:end]
		set = set[end:]
		desc := ""
		if strings.HasSuffix(url, ",") {
			url = strings.TrimRight(url, ",")
		} else {
			desc, set, _ = strings.Cut(set, ",")
			desc = strings.Trim(desc, space)
		}
		unit, d := byte('x'), 1.0
		if desc != "" {
			unit = desc[len(desc)-1]
			value := desc[:len(desc)-1]
			switch unit {
			case 'w':
				w, err := strconv.ParseUint(value, 10, 32)
				if err != nil || w == 0 {
					return src, hasSrc
				}
				d = float64(w) / slot
			case 'x':
				var err error
				d, err = strconv.ParseFloat(value, 64)
				if err != nil || d <= 0 || math.IsNaN(d) || math.IsInf(d, 0) {
					return src, hasSrc
				}
			default:
				return src, hasSrc
			}
		}
		if kind != 0 && kind != unit {
			return src, hasSrc
		}
		kind = unit
		has1x = has1x || unit == 'x' && d == 1
		choose(url, d)
	}
	if kind == 'x' && !has1x && src != "" {
		choose(src, 1)
	}
	if best == "" {
		return src, hasSrc
	}
	return best, true
}

// Recognize common sizes lists of px/vw lengths and optional min/max-width
// queries. A list without a matching supported size defaults to 100vw.
func imageSlotWidth(sizes string, viewport float64) float64 {
	for entry := range strings.SplitSeq(sizes, ",") {
		entry = strings.TrimSpace(entry)
		if strings.HasPrefix(entry, "(") {
			query, length, ok := strings.Cut(entry[1:], ")")
			name, limit, hasLimit := strings.Cut(query, ":")
			w, valid := imageLength(strings.TrimSpace(limit), viewport)
			if !ok || !hasLimit || !valid {
				continue
			}
			switch strings.TrimSpace(name) {
			case "max-width":
				if viewport > w {
					continue
				}
			case "min-width":
				if viewport < w {
					continue
				}
			default:
				continue
			}
			entry = strings.TrimSpace(length)
		}
		if width, ok := imageLength(entry, viewport); ok {
			return width
		}
	}
	return viewport
}

func imageLength(value string, viewport float64) (float64, bool) {
	if len(value) < 3 {
		return 0, false
	}
	n, err := strconv.ParseFloat(value[:len(value)-2], 64)
	switch value[len(value)-2:] {
	case "vw":
		n *= viewport / 100
	case "px":
	default:
		return 0, false
	}
	return n, err == nil && n > 0 && !math.IsInf(n, 0)
}
