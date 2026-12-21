// Pure logic of the collabs mod: any-agents' state and the any server's rows
// in, what the inbox and the panes show out. No herdr or gpui imports, so
// `node --test` runs it (model.test.js). main.js holds the views and the
// herdr calls; any.js talks to the server.

export const OPEN = ["request", "in_progress"];

const first = (v) => (Array.isArray(v) ? v[0] : v);
const list = (v) => (Array.isArray(v) ? v : v == null || v === "" ? [] : [v]);
const when = (v) => (v && v.$date ? Date.parse(v.$date) : null);

// "any://u/<identity>" → "<identity>"
export const identityOf = (link) =>
  typeof link === "string" && link.startsWith("any://u/") ? link.slice(8) : link ?? null;

export const globalLink = (space, id) => `any://o/${space}/${id}`;

// any-agents' ~/.any-agents/state.json, reduced to what the mod needs: who
// I am, the private space and its Session collection, and every collab space
// with the Collab type and its property ids. Throws when any-agents is not
// set up here.
export function parseState(s) {
  if (!s || !s.identity || !s.private || !s.spaces) throw new Error("any-agents is not set up on this computer");
  const priv = s.spaces[s.private];
  const session = priv?.bundles?.session;
  const collabSpaces = [];
  for (const sp of Object.values(s.spaces)) {
    const c = sp?.bundles?.collab;
    if (sp.kind !== "collab" || !c?.rootId || !c.props) continue;
    collabSpaces.push({ id: sp.id, name: sp.name, type: c.rootId, props: c.props });
  }
  const project = priv?.bundles?.project;
  return {
    identity: s.identity,
    privateId: s.private,
    session: session?.rootId ? { coll: session.rootId, props: session.props ?? {} } : null,
    project: project?.rootId ? { coll: project.rootId, props: project.props ?? {} } : null,
    collabSpaces,
  };
}

// A collab row (objects query) as the mod uses it.
export function decodeCollab(row, sp) {
  const p = row[sp.type] ?? {};
  const v = (k) => p[sp.props[k]];
  return {
    id: row.id,
    space: sp.id,
    spaceName: sp.name,
    link: globalLink(sp.id, row.id),
    name: row.any?.name ?? "",
    status: first(v("status")) ?? "request",
    requester: identityOf(first(v("requester"))),
    assignees: list(v("assignees")).map(identityOf),
    agreed: list(v("agreed")).map(identityOf),
    doneWhen: v("doneWhen") ?? "",
    pr: v("pr") ?? "",
    linear: list(v("linear")),
    originSession: v("originSession") ?? "",
    date: when(v("date")),
    resolvedAt: when(v("resolvedAt")),
    modifiedAt: when(row.modifiedAt) ?? 0,
    unread: row.chat?.unreadCount ?? 0,
    mentions: row.chat?.unreadMentions ?? 0,
  };
}

// The herdr terminal of a session's `terminal` (<app>:<id>): "herdr:t3" is
// t3, a bare "t3" is from before any-agents named the app, and another
// app's terminal (tmux:%5) is none of herdr's.
function herdrTerminal(v) {
  if (typeof v !== "string") return "";
  if (v.startsWith("herdr:")) return v.slice(6);
  return v.includes(":") ? "" : v;
}

// A Session row of the private space. `collabs` is an array of global links
// on newer any-agents, newline-separated text on the first draft of it.
export function decodeSession(row, session) {
  const p = row[session.coll] ?? {};
  const v = (k) => (session.props[k] ? p[session.props[k]] : undefined);
  const collabs = v("collabs");
  return {
    id: row.id,
    status: first(v("status")) ?? "",
    tool: first(v("tool")) ?? "",
    host: v("host") ?? "",
    cwd: v("cwd") ?? "",
    sessionId: v("sessionId") ?? "",
    terminal: herdrTerminal(v("terminal")),
    collabs: Array.isArray(collabs) ? collabs : typeof collabs === "string" ? collabs.split(/\s+/).filter(Boolean) : [],
    project: first(v("project")) ?? "",
    startedAt: when(v("startedAt")),
    modifiedAt: when(row.modifiedAt) ?? 0,
  };
}

const newestFirst = (a, b) => b.modifiedAt - a.modifiedAt || (a.id < b.id ? 1 : a.id > b.id ? -1 : 0);

