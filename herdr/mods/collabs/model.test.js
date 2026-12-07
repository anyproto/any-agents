import { test } from "node:test";
import assert from "node:assert/strict";
import { parseState, decodeCollab, decodeSession, inbox, collabMatches, waitingFor, prLabel, prRepo, changes, parseLink, decisionPatch, decisionText, thread, reactionsOf, seenBy, agentLabel } from "./model.js";

const SP = {
  id: "sp1",
  name: "Team Agents",
  type: "T",
  props: { status: "s", requester: "r", assignees: "a", agreed: "g", pr: "p", doneWhen: "d", date: "dt" },
};
const ME = "ME";
const u = (id) => `any://u/${id}`;

function row(id, { status = "request", requester = "X", assignees = [], agreed = [], pr, unread = 0, at = 1 } = {}) {
  return {
    id,
    any: { name: `collab ${id}` },
    modifiedAt: { $date: new Date(at * 1000).toISOString() },
    chat: { unreadCount: unread },
    T: { s: [status], r: [u(requester)], a: assignees.map(u), g: agreed.map(u), ...(pr ? { p: pr } : {}) },
  };
}
const collab = (...a) => decodeCollab(row(...a), SP);

test("parseState keeps collab spaces with the Collab bundle", () => {
  const st = parseState({
    identity: ME,
    private: "priv",
    spaces: {
      priv: { id: "priv", name: "Agents", kind: "private", bundles: { session: { rootId: "S", props: { status: "st" } } } },
      sp1: { id: "sp1", name: "Team Agents", kind: "collab", bundles: { collab: { rootId: "T", props: SP.props } } },
      sp2: { id: "sp2", name: "Old", kind: "collab", bundles: {} },
    },
  });
  assert.equal(st.identity, ME);
  assert.deepEqual(st.session, { coll: "S", props: { status: "st" } });
  assert.deepEqual(st.collabSpaces.map((s) => s.id), ["sp1"]);
  assert.throws(() => parseState({}));
});

test("decodeCollab reads properties under the type", () => {
  const c = collab("c1", { status: "in_progress", requester: "R", assignees: ["A", ME], pr: "https://github.com/o/r/pull/7", unread: 3 });
  assert.equal(c.link, "any://o/sp1/c1");
  assert.equal(c.status, "in_progress");
  assert.equal(c.requester, "R");
  assert.deepEqual(c.assignees, ["A", ME]);
  assert.equal(c.unread, 3);
  assert.equal(c.pr, "https://github.com/o/r/pull/7");
});

test("inbox: nobody took means no assignee and not mine", () => {
  const all = [
    collab("ask", { requester: "R", assignees: [ME], at: 5 }),
    collab("joined", { status: "in_progress", requester: "R", assignees: [ME], unread: 2, at: 4 }),
    collab("mine", { requester: ME, assignees: ["H"], at: 3 }),
    collab("nobody", { requester: "R", at: 2 }),
    collab("toOther", { requester: "R", assignees: ["H"], at: 1.5 }),
    collab("others", { status: "in_progress", requester: "R", assignees: ["H"], at: 1 }),
    collab("mineAlone", { requester: ME, at: 0.5 }),
    collab("done", { status: "done", requester: ME }),
  ];
  const v = inbox(all, ME);
  assert.deepEqual(v.asking.map((c) => c.id), ["ask"]);
  assert.deepEqual(v.yours.map((c) => c.id), ["joined", "mine", "mineAlone"]);
  assert.deepEqual(v.open.map((c) => c.id), ["nobody"]);
  assert.deepEqual(v.others.map((c) => c.id), ["toOther", "others"]);
  assert.deepEqual(v.closed.map((c) => c.id), ["done"]);
  assert.equal(v.unread, 1);
});

test("collabMatches: every word, in the title, the space or a person", () => {
  const names = { R: "Alex", H: "Sam" };
  const name = (id) => names[id] ?? id;
  const c = { ...collab("c", { status: "in_progress", requester: "R", assignees: ["H"] }), name: "Review: Wasmtime 51", spaceName: "Team Agents" };
  assert.equal(collabMatches(c, "", name), true);
  assert.equal(collabMatches(c, "  ", name), true);
  assert.equal(collabMatches(c, "wasm", name), true);
  assert.equal(collabMatches(c, "WASM alex", name), true);
  assert.equal(collabMatches(c, "sam team", name), true);
  assert.equal(collabMatches(c, "in progress", name), true);
  assert.equal(collabMatches(c, "wasm bob", name), false);
});

