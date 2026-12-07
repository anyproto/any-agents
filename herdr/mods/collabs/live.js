// Live data for one copy of the mod: finds the any server, reads any-agents'
// ids, and keeps the collab rows of every collab space and the active
// sessions current through subscriptions. Reconnects with back-off; a new
// snapshot replaces the rows.
//
// A stream loop must outlive anything: an error thrown by the view's
// callback is logged, not fatal. If a loop still ends, or hangs (a sleep
// herdr cancelled never settles, e.g. across a computer's sleep), heal()
// starts a new one; views call it from render when needsHeal().

import net from "net";
import * as fs from "fs/promises";
import { home, readTextFile } from "herdr";
import { Any, handle, applyEvent, fatal } from "./any.js";
import { parseState, decodeCollab, decodeSession } from "./model.js";
import { collabQuery, sessionQuery } from "./queries.js";

const connect = (host, port) => net.connect(host, port);

// A wait that reconnect() can cut short.
function nap(cx, owner, ms) {
  return new Promise((resolve) => {
    owner.wake = resolve;
    cx.timer.after(ms, () => resolve());
  });
}

// A loop silent for longer than this is hung: a live stream gets a keepalive
// every 25 s, and every wait and network call here gives up within 30 s.
const HUNG_MS = 150000;

// The last stream events, newest last, in the mod's storage
// (~/.config/herdr-app/data/collabs): what went wrong, after the fact.
const LOG_KEY = "collabs.log";
export function log(entry) {
  try {
    const all = JSON.parse(localStorage.getItem(LOG_KEY) ?? "[]");
    all.push({ at: new Date().toISOString(), ...entry });
    localStorage.setItem(LOG_KEY, JSON.stringify(all.slice(-30)));
  } catch {
    // logging must not fail anything
  }
}
const message = (e) => String(e?.message ?? e);

async function read(path) {
  try {
    return await readTextFile(path);
  } catch {
    return null;
  }
}

// Where the server is, the way any-agents finds it: the pinned address, then
// every data dir's server.addr, then the default port. Only a server of this
// account counts.
export async function findServer(identity) {
  const h = home();
  const candidates = [];
  const pin = (await read(`${h}/.any-agents/server-address`))?.trim();
  if (pin && pin !== "auto") candidates.push(pin);
  try {
    for (const d of await fs.readdir(`${h}/.any`)) {
      const a = (await read(`${h}/.any/${d}/server.addr`))?.trim();
      if (a) candidates.push(a);
    }
  } catch {
    // no data dir
  }
  candidates.push("127.0.0.1:2046");
  for (const addr of [...new Set(candidates)]) {
    try {
      const r = await fetch(`http://${addr}/v1/health`);
      if (!r.ok) continue;
      const health = await r.json();
      if (health.account === identity) return addr;
    } catch {
      // not there
    }
  }
  return null;
}

export class Live {
  constructor() {
    this.st = null;
    this.any = null;
    this.setupError = null; // state, server: before any subscription
    this.errors = new Map(); // subscription key → its last error
    this.handles = [];
    this.collabRows = new Map(); // space id → Map(row id → row)
    this.sessionRows = new Map();
    this.members = new Map(); // identity → name
    this.snapshots = new Set();
    this.stopped = false;
  }

  // The first error to show: setup, else any failing subscription.
  get error() {
    return this.setupError ?? [...this.errors.values()][0] ?? null;
  }

  set error(v) {
    this.setupError = v;
  }

  get me() {
    return this.st?.identity ?? null;
  }

  // True once every collab space has delivered its first snapshot.
  get ready() {
    return !!this.st && this.st.collabSpaces.every((sp) => this.snapshots.has(sp.id));
  }

  // opts.collabs / opts.sessions (default true): which subscriptions to open;
  // opts.connected(cx): called once the server is found (a pane opens its own
  // subscriptions there).
  start(cx, changed, opts = {}) {
    cx.spawn(async (cx) => {
      try {
        const text = await read(`${home()}/.any-agents/state.json`);
        this.st = parseState(text ? JSON.parse(text) : null);
      } catch {
        this.error = "any-agents is not set up on this computer";
        changed(cx);
        return;
      }
      if (!this.st.collabSpaces.length) {
        this.error = "no collab space is set up in any-agents";
        changed(cx);
        return;
      }
      for (let delay = 2000; !this.stopped; delay = Math.min(delay * 2, 30000)) {
        const addr = await findServer(this.st.identity);
        if (addr) {
          this.any = new Any(addr, connect);
          break;
        }
        this.error = "the any server is not running";
        changed(cx);
        await nap(cx, this, delay);
      }
      if (this.stopped) return;
      this.error = null;
      opts.connected?.(cx);
      if (opts.collabs === false) {
        for (const sp of this.st.collabSpaces) this.snapshots.add(sp.id);
      } else {
        for (const sp of this.st.collabSpaces) {
          const rows = new Map();
          this.collabRows.set(sp.id, rows);
          this.follow(cx, sp.id, `/spaces/${sp.id}/objects/query/subscribe`, collabQuery(sp), rows, changed, (cx) =>
            this.loadMembers(cx, sp, changed),
          );
        }
      }
      if (this.st.session && opts.sessions !== false) {
        this.follow(cx, "sessions", `/spaces/${this.st.privateId}/objects/query/subscribe`, sessionQuery(this.st.session), this.sessionRows, changed);
      }
    });
  }