// The inbox:
// - asking: a request that names me as an assignee, from someone else;
// - yours: other open collabs I requested or am assigned to;
// - open: open collabs with no assignee at all, not mine. (any-agents'
//   session-start digest also counts requests that name someone else.)
// - others: open collabs of other people, assigned to someone;
// - closed: done or canceled ones;
// - unreadClosed: those of closed I requested or am assigned to, while their
//   chat has unread messages (reading it there takes one off).
// The sidebar shows asking, yours, unreadClosed and open; the All collabs
// dialog, the first five.
export function inbox(collabs, me) {
  const v = { asking: [], yours: [], open: [], others: [], closed: [] };
  for (const c of collabs) {
    const assigned = c.assignees.includes(me);
    if (!OPEN.includes(c.status)) v.closed.push(c);
    else if (c.status === "request" && c.requester !== me && assigned) v.asking.push(c);
    else if (c.requester === me || assigned) v.yours.push(c);
    else if (!c.assignees.length) v.open.push(c);
    else v.others.push(c);
  }
  for (const list of Object.values(v)) list.sort(newestFirst);
  const unreadClosed = v.closed.filter((c) => c.unread > 0 && (c.requester === me || c.assignees.includes(me)));
  return { ...v, unreadClosed, unread: v.yours.filter((c) => c.unread > 0).length };
}

// The All collabs filter: every word of `query` appears, case ignored, in
// the title, the space, the status, the PR ("any-sync#858", so "858" and
// "#858" match too) or the name of the requester or an assignee. An empty
// query matches everything.
export function collabMatches(c, query, name = (id) => id ?? "") {
  const words = query.toLowerCase().split(/\s+/).filter(Boolean);
  if (!words.length) return true;
  const hay = [c.name, c.spaceName, c.status?.replace("_", " "), c.pr && prLabel(c.pr), name(c.requester), ...c.assignees.map(name)].join(" ").toLowerCase();
  return words.every((w) => hay.includes(w));
}

// Who still has to agree before a closing collab closes (empty when nobody
// has voted yet).
export function waitingFor(c) {
  if (!c.agreed.length) return [];
  const parties = [...new Set([c.requester, ...c.assignees].filter(Boolean))];
  return parties.filter((p) => !c.agreed.includes(p));
}

// "https://github.com/anyproto/any-store/pull/300" → "any-store#300"
export function prLabel(url) {
  const m = /github\.com\/([^/]+)\/([^/]+)\/pull\/(\d+)/.exec(url ?? "");
  return m ? `${m[2]}#${m[3]}` : url ?? "";
}

// The repo a PR link names: "any-store", or null.
export function prRepo(url) {
  const m = /github\.com\/([^/]+)\/([^/]+)\/pull\/(\d+)/.exec(url ?? "");
  return m ? { owner: m[1], repo: m[2], number: Number(m[3]) } : null;
}

// What to tell the user about since the last look. `prev` is null on the
// first look: that one only sets the baseline (no toasts for what was already
// there when herdr started).
// Returns { asking: newly asking, closed: my collabs that just closed, next }.
export function changes(prev, collabs, me) {
  const next = { asking: new Set(), status: new Map() };
  const view = inbox(collabs, me);
  for (const c of view.asking) next.asking.add(c.link);
  for (const c of collabs) {
    if (c.requester === me || c.assignees.includes(me)) next.status.set(c.link, c.status);
  }
  if (!prev) return { asking: [], closed: [], next };
  const asking = view.asking.filter((c) => !prev.asking.has(c.link));
  const closed = collabs.filter(
    (c) => OPEN.includes(prev.status.get(c.link)) && (c.status === "done" || c.status === "canceled"),
  );
  return { asking, closed, next };
}

