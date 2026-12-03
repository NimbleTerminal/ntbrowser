// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

// Assertion and scheduling subset used by the WebCryptoAPI algorithm fixtures.
// The Go test drains every registered subtest in the owning VM, including
// subtests registered asynchronously by a suite's setup promise.
class AssertionError extends Error {}
const cryptoTests = [];
let cryptoVerdict;
function test(fn, name) { cryptoTests.push([fn, name]); }
const promise_test = test;
function subsetTest(fn, ...args) { fn(...args); } // run every shard
function setup() {}
function done() {}
function assert_unreached(message) { throw new AssertionError(message || "unexpected execution"); }
function assert_equals(actual, expected, message) {
    if (!Object.is(actual, expected)) {
        assert_unreached((message || "") + " expected " + expected + ", received " + actual);
    }
}
function assert_true(value, message) { assert_equals(value, true, message); }
function assert_false(value, message) { assert_equals(value, false, message); }
function assert_not_equals(actual, unexpected, message) {
    if (Object.is(actual, unexpected)) assert_unreached(message);
}
function assert_array_equals(actual, expected, message) {
    assert_equals(actual.length, expected.length, message);
    for (let i = 0; i < actual.length; i++) assert_equals(actual[i], expected[i], message);
}
function assert_implements_optional(value, message) { assert_true(value, message); }
function assert_throws_dom(name, fn) {
    try { fn(); } catch (error) {
        assert_true(error instanceof DOMException);
        assert_equals(error.name, name);
        return;
    }
    assert_unreached("expected " + name);
}
function assert_throws_quotaexceedederror(fn) { assert_throws_dom("QuotaExceededError", fn); }
function promise_rejects_dom(t, name, promise) {
    return promise.then(() => assert_unreached("expected " + name), error => {
        assert_true(error instanceof DOMException);
        assert_equals(error.name, name);
    });
}
function runCryptoTest() {
    const [fn, name] = cryptoTests.shift();
    cryptoVerdict = name + " did not settle";
    Promise.resolve().then(() => fn({})).then(
        () => { cryptoVerdict = ""; },
        error => { cryptoVerdict = name + ": " + error; }
    );
}
