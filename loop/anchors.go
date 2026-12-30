// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

package loop

import (
	weburl "github.com/nationallibraryofnorway/whatwg-url/url"
	"nimbleterminal.dev/ntbrowser/dom"
	"nimbleterminal.dev/nthtml/document"
)

// anchorHref uses the same URL interpretation as HTMLAnchorElement, then
// applies the viewer's openable-link filter. This is not authorization:
// NavigateMsg still goes through app's profile gate and netpolicy's checks.
func anchorHref(page *Page, n *dom.Node) string {
	raw, ok := n.Attr("href")
	if !ok {
		return ""
	}
	parse := weburl.Parse // without a base, only a complete address means anything
	if page.Base != "" {
		parse = func(raw string) (*weburl.Url, error) { return weburl.ParseRef(page.Base, raw) }
	}
	u, err := parse(raw)
	if err != nil {
		return ""
	}
	return document.SafeURL(u.Href(false))
}
