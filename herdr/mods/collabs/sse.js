// Reading an any subscription from raw socket bytes: the HTTP/1.0 response
// head, then Server-Sent Events. Asked over HTTP/1.0 the any server streams
// the events as plain bytes, with no chunked encoding.
//
// Pure: no herdr imports, so `node --test` runs it (sse.test.js).

import { Buffer } from "buffer";

const LF = 10;
const CR = 13;

const utf8 = (bytes) => Buffer.from(bytes).toString("utf8");

function concat(a, b) {
  if (a.length === 0) return b;
  const out = new Uint8Array(a.length + b.length);
  out.set(a, 0);
  out.set(b, a.length);
  return out;
}

// The index just past the blank line that ends an HTTP head, or -1.
export function headEnd(bytes) {
  for (let i = 0; i < bytes.length; i++) {
    if (bytes[i] !== LF) continue;
    if (bytes[i + 1] === LF) return i + 2;
    if (bytes[i + 1] === CR && bytes[i + 2] === LF) return i + 3;
  }
  return -1;
}

// "HTTP/1.0 200 OK" and its headers (names lowercased).
export function parseHead(text) {
  const lines = text.split(/\r?\n/);
  const m = /^HTTP\/\d(?:\.\d)?\s+(\d{3})/.exec(lines[0] ?? "");
  const headers = {};
  for (const line of lines.slice(1)) {
    const i = line.indexOf(":");
    if (i > 0) headers[line.slice(0, i).trim().toLowerCase()] = line.slice(i + 1).trim();
  }
  return { status: m ? Number(m[1]) : 0, headers };
}

// Cuts a byte stream into SSE frames at blank lines. Frames are cut on the
// bytes and decoded whole, so a character split across two reads stays intact.
export class FrameSplitter {
  constructor(decode = utf8) {
    this.decode = decode;
    this.buf = new Uint8Array(0);
    this.lineStart = 0;
  }

  push(chunk) {
    const from = this.buf.length;
    this.buf = concat(this.buf, chunk);
    const frames = [];
    let start = 0;
    for (let i = from; i < this.buf.length; i++) {
      if (this.buf[i] !== LF) continue;
      const end = i > this.lineStart && this.buf[i - 1] === CR ? i - 1 : i;
      if (end === this.lineStart) {
        if (this.lineStart > start) frames.push(this.decode(this.buf.subarray(start, this.lineStart)));
        start = i + 1;
      }
      this.lineStart = i + 1;
    }
    if (start > 0) {
      this.buf = this.buf.slice(start);
      this.lineStart -= start;
    }
    return frames;
  }
}

// One frame's event name and data, as any's JavaScript quickstart reads them:
// `event:` names it, several `data:` lines join, `:` lines are comments.
// Null for a frame without data (a keepalive).
export function parseFrame(text) {
  let event = "message";
  const data = [];
  for (const line of text.split(/\r?\n/)) {
    if (line.startsWith(":")) continue;
    if (line.startsWith("event:")) event = line.slice(6).trim();
    else if (line.startsWith("data:")) data.push(line.slice(5).replace(/^ /, ""));
  }
  return data.length ? { event, data: data.join("\n") } : null;
}

// A whole response: push the socket's bytes, get the head once it is
// complete, then the events as they arrive.
export class SseReader {
  constructor(decode = utf8) {
    this.decode = decode;
    this.head = null;
    this.pending = new Uint8Array(0);
    this.frames = new FrameSplitter(decode);
  }

  push(chunk) {
    let head = null;
    let body = chunk;
    if (!this.head) {
      this.pending = concat(this.pending, chunk);
      const end = headEnd(this.pending);
      if (end < 0) return { head: null, events: [] };
      head = this.head = parseHead(this.decode(this.pending.subarray(0, end)));
      body = this.pending.subarray(end);
      this.pending = new Uint8Array(0);
    }
    const events = [];
    for (const frame of this.frames.push(body)) {
      const e = parseFrame(frame);
      if (e) events.push(e);
    }
    return { head, events };
  }
}