  // Keeps `rows` equal to a subscription, reconnecting until the returned
  // handle is stopped. changed(cx, event) runs after every applied event.
  follow(cx, key, path, body, rows, changed, onSnapshot) {
    this.handles = this.handles.filter((x) => !x.stopped);
    const h = handle();
    h.spec = { key, path, body, rows, changed, onSnapshot };
    this.handles.push(h);
    this.run(cx, h);
    return h;
  }

  // A view's callback: its errors are logged, never the stream's end.
  call(key, fn, ...args) {
    try {
      fn?.(...args);
    } catch (e) {
      log({ key, what: "callback threw", error: message(e) });
    }
  }

  // One loop of h's subscription, until h stops or a newer run replaces it.
  run(cx, h) {
    const { key, path, body, rows, changed, onSnapshot } = h.spec;
    const run = h.attempt();
    cx.spawn(async (cx) => {
      let delay = 1000;
      try {
        while (!run.stopped) {
          run.beat = Date.now();
          try {
            const why = await this.any.stream(
              path,
              body,
              (event, data) => {
                if (!applyEvent(rows, event, data)) return;
                if (event === "snapshot") {
                  delay = 1000;
                  this.errors.delete(key);
                  this.snapshots.add(key);
                  this.call(key, onSnapshot, cx);
                }
                this.call(key, changed, cx, event);
              },
              run,
            );
            if (why === "stopped") return;
            if (why === "object_deleted") {
              h.ended = true;
              return;
            }
            log({ key, what: "stream ended", why });
          } catch (e) {
            if (run.stopped) return;
            this.errors.set(key, `any server: ${message(e)}`);
            log({ key, what: "stream failed", error: message(e) });
            this.call(key, changed, cx);
            if (fatal(e)) {
              h.ended = true;
              return;
            }
            const addr = await findServer(this.st.identity);
            if (addr && addr !== this.any.addr) this.any = new Any(addr, connect);
          }
          if (run.stopped) return;
          run.beat = Date.now();
          await nap(cx, run, delay);
          delay = Math.min(delay * 2, 30000);
        }
      } catch (e) {
        log({ key, what: "loop died", error: message(e) });
      } finally {
        run.running = false;
      }
    });
  }

  // Subscriptions whose loop ended or hung.
  broken(now = Date.now()) {
    return this.handles.filter((h) => {
      const r = h.current;
      return !h.stopped && !h.ended && r && (!r.running || now - r.beat > HUNG_MS);
    });
  }

  needsHeal() {
    return this.broken().length > 0;
  }

  // Starts a new loop for every broken subscription.
  heal(cx) {
    for (const h of this.broken()) {
      log({ key: h.spec.key, what: h.current.running ? "hung, restarted" : "dead, restarted" });
      this.run(cx, h);
    }
  }

  // From a view's render: heals after the render (render has no side
  // effects of its own), once however often it renders meanwhile.
  healLater(cx) {
    if (this.healing || !this.needsHeal()) return;
    this.healing = true;
    cx.timer.after(0, (cx) => {
      this.healing = false;
      this.heal(cx);
      cx.notify();
    });
  }

  // Reconnects everything now: a new loop for every subscription (the old
  // ones stop), and a server lookup that is waiting tries again.
  reconnect(cx) {
    log({ what: "reconnect" });
    this.wake?.();
    if (!this.any) return;
    this.errors.clear();
    for (const h of this.handles) if (!h.stopped && !h.ended) this.run(cx, h);
  }

  space(id) {
    return this.st?.collabSpaces.find((sp) => sp.id === id) ?? null;
  }

  loadMembers(cx, sp, changed) {
    cx.spawn(async (cx) => {
      try {
        const r = await this.any.get(`/spaces/${sp.id}/members`);
        for (const m of r?.members ?? []) if (m.identity && m.name) this.members.set(m.identity, m.name);
        changed(cx);
      } catch {
        // names fall back to short ids
      }
    });
  }

  name(identity) {
    if (!identity) return "";
    return this.members.get(identity) ?? identity.slice(0, 8);
  }

  collabs() {
    const out = [];
    for (const sp of this.st?.collabSpaces ?? []) {
      for (const row of this.collabRows.get(sp.id)?.values() ?? []) out.push(decodeCollab(row, sp));
    }
    return out;
  }

  sessions() {
    if (!this.st?.session) return [];
    return [...this.sessionRows.values()].map((r) => decodeSession(r, this.st.session));
  }

  stop() {
    this.stopped = true;
    this.wake?.();
    for (const h of this.handles) h.stop();
  }
}