test("waitingFor lists parties that have not agreed", () => {
  assert.deepEqual(waitingFor(collab("c", { requester: "R", assignees: ["A", "B"] })), []);
  assert.deepEqual(waitingFor(collab("c", { requester: "R", assignees: ["A", "B"], agreed: ["A"] })), ["R", "B"]);
});

test("PR links", () => {
  assert.equal(prLabel("https://github.com/anyproto/any-store/pull/300"), "any-store#300");
  assert.deepEqual(prRepo("https://github.com/anyproto/any-store/pull/300"), { owner: "anyproto", repo: "any-store", number: 300 });
  assert.equal(prRepo("not a pr"), null);
});

test("changes: baseline first, then new requests and closes", () => {
  const before = [collab("a", { requester: "R", assignees: [ME] }), collab("m", { status: "in_progress", requester: ME })];
  const first = changes(null, before, ME);
  assert.deepEqual([first.asking, first.closed], [[], []]);
  const after = [...before, collab("b", { requester: "R", assignees: [ME] })];
  after[1] = collab("m", { status: "done", requester: ME });
  const second = changes(first.next, after, ME);
  assert.deepEqual(second.asking.map((c) => c.id), ["b"]);
  assert.deepEqual(second.closed.map((c) => c.id), ["m"]);
});

test("decodeSession reads collabs as an array or as text", () => {
  const session = { coll: "S", props: { status: "st", terminal: "t", collabs: "c", host: "h" } };
  const a = decodeSession({ id: "s1", S: { st: ["active"], t: "t3", c: ["any://o/sp1/c1"], h: "Mac.local" } }, session);
  assert.equal(a.terminal, "t3");
  assert.deepEqual(a.collabs, ["any://o/sp1/c1"]);
  const b = decodeSession({ id: "s2", S: { c: "any://o/sp1/c1\nany://o/sp1/c2" } }, session);
  assert.deepEqual(b.collabs, ["any://o/sp1/c1", "any://o/sp1/c2"]);
  const c = decodeSession({ id: "s3", S: {} }, { coll: "S", props: { status: "st" } });
  assert.deepEqual([c.terminal, c.collabs], ["", []]);
});

test("decodeSession keeps herdr's terminals only", () => {
  const session = { coll: "S", props: { terminal: "t" } };
  const term = (t) => decodeSession({ id: "s", S: { t } }, session).terminal;
  assert.equal(term("herdr:t3"), "t3");
  assert.equal(term("t3"), "t3"); // written before any-agents named the app
  assert.equal(term("tmux:%5"), "");
  assert.equal(term("wezterm:12"), "");
  assert.equal(term(undefined), "");
});

test("parseLink", () => {
  assert.deepEqual(parseLink("any://o/sp1/c1"), { space: "sp1", id: "c1" });
  assert.equal(parseLink("any://c1"), null);
});

test("decision patches mirror any-agents", () => {
  const sp = { props: { status: "s", resolvedAt: "ra", agreed: "g" } };
  const now = new Date("2026-12-04T10:00:00.123Z");
  assert.deepEqual(decisionPatch(sp, collab("c"), "done", now), { s: ["done"], ra: { $date: "2026-12-04T10:00:00Z" } });
  assert.deepEqual(decisionPatch(sp, collab("c"), "cancel", now), { s: ["canceled"], ra: { $date: "2026-12-04T10:00:00Z" } });
  assert.deepEqual(decisionPatch(sp, collab("c", { assignees: ["A"] }), "reopen"), { s: ["in_progress"], ra: null, g: null });
  assert.deepEqual(decisionPatch(sp, collab("c"), "reopen"), { s: ["request"], ra: null, g: null });
  assert.equal(decisionText("done", " looks good "), "Closed: looks good");
});

test("thread orders by _ver.id", () => {
  const t = thread([{ id: "b", _ver: { id: "!!5k" } }, { id: "a", _ver: { id: "!!4b" } }, { id: "c", _ver: { id: "!#*#" } }]);
  assert.deepEqual(t.map((m) => m.id), ["a", "b", "c"]);
});

test("join helpers", async () => {
  const { repoNameFromUrl, shortTitle, joinMessage, scratchName, tilde } = await import("./model.js");
  assert.equal(repoNameFromUrl("git@github.com:anyproto/any-store.git"), "any-store");
  assert.equal(repoNameFromUrl("https://github.com/anyproto/any-sync/"), "any-sync");
  assert.equal(shortTitle("Review: account deletion fixes in the coordinator and the SDK"), "account deletion fixes in the c…");
  assert.equal(shortTitle("any-store: group-wise sort"), "group-wise sort");
  const c = collab("bafyabcdef123456", { requester: "R" });
  assert.equal(joinMessage(c), "Join collab any://o/sp1/bafyabcdef123456");
  assert.equal(scratchName(c), "collab-bafyabcdef123456-123456");
  assert.equal(tilde("/Users/r/a", "/Users/r"), "~/a");
});

