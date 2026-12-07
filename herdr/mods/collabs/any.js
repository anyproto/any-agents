// The any server as this mod uses it: plain calls through `fetch`, and live
// subscriptions over a raw socket. A subscription is a POST sent as HTTP/1.0,
// so the server streams the events as plain bytes (no chunked encoding).
//
// `connect(host, port)` is injected: herdr's `net.connect` in the app, a
// node:net adapter in the smoke test. Both resolve to a socket with
// `write(string)`, `read()` (bytes, or null at EOF) and `close()`.

import { Buffer } from "buffer";
import { SseReader } from "./sse.js";

export class AnyError extends Error {
  constructor(message, status) {
    super(message);
    this.status = status;
  }
}

export class Any {
  constructor(addr, connect) {
    this.addr = addr;
    const i = addr.lastIndexOf(":");
    this.host = addr.slice(0, i);
    this.port = Number(addr.slice(i + 1));
    this.connect = connect;
  }

  async call(method, path, body) {
    const opts = { method };
    if (body !== undefined) {
      opts.headers = { "Content-Type": "application/json" };
      opts.body = JSON.stringify(body);
    }
    const r = await fetch(`http://${this.addr}/v1${path}`, opts);
    const text = await r.text();
    if (!r.ok) throw new AnyError(`${method} ${path}: ${r.status} ${text.slice(0, 200)}`, r.status);
    return text ? JSON.parse(text) : null;
  }

  get(path) {
    return this.call("GET", path);
  }

  post(path, body) {
    return this.call("POST", path, body);
  }

  // One subscription stream. Calls onEvent(event, data) for every event but
  // `closed`, and resolves with why it ended: the `closed` reason, "eof", or
  // "stopped" once run.stopped is set (run.close() also aborts a read).
  // run.beat is the time bytes last came: the server sends a keepalive every
  // 25 s, so a stream that is alive never goes much longer without.
  async stream(path, body, onEvent, run) {
    const sock = await this.connect(this.host, this.port);
    run.sock = sock;
    try {
      if (run.stopped) return "stopped";
      const payload = JSON.stringify(body);
      await sock.write(
        `POST /v1${path} HTTP/1.0\r\n` +
          `Host: ${this.addr}\r\n` +
          "Content-Type: application/json\r\n" +
          "Accept: text/event-stream\r\n" +
          `Content-Length: ${Buffer.from(payload, "utf8").length}\r\n\r\n` +
          payload,
      );
      const reader = new SseReader();
      for (;;) {
        if (run.stopped) return "stopped";
        const chunk = await sock.read(65536);
        run.beat = Date.now();
        if (run.stopped) return "stopped";
        if (chunk === null) return "eof";
        const { head, events } = reader.push(chunk);
        if (head && head.status !== 200) throw new AnyError(`subscribe ${path}: HTTP ${head.status}`, head.status);
        for (const e of events) {
          const data = e.data ? JSON.parse(e.data) : null;
          if (e.event === "closed") return data?.reason ?? "closed";
          onEvent(e.event, data);
        }
      }
    } finally {
      run.sock = null;
      try {
        sock.close();
      } catch {
        // already closed
      }
    }
  }
}

// A subscription handle. Every try at streaming is a run (h.attempt()); a
// newer run retires the one before it, which stops as soon as it wakes.
// stop() ends the subscription for good.
export function handle() {
  const h = {
    stopped: false,
    ended: false, // the server ended it for good (object deleted, client error)
    current: null,
    attempt() {
      const run = {
        sock: null,
        beat: Date.now(),
        running: true,
        get stopped() {
          return h.stopped || h.current !== run;
        },
        close() {
          try {
            run.sock?.close();
          } catch {
            // already closed
          }
        },
      };
      h.current?.close();
      h.current = run;
      return run;
    },
    stop() {
      h.stopped = true;
      h.current?.close();
    },
  };
  return h;
}

// Applies one subscription event to a Map of rows by id, as any's JavaScript
// quickstart does: a snapshot replaces the window, changes add, update and
// remove. Returns true when the map changed.
export function applyEvent(rows, event, data) {
  if (event === "snapshot") {
    rows.clear();
    for (const r of data?.records ?? []) rows.set(r.id, r);
    return true;
  }
  if (event === "changes") {
    for (const ch of data ?? []) {
      for (const a of ch.added ?? []) rows.set(a.id, a.doc);
      for (const u of ch.updated ?? []) rows.set(u.id, u.doc);
      for (const r of ch.removed ?? []) rows.delete(r.id);
    }
    return true;
  }
  return false;
}

// When a failed stream should not be retried: a client error other than
// 401 (auth comes back after a restart) and 429.
export const fatal = (err) => err?.status >= 400 && err.status < 500 && err.status !== 401 && err.status !== 429;
