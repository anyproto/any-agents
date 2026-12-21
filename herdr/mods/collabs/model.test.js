import { test } from "node:test";
import assert from "node:assert/strict";
import { parseState, decodeCollab, decodeSession, inbox, collabMatches, waitingFor, prLabel, prRepo, changes, parseLink, decisionPatch, decisionText, thread, reactionsOf, seenBy, agentLabel, isLong, foldCode, pinFor, CHAT_PAD, CHAT_GAP, PIN_H, PIN_TOP, authorColors, hueOf, AUTHOR_HUES, closeColors, authorPalette, bodyHeight, SPLIT_MIN, topOf, anchorFor, closeTab, markClosed, CLOSED_PER_TAB, runningJoiners, receiptPath, receiptAnimal, attachmentIds, attachmentCards, fileKind, editorLanguage, parseDiff, riskyFile, cacheName, fileSize, IMAGE_MAX, TEXT_MAX, TURN_MS, lastMessage, turnSince, nextTurn } from "./model.js";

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

test("inbox: closed collabs of mine stay listed while unread", () => {
  const all = [
    collab("doneUnread", { status: "done", requester: ME, unread: 3, at: 3 }),
    collab("canceledUnread", { status: "canceled", requester: "R", assignees: [ME], unread: 1, at: 4 }),
    collab("doneRead", { status: "done", requester: ME, unread: 0, at: 5 }),
    collab("othersUnread", { status: "done", requester: "R", assignees: ["H"], unread: 7, at: 6 }),
    collab("openUnread", { status: "in_progress", requester: ME, unread: 2, at: 7 }),
  ];
  const v = inbox(all, ME);
  assert.deepEqual(v.unreadClosed.map((c) => c.id), ["canceledUnread", "doneUnread"]);
  assert.deepEqual(v.closed.map((c) => c.id), ["othersUnread", "doneRead", "canceledUnread", "doneUnread"]);
  assert.equal(v.unread, 1); // the open ones only
});

test("collabMatches: every word, in the title, the space, the PR or a person", () => {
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

  const withPr = { ...c, pr: "https://github.com/anyproto/any-sync/pull/858" };
  assert.equal(collabMatches(withPr, "858", name), true);
  assert.equal(collabMatches(withPr, "#858", name), true);
  assert.equal(collabMatches(withPr, "any-sync#858", name), true);
  assert.equal(collabMatches(withPr, "wasm 858", name), true);
  assert.equal(collabMatches(c, "858", name), false);
  assert.equal(collabMatches(withPr, "#859", name), false);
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
  const s = (terminal, collabs, cwd, at) => ({ terminal, collabs, cwd, modifiedAt: at, sessionId: `S${at}` });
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
    { tab: "C", pane: "p3", terminal: "t3", link: "L2", sessionId: "S4", remote: false },
    { tab: "A", pane: "p1", terminal: "t1", link: "L1", sessionId: "S2", remote: false },
  ]);
  // a folder mismatch drops the pair (a reused id in another folder)
  assert.deepEqual(agentLinks([s("t1", ["L1"], "/elsewhere", 1)], panes, open), []);
});

test("agentLinks finds an agent on another machine by its session's host", async () => {
  const { agentLinks } = await import("./model.js");
  const s = (host, terminal, link) => ({ host, terminal, collabs: [link], cwd: "/r/x", modifiedAt: 1, sessionId: `S-${link}` });
  const panes = [
    { pane: "p1", terminal: "t1", tab: "A", app: "claude-code", cwd: "/r/x" },
    { pane: "box/p9", terminal: "box/t1", tab: "box/B", app: "antigravity", cwd: "/r/x" },
  ];
  const open = new Set(["L1", "L2"]);
  const machines = [{ name: "box", layout: "ready" }];
  assert.deepEqual(agentLinks([s("here", "t1", "L1"), s("Box.lan", "t1", "L2")], panes, open, machines), [
    { tab: "A", pane: "p1", terminal: "t1", link: "L1", sessionId: "S-L1", remote: false },
    { tab: "box/B", pane: "box/p9", terminal: "box/t1", link: "L2", sessionId: "S-L2", remote: true },
  ]);
  // without the machine connected, its session takes no local terminal
  assert.deepEqual(agentLinks([s("box", "t1", "L2")], panes.slice(1), open, []), []);
});

