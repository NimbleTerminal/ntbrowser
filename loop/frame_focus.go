// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

package loop

import (
	"image"

	"nimbleterminal.dev/ntbrowser/dom"
)

// The reader's focus in iframes. An iframe is one stop in its page's order.
// Once the reader has entered it, by Enter or a click, it stays the page's
// focused element, page.frameFocus names it, page.frameEntered is set, and keys
// go on to its document, which does the same for its own iframes. A wheel sets
// page.frameFocus alone: then only the scrolling keys go there.

// frameLeftMsg goes from an iframe's document to its page: the reader went past
// its last control, or before its first.
type frameLeftMsg struct{ backward bool }

// inFrame reports that the reader has entered an iframe of the page.
func (l *Loop) inFrame(page *Page) bool {
	return page.frameEntered && page.frameFocus != 0 && page.Sandbox.Active() == page.frameFocus
}

// keysTo is the document in the iframe that has the keys, and the generation of
// it that is on screen; nil unless that document is the iframe's present one.
func (l *Loop) keysTo(page *Page) (*Loop, uint64) {
	shown, ok := page.displayedFrames[page.frameFocus]
	if !ok || shown.frame.child == nil || shown.frame.revision != shown.revision {
		return nil, 0
	}
	return shown.frame.child, shown.generation
}

// enterFrame gives the keys to an iframe whose document is on screen.
func (l *Loop) enterFrame(page *Page, n *dom.Node) bool {
	id := n.ID()
	if page.frameFocus != id {
		l.leaveFrame(page)
	}
	before := page.frameFocus
	page.frameFocus = id
	if child, _ := l.keysTo(page); child == nil {
		page.frameFocus = before
		return false
	}
	if page.lastFocus != id {
		l.changeOnBlur(page, page.lastFocus)
		l.report(ignoreDisabled(page.Sandbox.SetFocus(id)))
		if page.lastFocus = page.Sandbox.Active(); page.lastFocus != id {
			page.frameFocus, page.frameEntered = 0, false // a script on the way took it elsewhere
			return false
		}
	}
	page.frameEntered = true
	l.announceFrameFocus()
	l.send(FocusMsg{Source: dom.AnchorID(page.Tree, n), Control: controlInfo(page.Tree, n), User: true, InFrame: true})
	return true
}

// leaveFrame takes the keys back from an iframe. What had the focus in its
// document loses it, so that the next visit starts at an end.
func (l *Loop) leaveFrame(page *Page) {
	if page.frameFocus == 0 {
		return
	}
	if f := page.frames[page.frameFocus]; f != nil && f.child != nil {
		f.child.LeaveFrameFocus()
	}
	page.frameFocus, page.frameEntered = 0, false
	l.announceFrameFocus()
}

// LeaveFrameFocus is the reader's way out of all iframes: the iframe itself is
// the page's focused element again. It is never lost, however much an iframe
// puts into the inbox: whatever task comes next leaves first.
func (l *Loop) LeaveFrameFocus() {
	if l.tryPost(l.leaveFrames) {
		return
	}
	l.leaveAsked.Store(true)
	l.tryPost(func() {}) // in case the inbox has been emptied meanwhile
}

func (l *Loop) leaveFrames() {
	page := l.page
	if page == nil {
		return
	}
	entered := l.inFrame(page)
	l.leaveFrame(page)
	if l.cfg.frameDepth > 0 { // its page has the keys now
		l.changeOnBlur(page, page.lastFocus)
		l.report(ignoreDisabled(page.Sandbox.SetFocus(0)))
		page.lastFocus = page.Sandbox.Active()
	} else if entered {
		l.sendFocus(page, true, false)
	}
}

// tellFocus reports what has the focus in the document, if anything has: a
// script may have given it before the reader came.
func (l *Loop) tellFocus() {
	if l.page != nil && l.page.Sandbox.Active() != 0 {
		l.sendFocus(l.page, true, false)
	}
}

// showInFrame scrolls an iframe's document, which the terminal's viewer cannot,
// until n is in its window.
func (l *Loop) showInFrame(page *Page, n *dom.Node) {
	if l.cfg.frameDepth == 0 {
		return
	}
	var at image.Rectangle
	anchor := dom.AnchorID(page.Tree, n)
	for _, b := range page.boxes {
		if b.Anchor == anchor {
			at = at.Union(b.Bounds)
		}
	}
	point := page.frameScroll
	nearest := func(from, low, high, window int) int { return max(min(from, low), high-window) }
	if !at.Empty() {
		point.X = min(at.Min.X, nearest(point.X, at.Min.X, at.Max.X, l.cfg.Width))
		point.Y = min(at.Min.Y, nearest(point.Y, at.Min.Y, at.Max.Y, l.cfg.FrameHeight))
		l.setFrameScroll(point)
	}
}