test("agentLinks maps live agents' collabs to their tabs", async () => {
  const { agentLinks } = await import("./model.js");
  const s = (terminal, collabs, cwd, at) => ({ terminal, collabs, cwd, modifiedAt: at });
  const panes = [
    { pane: "p1", terminal: "t1", tab: "A", app: "claude-code", cwd: "/r/x" },
    { pane: "p2", terminal: "t2", tab: "B", app: null, status: null, cwd: "/r/y" }, // a shell now
    { pane: "p3", terminal: "t3", tab: "C", app: "codex", cwd: "/r/z/sub" },
    { pane: "m1", terminal: null, tab: "A", mod: "collabs" },
  ];
  const open = new Set(["L1", "L2"]);
  const got = agentLinks(
    [s("t1", ["L1", "L9"], "/r/x", 2), s("t1", ["L2"], "/r/x", 1), s("t2", ["L1"], "/r/y", 3), s("t3", ["L2"], "/r/z", 4), s("t4", ["L1"], "/r", 5), s("", ["L1"], "/r", 6)],
    panes,
    open,
  );
  assert.deepEqual(got, [
    { tab: "C", pane: "p3", terminal: "t3", link: "L2" },
    { tab: "A", pane: "p1", terminal: "t1", link: "L1" },
  ]);
  // a folder mismatch drops the pair (a reused id in another folder)
  assert.deepEqual(agentLinks([s("t1", ["L1"], "/elsewhere", 1)], panes, open), []);
});

test("resume: candidates, commands and where each tool keeps its sessions", async () => {
  const { resumeCandidates, resumeArgv, claudeTranscript, codexDayDirs, toolName } = await import("./model.js");
  const s = (id, tool, at, extra = {}) => ({ id, tool, sessionId: `sid-${id}`, cwd: "/r/x", modifiedAt: at, ...extra });
  const got = resumeCandidates([s("a", "claude", 1), s("b", "codex", 3), s("c", "gemini", 4), s("d", "claude", 2, { cwd: "" }), s("e", "claude", 5, { sessionId: "" })]);
  assert.deepEqual(got.map((x) => x.id), ["b", "a"]);

  assert.deepEqual(resumeArgv("claude", ["claude"], "S"), ["claude", "--resume", "S"]);
  assert.deepEqual(resumeArgv("codex", ["codex", "--yolo"], "S"), ["codex", "--yolo", "resume", "S"]);
  assert.equal(resumeArgv("gemini", ["gemini"], "S"), null);

  // Claude: one folder per start folder, every other character a dash.
  assert.equal(
    claudeTranscript("/Users/r", "/Users/r/code/web-app/.claude/worktrees/search", "S"),
    "/Users/r/.claude/projects/-Users-r-code-web-app--claude-worktrees-search/S.jsonl",
  );
  // Codex: a folder per local day, so the start day and the days around it.
  assert.deepEqual(codexDayDirs("/h", Date.parse("2026-11-26T00:30:00Z")), [
    "/h/.codex/sessions/2026/11/25",
    "/h/.codex/sessions/2026/11/26",
    "/h/.codex/sessions/2026/11/27",
  ]);
  assert.deepEqual(codexDayDirs("/h", null), []);
  assert.equal(toolName("codex"), "Codex");
  assert.equal(toolName("claude"), "Claude");
});

test("decodeSession reads the start time", () => {
  const sess = { coll: "S", props: { startedAt: "st", sessionId: "id" } };
  const r = decodeSession({ id: "x", S: { st: { $date: "2026-11-26T09:51:15Z" }, id: "abc" } }, sess);
  assert.equal(r.startedAt, Date.parse("2026-11-26T09:51:15Z"));
  assert.equal(r.sessionId, "abc");
});

test("spaceFor picks the deepest local space holding the folder", async () => {
  const { spaceFor } = await import("./model.js");
  const sp = (id, folder, machine = null) => ({ id, folder, machine });
  const all = [sp("home", "/h"), sp("repo", "/h/code/app"), sp("code", "/h/code"), sp("remote", "/h/code/app/x", "box"), sp("empty", "")];
  assert.equal(spaceFor(all, "/h/code/app/x", "/h")?.id, "repo");
  assert.equal(spaceFor(all, "/h/code/other", "/h")?.id, "code");
  assert.equal(spaceFor(all, "/h/notes", "/h"), null); // not the home folder's space
  assert.equal(spaceFor(all, "/h/code/application", "/h")?.id, "code");
});

