// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

package jsvm

import (
	"strings"
	"testing"
)

func TestTemplateCloneInteraction(t *testing.T) {
	s, tree, _ := formSandbox(t, `<button id=add>Add</button><main id=list></main><template id=row><label>Item<input value=base></label><template><i>nested</i></template><script>throw Error("inert")</script></template>`)
	defer s.Close()
	if len(tree.Scripts) != 0 || strings.Contains(tree.Serialize(), "nested") {
		t.Fatal("template content escaped into document")
	}
	eventEval(t, s, `
	const template=document.getElementById("row"),content=template.content, input=content.querySelector("input");
	assert(template instanceof HTMLTemplateElement && template instanceof HTMLElement && template instanceof Element && content instanceof DocumentFragment && content instanceof Node);
	assert(content===template.content && template.firstChild===null && template.childNodes.length===0);
	assert(content.nodeType===11 && content.nodeName==="#document-fragment" && content.nodeValue===null);
	assert(content.ownerDocument instanceof Document && content.ownerDocument!==document && content.ownerDocument.defaultView===null && !content.isConnected);
	assert(content.firstChild.ownerDocument===content.ownerDocument && content.firstChild.parentElement===null);
	assert(document.querySelector("input")===null && !content.getRootNode({composed:true}).isConnected);
	assert(template.cloneNode().content.childNodes.length===0);
	const copy=template.cloneNode(true);
	assert(copy.content!==content && copy.content.querySelector("template").innerHTML==="<i>nested</i>");
	input.value="edited"; let clicks=0;
	input.addEventListener("click",()=>clicks++);
	const list=document.getElementById("list"),add=document.getElementById("add");
	add.addEventListener("click",()=>{const row=document.importNode(content,true);assert(row.ownerDocument===document);list.appendChild(row)});
	add.dispatchEvent(new Event("click"));add.dispatchEvent(new Event("click"));
	const fields=list.querySelectorAll("input");
	assert(fields instanceof NodeList && fields.item(0)===fields[0]);
	assert(fields.length===2 && fields[0]!==fields[1] && fields[0].value==="edited");
	fields[0].value="one"; fields[0].dispatchEvent(new Event("click"));
	assert(fields[1].value==="edited" && clicks===0 && input.value==="edited");
	const created=document.createElement("template");
	created.innerHTML='<b id="inside"></b><template><u>inner</u></template>';
	assert(created.content.getElementById("inside")===created.content.firstChild);
	assert(created.content.lastChild.content.firstChild.ownerDocument===content.ownerDocument);
	assert(created.innerHTML.includes("<template><u>inner</u></template>"));
	assert(document.importNode(created,{}).content.children.length===2);
	assert(document.importNode(created,{selfOnly:true}).content.children.length===0);
	const adopted=document.adoptNode(created.content.firstChild);
	assert(adopted.ownerDocument===document && adopted.parentNode===null && created.content.firstChild!==adopted);
	`)
}

func TestFragmentInsertionAndRecords(t *testing.T) {
	s, _, _ := formSandbox(t, `<main id=m><b></b></main>`)
	defer s.Close()
	eventEval(t, s, `
	const f=new DocumentFragment(), m=document.querySelector("main");
	const live=f.children, childNodes=f.childNodes;
	const a=document.createElement("i"), b=document.createElement("i");
	f.append(a,b);f.prepend("hello"); const text=f.firstChild;
	assert(live instanceof HTMLCollection && childNodes instanceof NodeList);
	assert(live===f.children && live.length===2 && childNodes.length===3);
	const records=new MutationObserver(()=>{});records.observe(f,{childList:true});records.observe(m,{childList:true});
	const end=m.firstChild;
	assert(m.insertBefore(f,end)===f);
	assert(!live.length && !childNodes.length && m.firstChild===text && end.previousSibling===b);
	const changes=records.takeRecords();
	assert(changes.length===2 && changes[0].target===f && changes[0].removedNodes.length===3);
	assert(changes[1].target===m && changes[1].addedNodes[0]===text && changes[1].nextSibling===end);
	f.replaceChildren("start",a);m.replaceChild(f,b);
	assert(f.firstChild===null && a.parentNode===m && b.parentNode===null);
	m.moveBefore(a,text);assert(m.firstChild===a);
	const g=document.createDocumentFragment();g.append(m);let error;
	try{m.appendChild(g)}catch(e){error=e.name}
	assert(error==="HierarchyRequestError" && g.firstChild===m);
	`)
}
