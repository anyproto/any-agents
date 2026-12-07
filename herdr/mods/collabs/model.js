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
// - closed: done or canceled ones.
// The sidebar shows the first three; the All collabs dialog, all five.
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
  return { ...v, unread: v.yours.filter((c) => c.unread > 0).length };
}

// The All collabs filter: every word of `query` appears, case ignored, in
// the title, the space, the status or the name of the requester or an
// assignee. An empty query matches everything.
export function collabMatches(c, query, name = (id) => id ?? "") {
  const words = query.toLowerCase().split(/\s+/).filter(Boolean);
  if (!words.length) return true;
  const hay = [c.name, c.spaceName, c.status?.replace("_", " "), name(c.requester), ...c.assignees.map(name)].join(" ").toLowerCase();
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

// "3m", "2h", "5d" since `ms`.
export function ago(ms, now) {
  if (!ms) return "";
  const min = Math.max(0, Math.round((now - ms) / 60000));
  if (min < 60) return `${min}m`;
  const h = Math.round(min / 60);
  if (h < 48) return `${h}h`;
  return `${Math.round(h / 24)}d`;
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

// Which collab panes the open collabs of live agents call for.
// sessions: decoded active sessions; panes: herdr's panes(); open: Set of
// open collab links. One session per terminal (the newest: an id can be
// reused); the terminal must be live here, still run an agent, and sit in
// the session's folder. Returns [{ tab, pane, terminal, link }].
export function agentLinks(sessions, panes, open) {
  const byTerm = new Map();
  for (const s of [...sessions].sort((a, b) => b.modifiedAt - a.modifiedAt)) {
    if (s.terminal && s.collabs.length && !byTerm.has(s.terminal)) byTerm.set(s.terminal, s);
  }
  const inside = (a, b) => a === b || a.startsWith(b + "/");
  const out = [];
  for (const [terminal, s] of byTerm) {
    const p = panes.find((x) => x.terminal === terminal);
    if (!p || !(p.app || p.status || p.program?.agent)) continue;
    if (p.cwd && s.cwd && !inside(p.cwd, s.cwd) && !inside(s.cwd, p.cwd)) continue;
    for (const link of new Set(s.collabs)) if (open.has(link)) out.push({ tab: p.tab, pane: p.pane, terminal, link });
  }
  return out;
}

// Resuming a closed agent's session: the tools that can, the command that
// does it, and where each keeps the session it resumes (the session is
// resumable here only when that file is on this computer).
const RESUME = {
  claude: { name: "Claude", args: (id) => ["--resume", id] },
  codex: { name: "Codex", args: (id) => ["resume", id] },
};

export const toolName = (tool) => RESUME[tool]?.name ?? tool;

// Sessions that could be resumed, newest first.
export function resumeCandidates(sessions) {
  return sessions.filter((s) => RESUME[s.tool] && s.sessionId && s.cwd).sort(newestFirst);
}

// The agent's own command (herdr's `run`) with the resume arguments; null
// for a tool that cannot resume.
export function resumeArgv(tool, run, id) {
  const r = RESUME[tool];
  return r ? [...run, ...r.args(id)] : null;
}

// ~/.claude/projects/<start folder, every other character a dash>/<id>.jsonl
export const claudeTranscript = (home, cwd, id) => `${home}/.claude/projects/${cwd.replace(/[^A-Za-z0-9]/g, "-")}/${id}.jsonl`;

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