// "any://o/<space>/<id>" → { space, id }, or null.
export function parseLink(link) {
  const m = /^any:\/\/o\/([^/]+)\/([^/#?]+)$/.exec(link ?? "");
  return m ? { space: m[1], id: m[2] } : null;
}

// Closing collab i of a pane's picker, which shows `at`: the links left and
// the one shown now. Another collab closing keeps the shown one; the shown
// one closing shows its right neighbor (the left one when it was last).
// `moved`: the shown collab changed.
export function closeTab(links, at, i) {
  const rest = links.filter((_, k) => k !== i);
  if (i !== at) return { links: rest, at: i < at ? at - 1 : at, moved: false };
  return { links: rest, at: Math.min(i, rest.length - 1), moved: true };
}

// The collabs closed in each tab's collab pane (tab id → links), so the
// agents of that tab don't bring them back: `closed` adds `link` to the
// tab's list, false takes it out. The newest 50 per tab are kept.
export const CLOSED_PER_TAB = 50;
export function markClosed(all, tab, link, closed) {
  const out = { ...(all ?? {}) };
  const list = (out[tab] ?? []).filter((l) => l !== link);
  if (closed) list.push(link);
  if (list.length) out[tab] = list.slice(-CLOSED_PER_TAB);
  else delete out[tab];
  return out;
}

// The property patch for a user's close or reopen decision, as any-agents
// writes it (`closeCollab`, `collab reopen`). Keys are the space's
// property ids; values the server's shapes.
export function decisionPatch(sp, c, action, now = new Date()) {
  const p = sp.props;
  if (action === "reopen") {
    return {
      [p.status]: [c.assignees.length ? "in_progress" : "request"],
      [p.resolvedAt]: null,
      [p.agreed]: null,
    };
  }
  const iso = now.toISOString().replace(/\.\d{3}Z$/, "Z");
  return { [p.status]: [action === "cancel" ? "canceled" : "done"], [p.resolvedAt]: { $date: iso } };
}

// The chat line posted before the patch, in the user's own words.
export const decisionText = (action, words) =>
  `${{ done: "Closed", cancel: "Canceled", reopen: "Reopened" }[action]}: ${words.trim()}`;

// Chat records in thread order (oldest first): `_ver.id` is the order.
export function thread(records) {
  return [...records].sort((a, b) => {
    const x = a?._ver?.id ?? "";
    const y = b?._ver?.id ?? "";
    return x < y ? -1 : x > y ? 1 : 0;
  });
}

// A message's reactions, [{ emoji, by }] with by the reactors' identities,
// the emoji first reacted with first. Agents react with their session's
// animal as a read receipt that moves to the newest message they read; the
// emoji it left behind has no reactor and is left out.
export function reactionsOf(m) {
  const out = [];
  for (const [emoji, who] of Object.entries(m?.reactions ?? {})) {
    const by = Object.keys(who ?? {}).sort();
    if (!by.length) continue;
    const at = Math.min(...by.map((id) => when(who[id]) ?? Infinity));
    out.push({ emoji, by, at });
  }
  out.sort((a, b) => (a.at === b.at ? (a.emoji < b.emoji ? -1 : 1) : a.at < b.at ? -1 : 1));
  return out.map(({ emoji, by }) => ({ emoji, by }));
}

// An agent's label, "Claude 🐪 (Alex)", as { who: "Alex", via: "Claude 🐪" };
// a label of another shape is all who.
export function agentLabel(name) {
  const m = /^([^()]+?)\s*\(([^()]+)\)\s*$/.exec(name ?? "");
  return m ? { who: m[2].trim(), via: m[1].trim() } : { who: name ?? "", via: "" };
}

// "Seen by 🐪 Sam · 🐱 Alex" for reactionsOf's list.
export const seenBy = (reactions, name) => "Seen by " + reactions.map((r) => `${r.emoji} ${r.by.map(name).join(", ")}`).join(" · ");

// A message body taller than this folds: at least FOLD_MIN px, more in a tall
// chat. A viewport of 0 (not laid out yet) leaves FOLD_MIN.
export const FOLD_MIN = 320;
export const FOLD_SHARE = 0.6;
export const isLong = (height, viewport) => height > Math.max(FOLD_MIN, FOLD_SHARE * (viewport || 0));

// Fenced code blocks of at least CODE_LONG lines show CODE_KEEP of them and a
// link that opens the rest. Only fences at column 0 count: one indented
// under a list item or a quote is left alone, since the link line would
// break out of it. Unclosed fences are left alone too.
export const CODE_LONG = 16;
export const CODE_KEEP = 8;
export function foldCode(text, id, open) {
  const src = (text ?? "").split("\n");
  const out = [];
  let k = 0;
  let changed = false;
  for (let i = 0; i < src.length; i++) {
    const f = /^(`{3,}|~{3,})(.*)$/.exec(src[i]);
    if (!f || (f[1][0] === "`" && f[2].includes("`"))) {
      out.push(src[i]);
      continue;
    }
    const close = new RegExp(`^${f[1][0] === "`" ? "`" : "~"}{${f[1].length},}\\s*$`);
    let j = i + 1;
    while (j < src.length && !close.test(src[j])) j++;
    if (j >= src.length) {
      out.push(...src.slice(i));
      break;
    }
    const body = src.slice(i + 1, j);
    if (body.length < CODE_LONG) {
      out.push(...src.slice(i, j + 1));
    } else {
      const key = `${id}/${k++}`;
      changed = true;
      if (open?.has(key)) out.push(...src.slice(i, j + 1), `[▴ Show less](collab-fold:${key})`, "");
      else out.push(src[i], ...body.slice(0, CODE_KEEP), src[j], `[▸ Show ${body.length - CODE_KEEP} more lines](collab-fold:${key})`, "");
    }
    i = j;
  }
  return changed ? out.join("\n") : text;
}

// The chat list's padding and gap, the pinned header's height, and where
// its text starts in it: the pin works out where each message starts from
// these and the measured heights.
export const CHAT_PAD = 8;
export const CHAT_GAP = 10;
export const PIN_H = 26;
export const PIN_TOP = 4;

// Which message's header to pin over the chat, scrolled `offset` down, and
// how far up the next message has pushed it (y <= 0). A header hands over to
// the bar when it reaches PIN_TOP from the chat's top, where the bar's text
// sits, so the text does not move; the next header pushes the bar out as it
// comes up to that line. Null before the first hand-over, or when a height
// above is unknown.
export function pinFor(heights, offset) {
  let top = CHAT_PAD;
  for (let i = 0; i < heights.length; i++) {
    const h = heights[i];
    if (h === undefined) return null;
    const next = top + h + CHAT_GAP;
    if (offset < next - PIN_TOP) {
      if (offset <= top - PIN_TOP) return null;
      const y = Math.min(0, next - PIN_TOP - offset - PIN_H);
      return y <= -PIN_H ? null : { index: i, y };
    }
    top = next;
  }
  return null;
}

// Where message i starts in the chat, from the heights above it; null when
// one of them is unknown.
export function topOf(heights, i) {
  let top = CHAT_PAD;
  for (let k = 0; k < i; k++) {
    if (heights[k] === undefined) return null;
    top += heights[k] + CHAT_GAP;
  }
  return top;
}

// A plain scroll area only scrolls to a child, by the smallest scroll that
// shows it: one below meets the view's bottom edge, one above its top edge.
// So to scroll to `to` (from `current`, a `viewport` tall view of `content`)
// a zero-height child goes where that scroll lands it: a view's height below
// `to` when going down, at `to` going up. Clamped to the content, so it never
// makes the area taller; null when the chat is there already.
export function anchorFor(to, current, viewport, content) {
  const y = Math.min(Math.max(0, to), Math.max(0, content - viewport));
  if (Math.abs(y - current) < 1) return null;
  return y > current ? y + viewport : y;
}

// The theme colors a message's left bar takes, one per account: the
// terminal palette's colors and then their bright variants, never grey.
export const AUTHOR_HUES = ["ansi4", "ansi2", "ansi5", "ansi3", "ansi6", "ansi1", "ansi12", "ansi10", "ansi13", "ansi11", "ansi14", "ansi9"];

// An account's own place in a palette of n hues, the same in every chat:
// FNV-1a of its id.
export function hueOf(id, n) {
  let h = 0x811c9dc5;
  for (let i = 0; i < (id ?? "").length; i++) h = Math.imul(h ^ id.charCodeAt(i), 0x01000193);
  return (h >>> 0) % n;
}

// Whether two #rrggbb colors look alike (RGB distance under 60); false
// for anything else.
export function closeColors(a, b) {
  const rgb = (c) => (/^#[0-9a-f]{6}$/i.test(c ?? "") ? [1, 3, 5].map((i) => parseInt(c.slice(i, i + 2), 16)) : null);
  const x = rgb(a);
  const y = rgb(b);
  return Boolean(x && y) && Math.hypot(x[0] - y[0], x[1] - y[1], x[2] - y[2]) < 60;
}

// The AUTHOR_HUES a theme `t` can give other accounts: those that look
// like neither its accent (the user's own) nor a hue kept before them, since
// some themes repeat the normal colors as the bright ones.
export function authorPalette(t) {
  const kept = [];
  for (const k of AUTHOR_HUES) {
    if (!/^#[0-9a-f]{6}$/i.test(t[k] ?? "") || closeColors(t[k], t.accent)) continue;
    if (kept.some((j) => closeColors(t[j], t[k]))) continue;
    kept.push(k);
  }
  return kept.length ? kept : AUTHOR_HUES;
}

// Account id → theme color key for a chat. `me`, the user's account (their
// agents' messages too), is always "accent". Every other account takes its
// own hue in `palette` unless an account that wrote earlier in the chat holds
// it; then it takes the next free one, so accounts never share a color while
// the palette lasts, and earlier ones never change. An agent's messages are
// its member's account.
export function authorColors(msgs, me, palette = AUTHOR_HUES) {
  const out = new Map();
  const taken = new Set();
  const n = palette.length;
  for (const m of msgs) {
    const id = m.creator ?? "";
    if (out.has(id)) continue;
    if (me && id === me) {
      out.set(id, "accent");
      continue;
    }
    let hue = hueOf(id, n);
    for (let k = 0; k < n && taken.has(hue); k++) hue = (hue + 1) % n;
    taken.add(hue);
    out.set(id, palette[hue]);
  }
  return out;
}

// "3m", "2h", "5d" since `ms`.
export function ago(ms, now) {
  if (!ms) return "";
  const min = Math.max(0, Math.round((now - ms) / 60000));
  if (min < 60) return `${min}m`;
  const h = Math.round(min / 60);
  if (h < 48) return `${h}h`;
  return `${Math.round(h / 24)}d`;
}

// Your turn: an in-progress collab of mine whose newest message someone
// else wrote at least TURN_MS ago, and nobody on my side answered (my agents
// sign as me). The sidebar marks it in place; the order stays, since a
// pause may be on purpose.
export const TURN_MS = 30 * 60 * 1000;

// The newest of a chat query's records: its author and time, or null.
export function lastMessage(records) {
  let last = null;
  for (const m of records ?? []) {
    const at = when(m?.createdAt) ?? 0;
    if (m?.creator && (!last || at > last.at)) last = { creator: m.creator, at };
  }
  return last;
}

// Since when the collab has waited on me (that message's time), or 0.
export function turnSince(c, last, me, now) {
  if (c?.status !== "in_progress" || !last?.at || !me || last.creator === me) return 0;
  return now - last.at >= TURN_MS ? last.at : 0;
}

// When the next of `lasts` becomes my turn, or null: a render then.
export function nextTurn(lasts, me, now) {
  let next = null;
  for (const l of lasts) {
    if (!l?.at || l.creator === me) continue;
    const at = l.at + TURN_MS;
    if (at > now && (next === null || at < next)) next = at;
  }
  return next;
}

// "git@github.com:anyproto/any-store.git" or "https://…/any-store" → "any-store"
export function repoNameFromUrl(url) {
  const m = /([^/:]+?)(?:\.git)?\/?$/.exec((url ?? "").trim());
  return m ? m[1] : "";
}

// A tab name from a collab title: the subject without a "Kind: " prefix, cut short.
export function shortTitle(name, max = 32) {
  const s = (name ?? "").replace(/^[\w.-]{1,24}:\s+/, "").trim() || (name ?? "").trim();
  return s.length > max ? s.slice(0, max - 1).trimEnd() + "…" : s;
}

// The first message a joining agent gets. Short: the any-agents hooks and
// skill already tell every session how collabs work and what needs its user.
export const joinMessage = (c) => `Join collab ${c.link}`;

// The running agents the Join dialog offers (the tools any-agents knows,
// by what they report to herdr), those in `tab` (the one under the dialog)
// first, then the others, most recently active first.
// agents: herdr's agents(); panes: herdr's panes() (for their folders).
const JOIN_APPS = { "claude-code": "Claude", codex: "Codex", antigravity: "Antigravity" };
export function runningJoiners(agents, panes, tab) {
  const out = [];
  for (const a of agents ?? []) {
    const label = JOIN_APPS[a?.app];
    if (!label || !a.address) continue;
    out.push({
      address: a.address,
      pane: a.pane,
      label,
      place: [a.space_name, a.tab_name].filter(Boolean).join(" / "),
      folder: (panes ?? []).find((p) => p.pane === a.pane)?.cwd ?? "",
      here: sameTab(a.tab, tab),
      status: a.status ?? "",
      seq: a.seq ?? 0,
    });
  }
  return out.sort((x, y) => Number(y.here) - Number(x.here) || y.seq - x.seq);
}

// A folder name for a collab without a repo.
export function scratchName(c) {
  const base = shortTitle(c.name, 40)
    .toLowerCase()
    .replace(/[^a-z0-9]+/g, "-")
    .replace(/^-+|-+$/g, "");
  return `${base || "collab"}-${c.id.slice(-6)}`;
}

// "~/…" for paths under home.
export const tilde = (path, home) => (home && path?.startsWith(home + "/") ? "~" + path.slice(home.length) : path ?? "");

// A tab id without its machine. herdr names another machine's tab
// "<machine>/<id>", while a pane's props keep the id the way the screen
// that made the pane saw it, so one tab arrives in both forms.
export const bareTab = (id) => id.slice(id.lastIndexOf("/") + 1);

// Whether two tab ids name the same tab, machine-qualified or not.
export const sameTab = (a, b) => typeof a === "string" && typeof b === "string" && a !== "" && bareTab(a) === bareTab(b);

// A session's terminal the way herdr's panes name it here: a session whose
// host is a connected machine (machines: herdr's machines()) ran there,
// "<machine>/t3"; any other ran on this computer, "t3".
export function sessionTerminal(s, machines) {
  if (!s.terminal) return "";
  const host = (s.host ?? "").split(".")[0].toLowerCase();
  const m = host ? machines.find((x) => x.name?.toLowerCase() === host) : null;
  return m ? `${m.name}/${s.terminal}` : s.terminal;
}

// Which collab panes the open collabs of live agents call for.
// sessions: decoded active sessions; panes: herdr's panes(); open: Set of
// open collab links; machines: herdr's machines(). One session per terminal
// (the newest: an id can be reused); the terminal must be live, still run an
// agent, and sit in the session's folder. Returns [{ tab, pane, terminal, link }].
export function agentLinks(sessions, panes, open, machines = []) {
  const byTerm = new Map();
  for (const s of [...sessions].sort((a, b) => b.modifiedAt - a.modifiedAt)) {
    const t = sessionTerminal(s, machines);
    if (t && s.collabs.length && !byTerm.has(t)) byTerm.set(t, s);
  }
  const inside = (a, b) => a === b || a.startsWith(b + "/");
  const out = [];
  for (const [terminal, s] of byTerm) {
    const p = panes.find((x) => x.terminal === terminal);
    if (!p || !(p.app || p.status || p.program?.agent)) continue;
    if (p.cwd && s.cwd && !inside(p.cwd, s.cwd) && !inside(s.cwd, p.cwd)) continue;
    for (const link of new Set(s.collabs)) if (open.has(link)) out.push({ tab: p.tab, pane: p.pane, terminal, link, sessionId: s.sessionId, remote: terminal.includes("/") });
  }
  return out;
}

// --- attachments ---
// A chat message's files: its `attachments` cards { type: "file", link:
// "any://f/<space>/<file id>" }, in key order, this space's only. Whether
// one belongs to the collab is the collab's file list's to say (GET
// /spaces/<space>/files?objectId=<collab>): a link alone is never followed.
export function attachmentIds(m, space) {
  const atts = m?.attachments;
  if (!atts || typeof atts !== "object") return [];
  const prefix = `any://f/${space}/`;
  const ids = [];
  for (const k of Object.keys(atts).sort()) {
    const link = atts[k]?.link;
    if (typeof link !== "string" || !link.startsWith(prefix)) continue;
    const id = link.slice(prefix.length);
    if (/^[A-Za-z0-9_-]{1,128}$/.test(id) && !ids.includes(id)) ids.push(id);
  }
  return ids;
}

// A message's attachments map from its cards, keyed as any-agents keys
// them: a1…a9, or a01…a32 from ten on (keys sort in the cards' order).
export function attachmentCards(cards) {
  const width = cards.length >= 10 ? 2 : 1;
  return Object.fromEntries(cards.map((c, i) => [`a${String(i + 1).padStart(width, "0")}`, c]));
}

// The preview limits: herdr's image loader takes up to 16 MiB, and text is
// read whole.
export const IMAGE_MAX = 16 * 1024 * 1024;
export const TEXT_MAX = 1024 * 1024;
const IMAGE_MIMES = new Set(["image/png", "image/jpeg", "image/gif", "image/webp", "image/bmp", "image/svg+xml"]);
const TEXT_MIMES = /^(text\/|application\/(json|xml|javascript|x-sh|x-yaml|yaml|toml|x-toml|x-patch|x-diff|sql|graphql|x-ndjson)\b)/;
const TEXT_EXTS = new Set("txt log md markdown json jsonl ndjson yaml yml toml ini cfg conf csv tsv xml html css js mjs cjs ts tsx jsx go rs py rb java kt swift c h cc cpp hpp cs sh bash zsh fish sql graphql proto patch diff env gitignore dockerfile makefile".split(" "));
const ext = (name) => {
  const n = String(name ?? "").toLowerCase();
  const i = n.lastIndexOf(".");
  return i > 0 ? n.slice(i + 1) : n.includes("/") ? "" : n; // "Makefile" → "makefile"
};

// How a file previews in herdr: "image", "markdown" (rendered), "diff"
// (rows like the Changes panel), "code" (herdr's read-only editor), or null
// (no preview: video, PDF, archives, binaries, or over the limit).
export function fileKind(f) {
  const mime = String(f?.mime ?? "").toLowerCase();
  const e = ext(f?.name);
  const size = Number(f?.size) || 0;
  if (IMAGE_MIMES.has(mime) || (!mime && ["png", "jpg", "jpeg", "gif", "webp", "bmp", "svg"].includes(e))) return size <= IMAGE_MAX ? "image" : null;
  const kind =
    mime === "text/markdown" || e === "md" || e === "markdown"
      ? "markdown"
      : e === "patch" || e === "diff" || /^text\/x-(diff|patch)\b/.test(mime) || /^application\/x-(diff|patch)\b/.test(mime)
        ? "diff"
        : TEXT_MIMES.test(mime) || TEXT_EXTS.has(e)
          ? "code"
          : null;
  return kind && size <= TEXT_MAX ? kind : null;
}

// The language herdr's editor highlights a file as (its syntect token or
// extension), as the Files panel picks it, by the file's extension, else
// its mime: "txt" is plain text.
const LANG = { ts: "js", tsx: "js", mts: "js", cts: "js", jsx: "js", mjs: "js", cjs: "js", toml: "yaml", yml: "yaml", jsonc: "json", jsonl: "json", ndjson: "json", svelte: "html", vue: "html", htm: "html", hpp: "cpp", cc: "cpp", bash: "sh", zsh: "sh", fish: "sh", env: "sh", log: "txt", csv: "txt", tsv: "txt", cfg: "txt", conf: "txt", ini: "txt", dockerfile: "sh" };
const MIME_LANG = { "application/json": "json", "application/x-ndjson": "json", "application/xml": "xml", "text/xml": "xml", "text/html": "html", "text/css": "css", "application/javascript": "js", "text/javascript": "js", "application/x-sh": "sh", "text/x-sh": "sh", "application/x-yaml": "yaml", "application/yaml": "yaml", "application/sql": "sql" };
export function editorLanguage(f) {
  const e = ext(f?.name);
  if (LANG[e]) return LANG[e];
  if (e && TEXT_EXTS.has(e)) return e === "text" ? "txt" : e;
  return MIME_LANG[String(f?.mime ?? "").toLowerCase().split(";")[0].trim()] ?? "txt";
}

// A patch as the Changes panel draws it: a row per line, { kind, number,
// text }, kind "@" for a hunk's head, "+" added, "-" removed, " " context,
// "h" anything else (diff --git, index, ---, +++, mode lines, "\ No newline
// at end of file"). A hunk's body is the lines its head counts
// (@@ -a,b +c,d @@), as git reads it: a removed "-- x" line is not a header.
// number: the new side's line for context and added lines, the old side's
// for removed ones. Tabs become spaces (the rows draw text as is).
export function parseDiff(text) {
  const rows = [];
  let oldN = 0;
  let newN = 0;
  let oldLeft = 0;
  let newLeft = 0;
  for (const raw of String(text ?? "").replace(/\n$/, "").split("\n")) {
    const line = raw.replace(/\t/g, "    ").replace(/\r$/, "");
    if (oldLeft > 0 || newLeft > 0) {
      if (line.startsWith("+")) {
        rows.push({ kind: "+", number: newN++, text: line });
        newLeft--;
        continue;
      }
      if (line.startsWith("-")) {
        rows.push({ kind: "-", number: oldN++, text: line });
        oldLeft--;
        continue;
      }
      if (line.startsWith(" ") || line === "") {
        rows.push({ kind: " ", number: newN++, text: line });
        oldN++;
        oldLeft--;
        newLeft--;
        continue;
      }
      if (!line.startsWith("\\")) oldLeft = newLeft = 0; // something else ends the hunk
    }
    const hunk = /^@@ -(\d+)(?:,(\d+))? \+(\d+)(?:,(\d+))? @@/.exec(line);
    if (hunk) {
      oldN = Number(hunk[1]);
      newN = Number(hunk[3]);
      oldLeft = hunk[2] === undefined ? 1 : Number(hunk[2]);
      newLeft = hunk[4] === undefined ? 1 : Number(hunk[4]);
      rows.push({ kind: "@", text: line });
    } else rows.push({ kind: "h", text: line });
  }
  return rows;
}

// Files the system may run when opened (a Terminal script on macOS, an
// installer, an executable): offered as "Show in Finder", never opened.
const RISKY = new Set("command tool terminal sh bash zsh csh ksh fish app pkg mpkg dmg jar exe msi bat cmd com ps1 psm1 vbs vbe js jse wsf wsh scr hta lnk url webloc inetloc workflow scpt applescript osascript action desktop appimage run bin deb rpm".split(" "));
export const riskyFile = (name) => RISKY.has(ext(name));

// The name a download is saved under: the file's own, made safe for a path
// (its extension kept, for the default app).
export function cacheName(name) {
  const n = String(name ?? "").replace(/[\/\\:\0]/g, "_").replace(/^\.+/, "_").trim();
  return (n || "file").slice(-120);
}

// "512 B", "2.2 KB", "47 KB", "3.1 MB".
export function fileSize(n) {
  const b = Number(n) || 0;
  if (b < 1024) return `${b} B`;
  const units = ["KB", "MB", "GB"];
  let v = b / 1024;
  let u = 0;
  while (v >= 1024 && u < units.length - 1) {
    v /= 1024;
    u++;
  }
  return `${v < 10 ? v.toFixed(1) : Math.round(v)} ${units[u]}`;
}

// A session's animal in a collab (its chat label, "Claude 🦊 (alice)", and
// its read receipt) is kept by any-agents on the session's machine, in
// ~/.any-agents/collab/<collab id>.<session id>.read: { "animal": "🦊", … }.
// The file name's session id is any-agents' fileSafe.
const fileSafe = (s) => String(s ?? "").replace(/[^-_0-9a-zA-Z]/g, "_");
export const receiptPath = (anyAgentsHome, collabId, sessionId) => `${anyAgentsHome}/collab/${collabId}.${fileSafe(sessionId)}.read`;
export function receiptAnimal(text) {
  try {
    const a = JSON.parse(text ?? "")?.animal;
    return typeof a === "string" ? a : "";
  } catch {
    return "";
  }
}

// Resuming a closed agent's session: the tools that can, their command when
// herdr's agent table is unavailable, and the arguments that resume (the
// session is resumable here only when its file is on this computer).
const RESUME = {
  claude: { name: "Claude", bin: "claude", args: (id) => ["--resume", id] },
  codex: { name: "Codex", bin: "codex", args: (id) => ["resume", id] },
  antigravity: { name: "Antigravity", bin: "agy", args: (id) => ["--conversation", id] },
};

export const toolName = (tool) => RESUME[tool]?.name ?? tool;

// Sessions that could be resumed, newest first.
export function resumeCandidates(sessions) {
  return sessions.filter((s) => RESUME[s.tool] && s.sessionId && s.cwd).sort(newestFirst);
}

// The agent's own command (herdr's `run`, else the tool's command) with the
// resume arguments; null for a tool that cannot resume.
export function resumeArgv(tool, run, id) {
  const r = RESUME[tool];
  return r ? [...(run ?? [r.bin]), ...r.args(id)] : null;
}

// ~/.claude/projects/<start folder, every other character a dash>/<id>.jsonl
export const claudeTranscript = (home, cwd, id) => `${home}/.claude/projects/${cwd.replace(/[^A-Za-z0-9]/g, "-")}/${id}.jsonl`;

// The Antigravity CLI keeps each conversation in one file, named by its ID.
export const antigravityConversation = (home, id) => `${home}/.gemini/antigravity-cli/conversations/${id}.db`;

// Codex files a session under the local day it started
// (~/.codex/sessions/YYYY/MM/DD/rollout-…-<id>.jsonl): the start day and the
// days around it cover any time zone.
export function codexDayDirs(home, startedAt) {
  if (!startedAt) return [];
  const pad = (n) => String(n).padStart(2, "0");
  return [-1, 0, 1].map((d) => {
    const t = new Date(startedAt + d * 86400000);
    return `${home}/.codex/sessions/${t.getUTCFullYear()}/${pad(t.getUTCMonth() + 1)}/${pad(t.getUTCDate())}`;
  });
}

// The space on this computer that holds `cwd` (the deepest; never the home
// folder's, which holds everything), or null.
export function spaceFor(spaces, cwd, home) {
  const inside = (a, b) => a === b || a.startsWith(b + "/");
  return (
    spaces
      .filter((s) => !s.machine && s.folder && s.folder !== home && inside(cwd, s.folder))
      .sort((a, b) => b.folder.length - a.folder.length)[0] ?? null
  );
}

// Agents offered by the Join dialog: the installed any-agents tools in
// preferred order, falling back to any installed agent.
export const JOIN_AGENTS = ["claude", "antigravity", "codex"];

export function joinAgents(known) {
  const installed = (known ?? []).filter((a) => a?.installed);
  const preferred = JOIN_AGENTS.map((k) => installed.find((a) => a.key === k)).filter(Boolean);
  return preferred.length ? preferred : installed;
}

export const DEFAULT_CLAUDE_MODELS = [
  { id: "opus", label: "Opus" },
  { id: "sonnet", label: "Sonnet" },
  { id: "haiku", label: "Haiku" },
];

// Models from ~/.claude/cache/model-catalog/*-cc.json (main section first,
// else every listed model).
export function parseClaudeCatalog(data) {
  const models = data?.catalog?.config?.models;
  if (!Array.isArray(models) || !models.length) return [];
  const main = models.filter((m) => m?.id && m.section === "main");
  const picked = main.length ? main : models.filter((m) => m?.id);
  const seen = new Set();
  const out = [];
  for (const m of picked) {
    if (seen.has(m.id)) continue;
    seen.add(m.id);
    out.push({ id: m.id, label: m.name || m.short_name || m.id });
  }
  return out;
}

// Models from `agy models` stdout: "<id>\t<label>" or "<id>  <label>" per line.
export function parseAgyModels(stdout) {
  const out = [];
  const seen = new Set();
  for (const raw of (stdout ?? "").split(/\r?\n/)) {
    const line = raw.trim();
    if (!line) continue;
    const m = /^([a-z0-9][a-z0-9._-]*)(?:\t+|\s{2,})(.+)$/i.exec(line);
    if (!m || seen.has(m[1])) continue;
    seen.add(m[1]);
    out.push({ id: m[1], label: m[2].trim() });
  }
  return out;
}

// Command argv to start an agent, adding `--model <id>` when a model is chosen.
export function agentArgv(run, model) {
  const base = Array.isArray(run) ? [...run] : [];
  const m = (model ?? "").trim();
  return m ? [...base, "--model", m] : base;
}

// Launch `{ argv, task }` for herdr's `tab.new` / `space.new`.
// `agy` rejects positional prompts and requires `-i` (`--prompt-interactive`),
// so antigravity gets the initial message in `argv` instead of `task`.
export function agentLaunch(agentKey, run, { model = "", task = "" } = {}) {
  const argv = agentArgv(run, model);
  if (agentKey === "antigravity" && task) return { argv: [...argv, "-i", task], task: "" };
  return { argv, task };
}

// The request above the chat: how tall it is drawn. `natural` is its
// measured height (null before layout), `split` where the user dragged the
// divider, `space` the height the request, the divider and the chat share
// (0 before layout). With messages it takes its natural height up to the
// split, leaving the chat CHAT_MIN; with none it takes its natural height up
// to all but a line for "No messages yet.".
export const SPLIT_MIN = 48;
export const DIVIDER_H = 7;
const CHAT_MIN = 100;
const EMPTY_CHAT = 36;
export function bodyHeight(natural, split, space, hasMessages) {
  let h = hasMessages ? Math.min(split, natural ?? split) : (natural ?? Infinity);
  if (space) h = Math.min(h, space - DIVIDER_H - (hasMessages ? CHAT_MIN : EMPTY_CHAT));
  if (!Number.isFinite(h)) h = split;
  return Math.max(SPLIT_MIN, Math.round(h));
}