test("bareTab, sameTab and sessionTerminal: one tab or terminal, named from either machine", async () => {
  const { sameTab, bareTab, sessionTerminal } = await import("./model.js");
  assert.equal(bareTab("box/tb1"), "tb1");
  assert.equal(bareTab("tb1"), "tb1");
  assert.equal(sameTab("box/tb1", "tb1"), true);
  assert.equal(sameTab("tb1", "tb1"), true);
  assert.equal(sameTab("box/tb1", "tb2"), false);
  assert.equal(sameTab(undefined, "tb1"), false);
  assert.equal(sameTab("", ""), false);
  const machines = [{ name: "box", layout: "ready" }, { name: null, layout: "loading" }];
  assert.equal(sessionTerminal({ host: "box", terminal: "t3" }, machines), "box/t3");
  assert.equal(sessionTerminal({ host: "here", terminal: "t3" }, machines), "t3");
  assert.equal(sessionTerminal({ host: "", terminal: "t3" }, machines), "t3");
  assert.equal(sessionTerminal({ host: "box", terminal: "" }, machines), "");
});

test("resume: candidates, commands and where each tool keeps its sessions", async () => {
  const { resumeCandidates, resumeArgv, claudeTranscript, antigravityConversation, codexDayDirs, toolName } = await import("./model.js");
  const s = (id, tool, at, extra = {}) => ({ id, tool, sessionId: `sid-${id}`, cwd: "/r/x", modifiedAt: at, ...extra });
  const got = resumeCandidates([s("a", "claude", 1), s("b", "codex", 3), s("c", "gemini", 4), s("d", "claude", 2, { cwd: "" }), s("e", "claude", 5, { sessionId: "" }), s("f", "antigravity", 6)]);
  assert.deepEqual(got.map((x) => x.id), ["f", "b", "a"]);

  assert.deepEqual(resumeArgv("claude", ["claude"], "S"), ["claude", "--resume", "S"]);
  assert.deepEqual(resumeArgv("codex", ["codex", "--yolo"], "S"), ["codex", "--yolo", "resume", "S"]);
  assert.deepEqual(resumeArgv("antigravity", ["agy"], "S"), ["agy", "--conversation", "S"]);
  assert.equal(resumeArgv("gemini", ["gemini"], "S"), null);
  // Without herdr's agent table, each tool's own command.
  assert.deepEqual(resumeArgv("claude", undefined, "S"), ["claude", "--resume", "S"]);
  assert.deepEqual(resumeArgv("antigravity", undefined, "S"), ["agy", "--conversation", "S"]);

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
  // Antigravity: one file per conversation.
  assert.equal(antigravityConversation("/h", "S"), "/h/.gemini/antigravity-cli/conversations/S.db");
  assert.equal(toolName("codex"), "Codex");
  assert.equal(toolName("claude"), "Claude");
  assert.equal(toolName("antigravity"), "Antigravity");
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

test("isLong: taller than 320 px or 0.6 of the chat, whichever is more", () => {
  assert.equal(isLong(330, 0), true);
  assert.equal(isLong(310, 0), false);
  assert.equal(isLong(400, 800), false); // limit 480
  assert.equal(isLong(500, 800), true);
});

const lines = (n, p = "l") => Array.from({ length: n }, (_, i) => `${p}${i + 1}`).join("\n");

test("foldCode: short blocks and plain text come back unchanged", () => {
  const s = "intro\n```js\n" + lines(15) + "\n```\nafter";
  assert.equal(foldCode(s, "m", new Set()), s);
  assert.equal(foldCode("no code", "m", new Set()), "no code");
});

test("foldCode: a long block shows 8 lines and how many more", () => {
  const s = "intro\n```go\n" + lines(20) + "\n```\nafter";
  assert.equal(foldCode(s, "m", new Set()), "intro\n```go\n" + lines(8) + "\n```\n[▸ Show 12 more lines](collab-fold:m/0)\n\nafter");
});

test("foldCode: an opened block shows every line and Show less", () => {
  const s = "```\n" + lines(20) + "\n```";
  assert.equal(foldCode(s, "m", new Set(["m/0"])), s + "\n[▴ Show less](collab-fold:m/0)\n");
});

test("foldCode: keys count folding blocks only; ~~~ and longer closing fences work", () => {
  const s = ["```", lines(20, "a"), "```", "```", "short", "```", "~~~~py", lines(16, "b"), "~~~~~", "end"].join("\n");
  const out = foldCode(s, "m", new Set());
  assert.match(out, /Show 12 more lines\]\(collab-fold:m\/0\)/);
  assert.match(out, /Show 8 more lines\]\(collab-fold:m\/1\)/);
  assert.match(out, /```\nshort\n```/);
  assert.match(out, /~~~~py\nb1\n[\s\S]*b8\n~~~~~\n\[▸/);
  assert.doesNotMatch(out, /b9/);
});

test("foldCode: indented, unclosed and backtick-info fences are left alone", () => {
  for (const s of ["- item\n  ```\n" + lines(20) + "\n  ```", "```\n" + lines(20), "```a`b\n" + lines(20) + "\n```"]) {
    assert.equal(foldCode(s, "m", new Set()), s);
  }
});

test("pinFor: a bar once the header is PIN_TOP from the top, its text where the header was", () => {
  // tops: 8, 518, 568; a header hands over at top - PIN_TOP
  const h = [500, 40, 300];
  assert.equal(PIN_TOP, 4);
  assert.equal(pinFor(h, 0), null);
  assert.equal(pinFor(h, 4), null); // the header is exactly where the bar's text would be
  assert.deepEqual(pinFor(h, 5), { index: 0, y: 0 });
  assert.deepEqual(pinFor(h, 100), { index: 0, y: 0 });
  assert.deepEqual(pinFor(h, 600), { index: 2, y: 0 });
});

test("pinFor: the next header pushes the bar up and takes over where it stands", () => {
  const h = [500, 40, 300];
  assert.deepEqual(pinFor(h, 500), { index: 0, y: 518 - PIN_TOP - 500 - PIN_H });
  assert.deepEqual(pinFor(h, 510), { index: 0, y: 518 - PIN_TOP - 510 - PIN_H });
  assert.equal(pinFor(h, 514), null);
  assert.deepEqual(pinFor(h, 515), { index: 1, y: 0 });
});

test("pinFor: unknown heights give no bar", () => {
  assert.equal(pinFor([], 100), null);
  assert.equal(pinFor([undefined, 300], 400), null);
  assert.deepEqual(pinFor([300, undefined], 100), { index: 0, y: 0 });
  assert.equal(CHAT_PAD, 8);
  assert.equal(CHAT_GAP, 10);
});

test("authorColors: an account keeps its own hue unless one before it in the chat has it", () => {
  assert.equal(AUTHOR_HUES.length, 12);
  assert.equal(hueOf("acct-x", 12), hueOf("acct-x", 12));
  const ids = Array.from({ length: 50 }, (_, i) => "acct" + i);
  const own = (id) => hueOf(id, 12);
  const a = ids[0];
  const b = ids.find((id) => id !== a && own(id) === own(a));
  const c = ids.find((id) => own(id) !== own(a) && own(id) !== (own(a) + 1) % 12);
  const m = (creator, agent) => ({ creator, agent: agent ? { name: agent } : undefined });
  const colors = authorColors([m(c), m(a, "Claude 🐪 (Alex)"), m(a), m(b)]);
  assert.equal(colors.get(c), AUTHOR_HUES[own(c)]);
  assert.equal(colors.get(a), AUTHOR_HUES[own(a)]); // agent and member messages share the account's hue
  assert.equal(colors.get(b), AUTHOR_HUES[(own(a) + 1) % 12]); // the clash moves b on
  assert.equal(colors.size, 3);
  assert.equal(authorColors([m(b)]).get(b), AUTHOR_HUES[own(b)]); // alone, b gets its own back
  const many = Array.from({ length: 14 }, (_, i) => m("u" + i));
  const all = authorColors(many);
  assert.equal(new Set([...all.values()].slice(0, 12)).size, 12);
  assert.equal(all.get("u13"), AUTHOR_HUES[own("u13")]); // past the palette, own hues again
});

test("authorColors: my account, my agents too, is always the accent; others use the palette given", () => {
  const m = (creator, agent) => ({ creator, agent: agent ? { name: agent } : undefined });
  const pal = ["ansi1", "ansi2", "ansi3"];
  const colors = authorColors([m("ME", "Claude 🐪 (Alex)"), m("acct1"), m("ME")], "ME", pal);
  assert.equal(colors.get("ME"), "accent");
  assert.equal(colors.get("acct1"), pal[hueOf("acct1", 3)]);
  assert.equal(colors.size, 2);
});

test("authorPalette: drops hues like the accent and repeats of kept ones", () => {
  // atom-one-dark: bright colors repeat the normal ones; accent close to blue
  const ansi = ["#454c59", "#e06c75", "#98c379", "#e5c07b", "#61afef", "#c678dd", "#56b6c2", "#abb2bf", "#767676", "#e06c75", "#98c379", "#e5c07b", "#61afef", "#c678dd", "#56b6c2", "#abb2bf"];
  const t = { accent: "#5aa9e6", ...Object.fromEntries(ansi.map((c, i) => ["ansi" + i, c])) };
  assert.deepEqual(authorPalette(t), ["ansi2", "ansi5", "ansi3", "ansi1"]); // cyan is too near the accent
  assert.deepEqual(authorPalette({ accent: "#ffffff" }), AUTHOR_HUES); // no usable colors: leave the list as is
});

test("closeColors: near #rrggbb colors are close, others and non-hex are not", () => {
  assert.equal(closeColors("#61afef", "#5aa9e6"), true);
  assert.equal(closeColors("#61afef", "#e06c75"), false);
  assert.equal(closeColors("#61afef", "accent"), false);
});

test("bodyHeight: the request's natural height, up to the divider with messages, nearly all without", () => {
  // with messages: natural up to the split, leaving the chat 100 px (+7 for the divider)
  assert.equal(bodyHeight(120, 240, 800, true), 120);
  assert.equal(bodyHeight(900, 240, 800, true), 240);
  assert.equal(bodyHeight(900, 600, 500, true), 500 - 7 - 100);
  // no messages: natural, up to all but one line for "No messages yet."
  assert.equal(bodyHeight(2000, 240, 800, false), 800 - 7 - 36);
  assert.equal(bodyHeight(120, 240, 800, false), 120);
  // nothing measured yet: the split
  assert.equal(bodyHeight(null, 240, 0, true), 240);
  assert.equal(bodyHeight(null, 240, 0, false), 240);
  assert.equal(bodyHeight(null, 240, 800, false), 800 - 7 - 36);
  // never below the minimum
  assert.equal(bodyHeight(10, 240, 800, true), SPLIT_MIN);
});

test("topOf: where message i starts, from the heights above it", () => {
  assert.equal(topOf([500, 40, 300], 0), 8);
  assert.equal(topOf([500, 40, 300], 2), 8 + 500 + 10 + 40 + 10);
  assert.equal(topOf([500, undefined, 300], 2), null);
});

test("anchorFor: a zero-height child that GPUI's smallest scroll brings to the wanted position", () => {
  // view 600 of 2000 (scrolls up to 1400), now at 100
  assert.equal(anchorFor(700, 100, 600, 2000), 700 + 600); // below: its bottom edge meets the view's
  assert.equal(anchorFor(50, 100, 600, 2000), 50); // above: its top edge meets the view's
  assert.equal(anchorFor(100, 100, 600, 2000), null); // already there
  assert.equal(anchorFor(1900, 100, 600, 2000), 2000); // past the end: the end, never beyond the content
  assert.equal(anchorFor(-20, 100, 600, 2000), 0);
  assert.equal(anchorFor(300, 0, 600, 400), null); // nothing to scroll
});

test("closeTab keeps the shown collab, or shows a neighbor", () => {
  const l = ["a", "b", "c"];
  assert.deepEqual(closeTab(l, 1, 0), { links: ["b", "c"], at: 0, moved: false }); // left of the shown one
  assert.deepEqual(closeTab(l, 1, 2), { links: ["a", "b"], at: 1, moved: false }); // right of it
  assert.deepEqual(closeTab(l, 1, 1), { links: ["a", "c"], at: 1, moved: true }); // the shown one: its right neighbor
  assert.deepEqual(closeTab(l, 2, 2), { links: ["a", "b"], at: 1, moved: true }); // the shown, last one: its left neighbor
});

test("markClosed per tab", () => {
  let all = markClosed(null, "t1", "a", true);
  all = markClosed(all, "t1", "b", true);
  all = markClosed(all, "t2", "a", true);
  assert.deepEqual(all, { t1: ["a", "b"], t2: ["a"] });
  all = markClosed(all, "t1", "a", true); // again: moves to the newest
  assert.deepEqual(all.t1, ["b", "a"]);
  all = markClosed(all, "t2", "a", false); // opened again; the tab's list goes when empty
  assert.deepEqual(all, { t1: ["b", "a"] });
  const before = { t1: ["x"] };
  markClosed(before, "t1", "y", true);
  assert.deepEqual(before, { t1: ["x"] }); // the shared value is not changed in place
  let many = null;
  for (let i = 0; i < CLOSED_PER_TAB + 5; i++) many = markClosed(many, "t", `l${i}`, true);
  assert.equal(many.t.length, CLOSED_PER_TAB);
  assert.equal(many.t[0], "l5");
});

test("lastMessage: the newest record by its time", () => {
  const m = (creator, iso) => ({ creator, createdAt: { $date: iso } });
  assert.equal(lastMessage([]), null);
  assert.equal(lastMessage(undefined), null);
  assert.deepEqual(lastMessage([m("A", "2026-12-11T10:00:00Z"), m("B", "2026-12-11T12:00:00Z"), m("C", "2026-12-11T11:00:00Z")]), {
    creator: "B",
    at: Date.parse("2026-12-11T12:00:00Z"),
  });
  assert.equal(lastMessage([{ createdAt: { $date: "2026-12-11T10:00:00Z" } }]), null); // no author
});

test("turnSince: in progress, someone else wrote last, TURN_MS ago", () => {
  const now = Date.parse("2026-12-11T12:00:00Z");
  const c = { status: "in_progress" };
  const them = (minAgo) => ({ creator: "CH", at: now - minAgo * 60000 });
  assert.equal(TURN_MS, 30 * 60000);
  assert.equal(turnSince(c, them(30), ME, now), now - 30 * 60000);
  assert.equal(turnSince(c, them(29), ME, now), 0); // not yet
  assert.equal(turnSince(c, { creator: ME, at: now - 3600000 }, ME, now), 0); // I (or my agent) wrote last
  assert.equal(turnSince({ status: "request" }, them(60), ME, now), 0);
  assert.equal(turnSince({ status: "done" }, them(60), ME, now), 0);
  assert.equal(turnSince(c, null, ME, now), 0); // no message yet, or not fetched
  assert.equal(turnSince(c, them(60), null, now), 0); // who I am is not known yet
});

test("nextTurn: the soonest time a message of someone else turns 30 minutes old", () => {
  const now = Date.parse("2026-12-11T12:00:00Z");
  const at = (minAgo, creator = "CH") => ({ creator, at: now - minAgo * 60000 });
  assert.equal(nextTurn([], ME, now), null);
  assert.equal(nextTurn([at(40), at(5, ME), null], ME, now), null); // already past, or mine
  assert.equal(nextTurn([at(10), at(20), at(5, ME)].values(), ME, now), now + 10 * 60000);
});

test("runningJoiners: agents any-agents knows, this tab's first, then the most recently active", () => {
  const agents = [
    { address: "t1", pane: "p1", app: "claude-code", space_name: "web", tab_name: "1", tab: "A", status: "idle", seq: 5 },
    { address: "t2", pane: "p2", app: "codex", space_name: "api", tab_name: "2", tab: "B", status: "working", seq: 9 },
    { address: "t3", pane: "p3", app: "pi", tab: "B", seq: 20 }, // not one any-agents knows
    { address: "mac/t4", pane: "p4", app: "claude-code", space_name: "srv", tab_name: "x", tab: "mac/C", status: "done", seq: 30 },
    { address: "t5", pane: "p5", app: "antigravity", tab: "B", seq: 1 },
  ];
  const panes = [{ pane: "p2", cwd: "/w/api" }, { pane: "p1", cwd: "/w/web" }];
  const r = runningJoiners(agents, panes, "B");
  assert.deepEqual(r.map((x) => x.address), ["t2", "t5", "mac/t4", "t1"]);
  assert.deepEqual(r[0], { address: "t2", pane: "p2", label: "Codex", place: "api / 2", folder: "/w/api", here: true, status: "working", seq: 9 });
  assert.equal(r[1].label, "Antigravity");
  assert.equal(r[3].folder, "/w/web");
  // a machine-qualified tab is the same tab
  assert.equal(runningJoiners(agents, panes, "C")[0].address, "mac/t4");
  assert.deepEqual(runningJoiners(null, null, "B"), []);
});

test("receiptPath and receiptAnimal: where any-agents keeps a session's animal in a collab", () => {
  assert.equal(receiptPath("/h/.any-agents", "bafyC", "01a284cf-d58c-7581"), "/h/.any-agents/collab/bafyC.01a284cf-d58c-7581.read");
  assert.equal(receiptPath("/h/.any-agents", "bafyC", "a/b:c d"), "/h/.any-agents/collab/bafyC.a_b_c_d.read"); // any-agents' fileSafe
  assert.equal(receiptAnimal('{"animal":"🐪","msg":"m1"}'), "🐪");
  assert.equal(receiptAnimal('{"msg":"m1"}'), "");
  assert.equal(receiptAnimal(null), "");
  assert.equal(receiptAnimal("not json"), "");
});

test("attachmentIds: this space's file cards, in key order, safe ids only", () => {
  const m = { attachments: {
    a2: { type: "file", link: "any://f/sp/B2" },
    a1: { type: "file", link: "any://f/sp/A1" },
    a3: { type: "file", link: "any://f/other/C3" }, // another space
    a4: { type: "file", link: "https://evil.example/x" },
    a5: { type: "file", link: "any://f/sp/../x" }, // not an id
    a6: { type: "file", link: "any://f/sp/A1" }, // twice
  } };
  assert.deepEqual(attachmentIds(m, "sp"), ["A1", "B2"]);
  assert.deepEqual(attachmentIds({}, "sp"), []);
  assert.deepEqual(attachmentIds({ attachments: null }, "sp"), []);
});

test("fileKind: images, markdown, diffs and code preview within their limits; the rest doesn't", () => {
  assert.equal(fileKind({ name: "shot.png", mime: "image/png", size: 1000 }), "image");
  assert.equal(fileKind({ name: "logo.svg", mime: "image/svg+xml", size: 1000 }), "image");
  assert.equal(fileKind({ name: "huge.png", mime: "image/png", size: IMAGE_MAX + 1 }), null);
  assert.equal(fileKind({ name: "notes.md", mime: "text/markdown", size: 2243 }), "markdown");
  assert.equal(fileKind({ name: "x.patch", mime: "text/plain", size: 47296 }), "diff");
  assert.equal(fileKind({ name: "changes", mime: "text/x-diff", size: 10 }), "diff");
  assert.equal(fileKind({ name: "a.json", mime: "application/json", size: 10 }), "code");
  assert.equal(fileKind({ name: "main.go", mime: "", size: 10 }), "code");
  assert.equal(fileKind({ name: "Makefile", mime: "", size: 10 }), "code");
  assert.equal(fileKind({ name: "run.log", mime: "text/plain", size: 10 }), "code");
  assert.equal(fileKind({ name: "big.patch", mime: "text/plain", size: TEXT_MAX + 1 }), null);
  assert.equal(fileKind({ name: "big.log", mime: "text/plain", size: TEXT_MAX + 1 }), null);
  assert.equal(fileKind({ name: "clip.mp4", mime: "video/mp4", size: 10 }), null); // no video player
  assert.equal(fileKind({ name: "doc.pdf", mime: "application/pdf", size: 10 }), null);
  assert.equal(fileKind({ name: "a.zip", mime: "application/zip", size: 10 }), null);
});

test("riskyFile, cacheName, fileSize", () => {
  for (const n of ["run.command", "x.sh", "setup.exe", "a.pkg", "b.dmg", "c.jar", "d.ps1", "e.desktop", "F.APP"]) assert.equal(riskyFile(n), true, n);
  for (const n of ["notes.md", "shot.png", "x.patch", "clip.mp4", "doc.pdf"]) assert.equal(riskyFile(n), false, n);
  assert.equal(cacheName("review-notes.md"), "review-notes.md");
  assert.equal(cacheName("../../etc/passwd"), "__.._etc_passwd"); // no slash, no leading dot
  assert.equal(cacheName("a/b\\c:d"), "a_b_c_d");
  assert.equal(cacheName(".hidden"), "_hidden");
  assert.equal(cacheName(""), "file");
  assert.equal(cacheName("x".repeat(200) + ".png").length, 120);
  assert.ok(cacheName("x".repeat(200) + ".png").endsWith(".png"));
  assert.equal(fileSize(512), "512 B");
  assert.equal(fileSize(2243), "2.2 KB");
  assert.equal(fileSize(47296), "46 KB");
  assert.equal(fileSize(3.1 * 1024 * 1024), "3.1 MB");
});

test("attachmentCards: keyed a1… (a01… from ten), read back in the same order", () => {
  const card = (id) => ({ type: "file", link: `any://f/sp/${id}` });
  assert.deepEqual(attachmentCards([card("X"), card("Y")]), { a1: card("X"), a2: card("Y") });
  const ten = [...Array(10)].map((_, i) => card(`F${i}`));
  const map = attachmentCards(ten);
  assert.deepEqual(Object.keys(map).slice(0, 2), ["a01", "a02"]);
  assert.deepEqual(attachmentIds({ attachments: map }, "sp"), ten.map((_, i) => `F${i}`));
  assert.deepEqual(attachmentCards([]), {});
});

test("editorLanguage: as the Files panel picks it, by extension, else by mime; plain text otherwise", () => {
  const L = (name, mime = "") => editorLanguage({ name, mime });
  assert.equal(L("debug-stat.json", "application/json"), "json");
  assert.equal(L("a.ts"), "js");
  assert.equal(L("conf.toml"), "yaml");
  assert.equal(L("x.yml"), "yaml");
  assert.equal(L("main.go"), "go");
  assert.equal(L("run.log"), "txt");
  assert.equal(L("notes.txt"), "txt");
  assert.equal(L("payload", "application/json"), "json");
  assert.equal(L("whatever.unknown", "text/plain"), "txt");
  assert.equal(L("Makefile"), "makefile");
});

test("parseDiff: rows by kind with line numbers, hunk bodies by their counts", () => {
  const rows = parseDiff([
    "diff --git a/q.sql b/q.sql",
    "--- a/q.sql",
    "+++ b/q.sql",
    "@@ -10,3 +10,3 @@ select",
    " keep",
    "--- a comment removed",
    "+++ added, though it looks like a header",
    "\\ No newline at end of file",
    "@@ -20 +20 @@",
    "-x\ty",
    "+y",
    "",
  ].join("\n"));
  assert.deepEqual(rows.map((r) => `${r.kind}${r.number ?? ""}`), ["h", "h", "h", "@", " 10", "-11", "+11", "h", "@", "-20", "+20"]);
  assert.equal(rows[9].text, "-x    y"); // a tab as spaces
  assert.deepEqual(parseDiff(""), [{ kind: "h", text: "" }]);
});