test("reactionsOf: every emoji someone reacted with, the first one first", () => {
  const at = (t) => ({ $date: `2026-12-07T15:0${t}:00.000Z` });
  const m = {
    reactions: {
      "🐱": { A: at(4) },
      "🐪": { B: at(2), C: at(5) },
      "🦊": {}, // a receipt that moved on to a newer message
      "👍": { A: true }, // no time: last
    },
  };
  assert.deepEqual(reactionsOf(m), [
    { emoji: "🐪", by: ["B", "C"] },
    { emoji: "🐱", by: ["A"] },
    { emoji: "👍", by: ["A"] },
  ]);
  assert.deepEqual(reactionsOf({}), []);
  assert.deepEqual(reactionsOf({ reactions: null }), []);
  const names = { A: "Alex", B: "Sam" };
  assert.equal(seenBy(reactionsOf(m), (id) => names[id] ?? id), "Seen by 🐪 Sam, C · 🐱 Alex · 👍 Alex");
});

test("agentLabel: the member first, the agent after via", () => {
  assert.deepEqual(agentLabel("Claude 🐪 (Alex)"), { who: "Alex", via: "Claude 🐪" });
  assert.deepEqual(agentLabel("Antigravity 🐱 (Sam Lee)"), { who: "Sam Lee", via: "Antigravity 🐱" });
  assert.deepEqual(agentLabel("Codex (a (b) c)"), { who: "Codex (a (b) c)", via: "" });
  assert.deepEqual(agentLabel("Some bot"), { who: "Some bot", via: "" });
  assert.deepEqual(agentLabel(undefined), { who: "", via: "" });
});

test("joinAgents prefers installed claude, antigravity, codex and falls back", async () => {
  const { joinAgents } = await import("./model.js");
  const known = [
    { key: "pi", installed: true },
    { key: "antigravity", installed: true },
    { key: "codex", installed: false },
    { key: "claude", installed: true },
  ];
  assert.deepEqual(joinAgents(known).map((a) => a.key), ["claude", "antigravity"]);
  assert.deepEqual(joinAgents([{ key: "pi", installed: true }, { key: "claude", installed: false }]).map((a) => a.key), ["pi"]);
  assert.deepEqual(joinAgents([]), []);
});

test("parseClaudeCatalog, parseAgyModels, agentArgv, and agentLaunch", async () => {
  const { parseClaudeCatalog, parseAgyModels, agentArgv, agentLaunch } = await import("./model.js");
  assert.deepEqual(
    parseClaudeCatalog({
      catalog: {
        config: {
          models: [
            { id: "claude-opus-5-5", name: "Opus 5.5", section: "main" },
            { id: "claude-fable-5-2", name: "Fable 5.2", section: "main" },
            { id: "claude-opus-4-6", name: "Opus 4.6", section: "overflow" },
          ],
        },
      },
    }),
    [
      { id: "claude-opus-5-5", label: "Opus 5.5" },
      { id: "claude-fable-5-2", label: "Fable 5.2" },
    ],
  );
  assert.deepEqual(parseClaudeCatalog(null), []);

  assert.deepEqual(
    parseAgyModels(
      "Fetching available models...\n" +
        "gemini-4-neon-high\tGemini 4 Neon (High)\n" +
        "claude-opus-5-5-high   Claude Opus 5.5 (High)\n" +
        "gemini-4-neon-high\tDuplicate\n",
    ),
    [
      { id: "gemini-4-neon-high", label: "Gemini 4 Neon (High)" },
      { id: "claude-opus-5-5-high", label: "Claude Opus 5.5 (High)" },
    ],
  );
  assert.deepEqual(parseAgyModels(""), []);

  assert.deepEqual(agentArgv(["agy"], ""), ["agy"]);
  assert.deepEqual(agentArgv(["agy"], "gemini-4-neon-high"), ["agy", "--model", "gemini-4-neon-high"]);
  assert.deepEqual(agentArgv(["claude"], "claude-opus-5-5"), ["claude", "--model", "claude-opus-5-5"]);

  assert.deepEqual(agentLaunch("antigravity", ["agy"], { model: "gemini-4-neon-high", task: "Join collab L" }), {
    argv: ["agy", "--model", "gemini-4-neon-high", "-i", "Join collab L"],
    task: "",
  });
  assert.deepEqual(agentLaunch("antigravity", ["agy"], { task: "Join collab L" }), {
    argv: ["agy", "-i", "Join collab L"],
    task: "",
  });
  assert.deepEqual(agentLaunch("claude", ["claude"], { model: "claude-opus-5-5", task: "Join collab L" }), {
    argv: ["claude", "--model", "claude-opus-5-5"],
    task: "Join collab L",
  });
});
