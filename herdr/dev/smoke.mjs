// Read-only smoke test of the collabs mod's any client against a live any
// server, from node: `node herdr/dev/smoke.mjs [host:port]`. It opens the same
// subscriptions the mod opens, prints the first snapshot of each, waits a few
// seconds for changes, and stops. It writes nothing.

import netNode from "node:net";
import { readFileSync } from "node:fs";
import { homedir } from "node:os";
import { Any, handle, applyEvent } from "../mods/collabs/any.js";
import { parseState, decodeCollab, decodeSession, inbox } from "../mods/collabs/model.js";
import { collabQuery, sessionQuery } from "../mods/collabs/queries.js";

// node:net as herdr's net module: write(string), read() → bytes or null, close().
function connect(host, port) {
  return new Promise((resolve, reject) => {
    const s = netNode.connect(port, host);
    const queue = [];
    let waiter = null;
    let ended = false;
    const give = (v) => {
      if (waiter) {
        const w = waiter;
        waiter = null;
        w(v);
      } else if (v !== null) queue.push(v);
    };
    s.on("data", (d) => give(new Uint8Array(d)));
    s.on("end", () => {
      ended = true;
      give(null);
    });
    s.on("close", () => {
      ended = true;
      give(null);
    });
    s.once("error", reject);
    s.once("connect", () =>
      resolve({
        write: (str) => new Promise((r) => s.write(str, r)),
        read: () => (queue.length ? Promise.resolve(queue.shift()) : ended ? Promise.resolve(null) : new Promise((r) => (waiter = r))),
        close: () => s.destroy(),
      }),
    );
  });
}

const home = homedir();
const st = parseState(JSON.parse(readFileSync(`${home}/.any-agents/state.json`, "utf8")));
const addr = process.argv[2] ?? readFileSync(`${home}/.any-agents/server-address`, "utf8").trim();
const any = new Any(addr, connect);
console.log("server", addr, "identity", st.identity.slice(0, 8));

const health = await any.get("/health");
console.log("health account matches:", health.account === st.identity);

const runs = [];
for (const sp of st.collabSpaces) {
  const rows = new Map();
  const h = handle();
  let events = 0;
  runs.push(
    any
      .stream(`/spaces/${sp.id}/objects/query/subscribe`, collabQuery(sp), (event, data) => {
        events++;
        if (applyEvent(rows, event, data) && event === "snapshot") {
          const v = inbox([...rows.values()].map((r) => decodeCollab(r, sp)), st.identity);
          console.log(`${sp.name}: ${rows.size} collabs; asking ${v.asking.length}, yours ${v.yours.length}, open ${v.open.length}, yours with unread ${v.unread}`);
          for (const c of v.asking) console.log("  asking:", c.name);
        } else if (event === "changes") console.log(`${sp.name}: change, ${rows.size} rows`);
      }, h.attempt())
      .then((why) => console.log(`${sp.name}: stream ended (${why}) after ${events} events`)),
  );
  setTimeout(() => h.stop(), 4000);
}
if (st.session) {
  const rows = new Map();
  const h = handle();
  runs.push(
    any
      .stream(`/spaces/${st.privateId}/objects/query/subscribe`, sessionQuery(st.session), (event, data) => {
        if (applyEvent(rows, event, data) && event === "snapshot") {
          const sessions = [...rows.values()].map((r) => decodeSession(r, st.session));
          console.log(`sessions: ${sessions.length} active; with a terminal ${sessions.filter((s) => s.terminal).length}`);
        }
      }, h.attempt())
      .then((why) => console.log(`sessions: stream ended (${why})`)),
  );
  setTimeout(() => h.stop(), 4000);
}
await Promise.all(runs);
