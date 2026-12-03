// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

package jsvm

import "testing"

func checkStream(t *testing.T, source, want string) {
	t.Helper()
	s, _, _ := formSandbox(t, "")
	defer s.Close()
	if err := s.Eval("stream-test.js", "let result; (async () => {"+source+"})().then(v => result = String(v), e => result = String(e));"); err != nil {
		t.Fatal(err)
	}
	if got := s.vm.Get("result").String(); got != want {
		t.Fatalf("stream result = %q, want %q", got, want)
	}
}

func TestStreamInlinePayload(t *testing.T) {
	checkStream(t, `
		let c;
		const stream = new ReadableStream({start(controller) {
			c = controller;
			c.enqueue(new TextEncoder().encode("first"));
		}});
		const reader = stream.getReader();
		const first = await reader.read();
		const pending = reader.read();
		c.enqueue(new TextEncoder().encode("second"));
		c.close();
		const last = await reader.read();
		await reader.closed;
		reader.releaseLock();
		const decode = b => new TextDecoder().decode(b.value);
		return [decode(first), decode(await pending), last.done, stream.locked];
	`, "first,second,true,false")
}

func TestStreamPullAndCancel(t *testing.T) {
	checkStream(t, `
		let calls = 0, reason;
		const stream = new ReadableStream({
			async pull(c) { await Promise.resolve(); c.enqueue(++calls); },
			cancel(r) { reason = r; }
		}, {highWaterMark: 0});
		const r = stream.getReader();
		const values = await Promise.all([r.read(), r.read()]);
		const pending = r.read();
		await r.cancel("leave");
		return [values[0].value, values[1].value, (await pending).done, reason];
	`, "1,2,true,leave")
}

func TestStreamErrorsAndLimits(t *testing.T) {
	checkStream(t, `
		let c;
		const stream = new ReadableStream({start(controller) { c = controller; }});
		const reader = stream.getReader();
		const pending = reader.read().catch(e => e.name);
		reader.releaseLock();
		const r = stream.getReader();
		for (let i = 0; i < 256; i++) c.enqueue(i);
		let overflow;
		try { c.enqueue(1); } catch (err) { overflow = err; }
		const same = await r.read().catch(e => e === overflow);
		return [await pending, same, await r.closed.catch(e => e.name), c.desiredSize === null];
	`, "TypeError,true,RangeError,true")
	checkStream(t, `
		const stream = new ReadableStream({start(c) {
			c.enqueue(new Uint8Array(4194305).subarray(0, 1));
		}});
	`, "RangeError: Stream queue limit exceeded")
}

func TestFetchResponseStreamAndBodyMethodsShareConsumption(t *testing.T) {
	s, _, _ := formSandbox(t, "")
	defer s.Close()
	for _, name := range []string{"first", "second"} {
		if err := s.vm.Set(name, s.responseObject(FetchResponse{Status: 200, Body: "hello"}, "GET")); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Eval("response.js", `let result;
	(async () => {
		const reader = first.body.getReader();
		const locked = await first.text().catch(e => e.name);
		const bytes = await reader.read();
		const end = await reader.read();
		reader.releaseLock();
		const used = await first.text().catch(e => e.name);
		const text = await second.text();
		result = [locked, new TextDecoder().decode(bytes.value), end.done, first.bodyUsed, used, text,
			(await second.body.getReader().read()).done].join();
	})();`); err != nil {
		t.Fatal(err)
	}
	if got := s.vm.Get("result").String(); got != "TypeError,hello,true,true,TypeError,hello,true" {
		t.Fatal(got)
	}
}
