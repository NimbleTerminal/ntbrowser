// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

package loop

import (
	"testing"

	tea "charm.land/bubbletea/v2"
)

func TestResizeObserverAfterLayout(t *testing.T) {
	l, sink, _ := formLoop(t, `<div id=a style="width:120px;height:40px">x</div><script>
		new ResizeObserver(es => { const r = es[0].contentRect; console.log("size " + r.width + "x" + r.height); if (r.width === 200) $.style.width = "210px" }).observe(globalThis.$ = document.getElementById("a"));
		addEventListener("keydown", () => { $.style.width = "150px"; $.style.width = "200px" });
	</script>`)
	waitLog(t, sink, "size 120x40")
	l.Input(tea.KeyPressMsg{Code: 'x', Text: "x"})
	waitLog(t, sink, "size 200x40") // the two changes are one
	waitLog(t, sink, "size 210x40")
}
