// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial
package dom

import (
	"errors"
	"strings"
)

// selectorGroups splits a selector list at commas outside brackets and quoted
// values, at most eight groups, none empty. The byte bound applies to the
// whole list before any group is parsed.
func selectorGroups(selector string) ([]string, error) {
	if len(selector) > 4096 {
		return nil, errors.New("selector too long")
	}
	var groups []string
	start := 0
	bracket := false
	paren := 0
	var quote rune
	for i, c := range selector {
		switch {
		case quote != 0:
			if c == quote {
				quote = 0
			}
		case c == '"' || c == '\'':
			if bracket {
				quote = c
			}
		case c == '[':
			bracket = true
		case c == ']':
			bracket = false
		case c == '(':
			paren++
		case c == ')':
			paren--
		case c == ',' && !bracket && paren <= 0:
			groups = append(groups, selector[start:i])
			start = i + 1
			if len(groups) >= 8 {
				return nil, errors.New("too many selector groups")
			}
		}
	}
	groups = append(groups, selector[start:])
	for i, g := range groups {
		if strings.Trim(g, " \t\r\n\f") == "" {
			return nil, errors.New("empty selector group")
		}
		groups[i] = g
	}
	return groups, nil
}

// Brackets hold presence and value selectors. Preserve their CSS whitespace,
// and quoted values' brackets, without treating them as combinators. Bound
// work before allocating predicates; escapes and namespaces are rejected
// downstream.
func selectorParts(selector string) ([]string, error) {
	if len(selector) > 4096 {
		return nil, errors.New("selector too long")
	}
	var parts []string
	start := -1
	bracket := false
	paren := 0
	var quote rune
	for i, c := range selector {
		if quote != 0 {
			if c == quote {
				quote = 0
			}
			continue
		}
		switch c {
		case '"', '\'':
			if bracket {
				quote = c
			}
		case '[':
			if bracket {
				return nil, errors.New("nested attribute selector")
			}
			bracket = true
		case ']':
			if !bracket {
				return nil, errors.New("unmatched attribute selector")
			}
			bracket = false
		case '(':
			if paren > 0 {
				return nil, errors.New("nested selector function")
			}
			paren++
		case ')':
			if paren == 0 {
				return nil, errors.New("unmatched parenthesis")
			}
			paren--
		case '>':
			if !bracket && paren == 0 {
				if start >= 0 {
					parts = append(parts, selector[start:i])
					start = -1
				}
				parts = append(parts, ">")
				if len(parts) > 15 {
					return nil, errors.New("too many selector parts")
				}
				continue
			}
		case ' ', '\t', '\r', '\n', '\f':
			if !bracket && paren == 0 {
				if start >= 0 {
					parts = append(parts, selector[start:i])
					start = -1
					if len(parts) > 15 {
						return nil, errors.New("too many selector parts")
					}
				}
				continue
			}
		}
		if start < 0 {
			start = i
		}
	}
	if bracket || quote != 0 || paren != 0 {
		return nil, errors.New("unclosed attribute selector or function")
	}
	if start >= 0 {
		parts = append(parts, selector[start:])
	}
	return parts, nil
}

// Matches evaluates the same bounded selector subset as Query for one node,
// including detached elements. It does not scan unrelated document nodes.
func (t *Tree) Matches(n *Node, selector string) (bool, error) {
	matches, err := selectorMatcher(selector)
	if err != nil {
		return false, err
	}
	return matches(n)
}

// Closest is n or its nearest ancestor element that Matches the selector, or
// nil.
func (t *Tree) Closest(n *Node, selector string) (*Node, error) {
	matches, err := selectorMatcher(selector)
	if err != nil {
		return nil, err
	}
	for ; n != nil; n = n.parent {
		if n.kind != Element {
			continue
		}
		if ok, err := matches(n); ok || err != nil {
			return n, err
		}
	}
	return nil, nil
}

// selectorMatcher parses a selector once for any number of nodes, which share
// one work budget.
func selectorMatcher(selector string) (func(*Node) (bool, error), error) {
	groups, err := selectorGroups(selector)
	if err != nil {
		return nil, err
	}
	q := &queryState{}
	var chains []selectorChain
	for _, group := range groups {
		chain, err := compoundChain(group, q, true)
		if err != nil {
			return nil, err
		}
		chains = append(chains, chain)
	}
	return func(n *Node) (bool, error) {
		matched := false
		for _, chain := range chains {
			if chain.matches(n, nil, false) {
				matched = true
			}
		}
		if q.exceeded {
			return false, ErrLimit
		}
		return matched, nil
	}, nil
}
