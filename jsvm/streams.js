// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

// Page-local default streams. Queue bookkeeping lives in private realm state;
// byte views retain (and are charged for) their whole backing buffer.
(() => {
  const {Promise, TypeError, RangeError, Number} = globalThis;
  const apply = Reflect.apply;
  const define = Object.defineProperty, ByteArray = Uint8Array;
  const get = Function.prototype.call.bind(WeakMap.prototype.get);
  const set = Function.prototype.call.bind(WeakMap.prototype.set);
  const isView = ArrayBuffer.isView;
  const getter = (obj, key) => Object.getOwnPropertyDescriptor(obj, key).get;
  const bufferBytes = getter(ArrayBuffer.prototype, "byteLength");
  const typedBuffer = getter(Object.getPrototypeOf(Uint8Array.prototype), "buffer");
  const viewBuffer = getter(DataView.prototype, "buffer");
  const streams = new WeakMap(), readers = new WeakMap(), controllers = new WeakMap();
  const token = {};
  const maxEntries = 256, maxBytes = 4 * 1024 * 1024;

  function retainedBytes(value) {
    if (typeof value === "string") return value.length * 2;
    if (typeof value !== "object" || value === null) return 0;
    if (isView(value)) {
      let buffer;
      try { buffer = apply(typedBuffer, value, []); }
      catch { buffer = apply(viewBuffer, value, []); }
      return apply(bufferBytes, buffer, []);
    }
    try { return apply(bufferBytes, value, []); } catch { return 0; }
  }

  function state(map, object) {
    const s = get(map, object);
    if (!s) throw new TypeError("Incompatible stream receiver");
    return s;
  }

  function deferred() {
    const d = {__proto__: null};
    d.promise = new Promise((resolve, reject) => { d.resolve = resolve; d.reject = reject; });
    return d;
  }

  // Internal closed-promise rejections are handled even when a page only reads.
  async function observe(promise) { try { await promise; } catch {} }

  function queue() { return {__proto__: null, head: null, tail: null, count: 0}; }
  function push(q, value) {
    const item = {__proto__: null, value, next: null};
    if (q.tail) q.tail.next = item;
    else q.head = item;
    q.tail = item;
    q.count++;
  }
  function shift(q) {
    const item = q.head;
    q.head = item.next;
    if (!q.head) q.tail = null;
    q.count--;
    return item.value;
  }

  function finish(s, status, reason) {
    if (s.status !== "readable") return;
    s.status = status;
    s.reason = reason;
    s.chunks = queue();
    s.bytes = 0;
    s.source = s.pull = s.cancel = null;
    if (s.reader) {
      const r = state(readers, s.reader);
      while (r.reads.count) {
        const read = shift(r.reads);
        if (status === "closed") read.resolve({value: undefined, done: true});
        else read.reject(reason);
      }
      if (status === "closed") r.closed.resolve();
      else r.closed.reject(reason);
    }
  }

  function requestPull(s) {
    if (!s.started || s.closing || s.status !== "readable" || !s.pull) return;
    const pending = s.reader && state(readers, s.reader).reads.count;
    if (!pending && s.chunks.count >= s.highWaterMark) return;
    if (s.pulling) { s.pullAgain = true; return; }
    s.pulling = true;
    runPull(s);
  }
  async function runPull(s) {
    try { await apply(s.pull, s.source, [s.controller]); }
    catch (err) { finish(s, "errored", err); }
    s.pulling = false;
    if (s.pullAgain) { s.pullAgain = false; requestPull(s); }
  }
  async function started(s, result) {
    try { await result; s.started = true; requestPull(s); }
    catch (err) { finish(s, "errored", err); }
  }

  async function cancel(s, reason) {
    s.disturbed = true;
    if (s.status === "errored") throw s.reason;
    if (s.status === "closed") return;
    const fn = s.cancel, source = s.source;
    finish(s, "closed");
    if (fn) await apply(fn, source, [reason]);
  }

  class ReadableStreamDefaultController {
    constructor(secret, s) {
      if (secret !== token) throw new TypeError("Illegal constructor");
      set(controllers, this, s);
    }
    get desiredSize() {
      const s = state(controllers, this);
      if (s.status === "errored") return null;
      if (s.status === "closed") return 0;
      return s.highWaterMark - s.chunks.count;
    }
    enqueue(value) {
      const s = state(controllers, this);
      if (s.closing || s.status !== "readable") throw new TypeError("Stream is no longer open");
      const reads = s.reader && state(readers, s.reader).reads;
      if (reads && reads.count) shift(reads).resolve({value, done: false});
      else {
        const bytes = retainedBytes(value);
        if (s.chunks.count >= maxEntries || bytes > maxBytes - s.bytes) {
          const err = new RangeError("Stream queue limit exceeded");
          finish(s, "errored", err);
          throw err;
        }
        push(s.chunks, {__proto__: null, value, bytes});
        s.bytes += bytes;
      }
      requestPull(s);
    }
    close() {
      const s = state(controllers, this);
      if (s.closing || s.status !== "readable") throw new TypeError("Stream is no longer open");
      s.closing = true;
      if (!s.chunks.count) finish(s, "closed");
    }
    error(reason) { finish(state(controllers, this), "errored", reason); }
  }

  class ReadableStreamDefaultReader {
    constructor(stream) {
      const s = state(streams, stream);
      if (s.reader) throw new TypeError("Stream is locked");
      const closed = deferred();
      observe(closed.promise);
      set(readers, this, {__proto__: null, stream: s, closed, reads: queue()});
      s.reader = this;
      if (s.status === "closed") closed.resolve();
      if (s.status === "errored") closed.reject(s.reason);
    }
    get closed() { return state(readers, this).closed.promise; }
    async read() {
      const r = state(readers, this), s = r.stream;
      if (!s) throw new TypeError("Reader lock released");
      s.disturbed = true;
      if (s.status === "errored") throw s.reason;
      if (s.status === "closed") return {value: undefined, done: true};
      if (s.chunks.count) {
        const item = shift(s.chunks);
        s.bytes -= item.bytes;
        if (s.closing && !s.chunks.count) finish(s, "closed");
        else requestPull(s);
        return {value: item.value, done: false};
      }
      if (r.reads.count >= maxEntries) throw new RangeError("Too many pending stream reads");
      const d = deferred();
      push(r.reads, d);
      requestPull(s);
      return d.promise;
    }
    async cancel(reason) {
      const s = state(readers, this).stream;
      if (!s) throw new TypeError("Reader lock released");
      await cancel(s, reason);
    }
    releaseLock() {
      const r = state(readers, this), s = r.stream;
      if (!s) return;
      s.reader = r.stream = null;
      const err = new TypeError("Reader lock released");
      if (s.status !== "readable") { r.closed = deferred(); observe(r.closed.promise); }
      r.closed.reject(err);
      while (r.reads.count) shift(r.reads).reject(err);
    }
  }

  class ReadableStream {
    constructor(source = {}, strategy = {}) {
      if (source.type !== undefined || strategy.size !== undefined)
        throw new TypeError("Only default streams with count-based queuing are supported");
      const hwm = strategy.highWaterMark;
      const highWaterMark = hwm === undefined ? 1 : Number(hwm);
      if (!(highWaterMark >= 0)) throw new RangeError("Invalid highWaterMark");
      const start = source.start, pull = source.pull, cancel = source.cancel;
      if ((start !== undefined && typeof start !== "function") ||
          (pull !== undefined && typeof pull !== "function") ||
          (cancel !== undefined && typeof cancel !== "function"))
        throw new TypeError("Invalid underlying source callback");
      const s = {__proto__: null, status: "readable", source, pull, cancel, highWaterMark,
        reader: null, chunks: queue(), bytes: 0, started: false, closing: false,
        pulling: false, pullAgain: false};
      set(streams, this, s);
      s.controller = new ReadableStreamDefaultController(token, s);
      started(s, start && apply(start, source, [s.controller]));
    }
    get locked() { return !!state(streams, this).reader; }
    getReader(options = {}) {
      if (options != null && options.mode !== undefined) throw new TypeError("Unsupported stream reader mode");
      return new ReadableStreamDefaultReader(this);
    }
    async cancel(reason) {
      const s = state(streams, this);
      if (s.reader) throw new TypeError("Stream is locked");
      await cancel(s, reason);
    }
  }

  for (const ctor of [ReadableStream, ReadableStreamDefaultReader, ReadableStreamDefaultController]) {
    Object.defineProperty(ctor.prototype, Symbol.toStringTag, {value: ctor.name, configurable: true});
    Object.defineProperty(globalThis, ctor.name, {value: ctor});
  }
  // Returned only to the host. Fetch already bounded and buffered these bytes.
  const enqueue = ReadableStreamDefaultController.prototype.enqueue;
  const close = ReadableStreamDefaultController.prototype.close;
  return function installResponseBody(response, buffer) {
    const body = buffer === null ? null : new ReadableStream({__proto__: null, pull(controller) {
      if (buffer !== null) apply(enqueue, controller, [new ByteArray(buffer)]);
      buffer = null;
      apply(close, controller, []);
    }}, {__proto__: null, highWaterMark: 0});
    const s = body && state(streams, body);
    define(response, "body", {__proto__: null, value: body, enumerable: true});
    define(response, "bodyUsed", {__proto__: null, get: () => !!(s && s.disturbed), enumerable: true});
    return () => {
      if (!s) return true;
      if (s.reader || s.disturbed) return false;
      s.disturbed = true;
      buffer = null;
      finish(s, "closed");
      return true;
    };
  };
})();
