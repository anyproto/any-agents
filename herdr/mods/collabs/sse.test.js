import { test } from "node:test";
import assert from "node:assert/strict";
import { Buffer } from "node:buffer";
import { SseReader, FrameSplitter, parseFrame, headEnd, parseHead } from "./sse.js";

const bytes = (s) => new Uint8Array(Buffer.from(s, "utf8"));

const RESPONSE =
  "HTTP/1.0 200 OK\r\nContent-Type: text/event-stream\r\nCache-Control: no-cache\r\n\r\n" +
  "event: ready\ndata: {}\n\n" +
  ": keepalive\n\n" +
  'event: snapshot\ndata: {"records":[{"id":"a","any":{"name":"Ünïcode — ✓"}}]}\n\n' +
  'event: changes\ndata: [{"added":[{"id":"b","doc":{"id":"b"}}]}]\n\n';

function feed(reader, buf, step) {
  let head = null;
  const events = [];
  for (let i = 0; i < buf.length; i += step) {
    const out = reader.push(buf.subarray(i, Math.min(i + step, buf.length)));
    if (out.head) head = out.head;
    events.push(...out.events);
  }
  return { head, events };
}

test("a whole response in one read", () => {
  const { head, events } = feed(new SseReader(), bytes(RESPONSE), 1 << 20);
  assert.equal(head.status, 200);
  assert.equal(head.headers["content-type"], "text/event-stream");
  assert.deepEqual(events.map((e) => e.event), ["ready", "snapshot", "changes"]);
  assert.equal(JSON.parse(events[1].data).records[0].any.name, "Ünïcode — ✓");
});

test("every split point gives the same events, multi-byte characters included", () => {
  const buf = bytes(RESPONSE);
  const want = feed(new SseReader(), buf, 1 << 20).events;
  for (const step of [1, 2, 3, 5, 7, 13, 64]) {
    const got = feed(new SseReader(), buf, step);
    assert.equal(got.head.status, 200, `step ${step}`);
    assert.deepEqual(got.events, want, `step ${step}`);
  }
});

test("CRLF frames and multi-line data", () => {
  const s = new FrameSplitter();
  const frames = s.push(bytes("event: x\r\ndata: a\r\ndata: b\r\n\r\nevent: y\r\ndata: c\r\n"));
  assert.equal(frames.length, 1);
  assert.deepEqual(parseFrame(frames[0]), { event: "x", data: "a\nb" });
  assert.deepEqual(s.push(bytes("\r\n")).map(parseFrame), [{ event: "y", data: "c" }]);
});

test("a keepalive comment yields no event", () => {
  assert.equal(parseFrame(": keepalive\n"), null);
});

test("an error status is reported with the head", () => {
  const r = new SseReader();
  const out = r.push(bytes('HTTP/1.0 400 Bad Request\r\nContent-Type: application/json\r\n\r\n{"error":{}}'));
  assert.equal(out.head.status, 400);
});

test("headEnd and parseHead", () => {
  assert.equal(headEnd(bytes("HTTP/1.0 200 OK\r\nA: b\r\n\r\nrest")), 25);
  assert.equal(headEnd(bytes("HTTP/1.0 200 OK\nA: b\n\nrest")), 22);
  assert.equal(headEnd(bytes("HTTP/1.0 200 OK\r\nA: b\r\n")), -1);
  assert.deepEqual(parseHead("HTTP/1.1 503 Busy\r\nX-A: 1"), { status: 503, headers: { "x-a": "1" } });
});
