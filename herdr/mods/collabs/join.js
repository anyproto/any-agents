// The Join dialog: pick where an agent joins a collab, then start it.
// props: { part: "join", link: "any://o/<space>/<id>", overlay }
//
// Folder candidates, strongest first, per repo (the PR link's repo, then the
// collab's project): a worktree on the PR head; open herdr spaces on that
// repo; folders of this computer's past sessions for that project; the folder
// picked last time. Always also "Choose folder…" and "No repo". Enter takes
// the selected one. The agent starts with a first message that tells it to
// join, and the collab pane opens next to it.
//
// Below them, the agents already running (this tab's first): Enter sends
// the selected one that same message (`hc send`, which waits while you have
// a draft in it), and goes to it.

import * as fs from "fs/promises";
import { div } from "gpui-kit";
import { v_flex, h_flex, ScrollHandle } from "gpui-base";
import { props, theme, checking, exec, hc, spaces, panes, agents, focused, run, closeOverlay, knownAgents, pickFolder, home, shared, setShared, settings } from "herdr";
import { Live } from "./live.js";
import {
  decodeCollab,
  decodeSession,
  parseLink,
  prRepo,
  repoNameFromUrl,
  shortTitle,
  joinMessage,
  runningJoiners,
  scratchName,
  tilde,
  joinAgents,
  DEFAULT_CLAUDE_MODELS,
  parseClaudeCatalog,
  parseAgyModels,
  agentLaunch,
} from "./model.js";
import { rowQuery } from "./queries.js";
import { startAgent } from "./open.js";

const FOLDERS_KEY = "collabs.folders"; // repo → folder picked last
const AGENT_KEY = "collabs.agent"; // program key picked last
const MODELS_KEY = "collabs.models"; // agent key → model id picked last ("" = default)
const MODEL_LIST_KEY = "collabs.modelList"; // agent key → cached [{ id, label }]

async function loadClaudeModels() {
  const dir = `${home()}/.claude/cache/model-catalog`;
  try {
    const names = (await fs.readdir(dir)).filter((n) => n.endsWith("-cc.json") && !n.endsWith(".badges.json"));
    let newest = null;
    for (const name of names) {
      try {
        const data = JSON.parse(await fs.readFile(`${dir}/${name}`, "utf8"));
        const at = Number(data?.fetchedAt) || 0;
        if (!newest || at >= newest.at) newest = { at, data };
      } catch {
        // ignore unreadable catalog entry
      }
    }
    const parsed = parseClaudeCatalog(newest?.data);
    if (parsed.length) return parsed;
  } catch {
    // no cached catalog yet
  }
  return DEFAULT_CLAUDE_MODELS;
}

async function loadAgentModels(agent) {
  if (!agent) return [];
  if (agent.key === "claude") return loadClaudeModels();
  if (agent.key === "antigravity") {
    try {
      const bin = agent.run?.[0] || "agy";
      const r = await exec(bin, ["models"], { timeout: 15000 });
      if (r.code === 0) return parseAgyModels(r.stdout);
    } catch {
      // agy models unavailable
    }
    return [];
  }
  return [];
}

async function git(cwd, args) {
  try {
    const r = await exec("git", ["-C", cwd, ...args], { timeout: 120000 });
    return { ok: r.code === 0, out: (r.stdout ?? "").trim(), err: (r.stderr ?? "").trim() };
  } catch (e) {
    return { ok: false, out: "", err: String(e?.message ?? e) };
  }
}

// The repo a folder is in: { top, main, name, remote }, or null outside git.
async function repoOf(folder) {
  if (!folder) return null;
  const [top, common, origin] = await Promise.all([
    git(folder, ["rev-parse", "--show-toplevel"]),
    git(folder, ["rev-parse", "--path-format=absolute", "--git-common-dir"]),
    git(folder, ["remote", "get-url", "origin"]),
  ]);
  if (!top.ok || !common.ok) return null;
  const main = common.out.endsWith("/.git") ? common.out.slice(0, -5) : common.out;
  return { top: top.out, main, name: main.split("/").pop(), remote: origin.ok ? repoNameFromUrl(origin.out) : "" };
}

const matches = (info, repo) => info && (info.name === repo || info.remote === repo);

function worktreesDir() {
  const d = settings()?.worktrees?.directory || "~/.herdr/worktrees";
  return d.startsWith("~") ? home() + d.slice(1) : d;
}

export class Join {
  init(cx) {
    this.link = props()?.link;
    this.live = new Live();
    this.items = [];
    this.at = 0;
    this.agents = [];
    this.agent = null;
    this.modelsByAgent = { ...(shared(MODEL_LIST_KEY) ?? {}) };
    this.pickedModels = { ...(shared(MODELS_KEY) ?? {}) };
    this.loadingModels = new Set();
    this.modelOpen = false;
    this.modelAt = 0;
    this.modelScroll = ScrollHandle.new();
    this.listScroll = ScrollHandle.new();
    this.status = "Looking for folders…";
    this.busy = false;
    this.collab = null;
    this.tab = focused()?.tab ?? null; // the tab under the dialog
    this.handle = cx.focus_handle();
    if (checking() || !parseLink(this.link)) return;
    this.handle.focus();
    this.live.start(cx, (cx) => cx.notify(), { collabs: false, sessions: false, connected: (cx) => this.load(cx) });
    cx.spawn(async (cx) => {
      try {
        const all = await knownAgents();
        this.agents = joinAgents(all);
        this.agent = this.agents.find((a) => a.key === shared(AGENT_KEY)) ?? this.agents[0] ?? null;
        for (const a of this.agents) this.refreshModels(cx, a);
      } catch {
        this.agents = [];
      }
      cx.notify();
    });
  }

  refreshModels(cx, agent) {
    if (!agent || this.loadingModels.has(agent.key)) return;
    this.loadingModels.add(agent.key);
    cx.spawn(async (cx) => {
      try {
        const list = await loadAgentModels(agent);
        if (list.length) {
          this.modelsByAgent = { ...this.modelsByAgent, [agent.key]: list };
          setShared(MODEL_LIST_KEY, { ...(shared(MODEL_LIST_KEY) ?? {}), [agent.key]: list });
        }
      } finally {
        this.loadingModels.delete(agent.key);
        cx.notify();
      }
    });
  }

  selectedModel(agent = this.agent) {
    return agent ? (this.pickedModels[agent.key] ?? "") : "";
  }

  modelOptions(agent = this.agent) {
    if (!agent) return [];
    const base = this.modelsByAgent[agent.key] ?? (agent.key === "claude" ? DEFAULT_CLAUDE_MODELS : []);
    const opts = [{ id: "", label: "Default" }, ...base];
    const cur = this.selectedModel(agent);
    if (cur && !opts.some((o) => o.id === cur)) opts.push({ id: cur, label: cur });
    return opts;
  }

  modelLabel(agent = this.agent) {
    const cur = this.selectedModel(agent);
    return this.modelOptions(agent).find((o) => o.id === cur)?.label ?? (cur || "Default");
  }

  selectAgent(agent, cx) {
    this.agent = agent;
    this.modelOpen = false;
    setShared(AGENT_KEY, agent.key);
    if (!this.modelsByAgent[agent.key]?.length) this.refreshModels(cx, agent);
    this.handle.focus();
    cx.notify();
  }

  selectModel(id, cx) {
    if (!this.agent) return;
    this.pickedModels = { ...this.pickedModels, [this.agent.key]: id };
    setShared(MODELS_KEY, this.pickedModels);
    this.modelOpen = false;
    this.handle.focus();
    cx.notify();
  }

  toggleModelMenu(cx) {
    if (!this.agent || this.busy) return;
    this.modelOpen = !this.modelOpen;
    if (this.modelOpen) {
      const opts = this.modelOptions(this.agent);
      const cur = this.selectedModel(this.agent);
      this.modelAt = Math.max(0, opts.findIndex((o) => o.id === cur));
      this.modelScroll.scroll_to_item(this.modelAt);
    }
    this.handle.focus();
    cx.notify();
  }

  load(cx) {
    cx.spawn(async (cx) => {
      try {
        await this.find();
        this.status = "";
      } catch (e) {
        this.status = `Could not look up folders: ${e?.message ?? e}`;
      }
      this.at = Math.max(0, this.items.findIndex((i) => !i.disabled));
      this.handle.focus();
      cx.notify();
    });
  }

  async find() {
    const any = this.live.any;
    const st = this.live.st;
    const t = parseLink(this.link);
    const sp = this.live.space(t.space);
    if (!sp) throw new Error("this collab's space is not set up in any-agents here");
    const row = (await any.post(`/spaces/${sp.id}/objects/query`, rowQuery(t.id))).records?.[0];
    if (!row) throw new Error("collab not found");
    const c = (this.collab = decodeCollab(row, sp));

    // Repos: the PR link's, then the collab's project.
    const pr = prRepo(c.pr);
    const projectLink = [row[sp.type]?.[sp.props.project]].flat()[0];
    let project = "";
    if (typeof projectLink === "string" && projectLink.startsWith("any://")) {
      const id = projectLink.slice(6);
      const p = (await any.post(`/spaces/${sp.id}/objects/query`, rowQuery(id))).records?.[0];
      project = p?.any?.name ?? "";
    }
    const repos = [...new Set([pr?.repo, project].filter(Boolean))];

    // This computer's spaces and their repos.
    const local = spaces().filter((s) => !s.machine);
    const spaceRepos = await Promise.all(
      local.map(async (s) => {
        const tabs = new Set((s.tabs ?? []).map((tab) => tab.id));
        const cwd = panes().find((p) => tabs.has(p.tab) && p.cwd)?.cwd || s.folder;
        return { space: s, info: await repoOf(cwd) };
      }),
    );

    // Past sessions, by project. Not filtered by host: a Mac's hostname
    // changes with the network ("Mac.lan", "laptop.local"). A folder that
    // is not a checkout here drops out when its repo is read.
    const byProject = new Map();
    const parents = new Set(); // folders that hold checkouts: siblings may be there too
    if (st.session && st.project) {
      const names = new Map();
      const projects = await any.post(`/spaces/${st.privateId}/objects/query`, {
        filter: { "any.collections": st.project.coll },
        sort: ["-modifiedAt", "-id"],
        limit: 1000,
      });
      for (const p of projects.records ?? []) names.set(`any://${p.id}`, p[st.project.coll]?.[st.project.props.key] || p.any?.name);
      const sessions = await any.post(`/spaces/${st.privateId}/objects/query`, {
        filter: { "any.collections": st.session.coll },
        sort: ["-modifiedAt", "-id"],
        limit: 500,
      });
      for (const r of sessions.records ?? []) {
        const s = decodeSession(r, st.session);
        if (!s.cwd) continue;
        if (s.cwd.startsWith(home() + "/")) parents.add(s.cwd.slice(0, s.cwd.lastIndexOf("/")));
        const name = names.get(s.project);
        if (!name) continue;
        if (!byProject.has(name)) byProject.set(name, []);
        if (!byProject.get(name).includes(s.cwd)) byProject.get(name).push(s.cwd);
      }
    }

    const picked = shared(FOLDERS_KEY) ?? {};
    const items = [];
    for (const repo of repos) {
      const folders = []; // { top, main, space, source }
      const add = (info, source, space) => {
        if (!matches(info, repo) || folders.some((f) => f.top === info.top)) return;
        folders.push({ top: info.top, main: info.main, space, source });
      };
      for (const { space, info } of spaceRepos) add(info, `space ${space.name}`, space);
      for (const cwd of (byProject.get(repo) ?? []).slice(0, 8)) add(await repoOf(cwd), "your sessions");
      if (picked[repo]) add(await repoOf(picked[repo]), "picked last time");
      if (!folders.length) {
        // Next to the user's other checkouts (~/code/a beside ~/code/b).
        for (const { info } of spaceRepos) if (info) parents.add(info.top.slice(0, info.top.lastIndexOf("/")));
        for (const dir of parents) add(await repoOf(`${dir}/${repo}`), "next to your repos");
      }

      const why = repo === pr?.repo ? "PR" : "collab's project";
      if (pr && repo === pr.repo && folders.length) {
        const path = `${worktreesDir()}/${repo}/pr-${pr.number}`;
        items.push({ kind: "worktree", repo, main: folders[0].main, number: pr.number, path, label: `${repo} · worktree on PR #${pr.number}`, detail: tilde(path, home()), why });
      }
      for (const f of folders) {
        const space = f.space ?? spaceRepos.find((s) => s.info?.top === f.top)?.space;
        items.push({ kind: "folder", repo, folder: f.top, space, label: repo, detail: tilde(f.top, home()), why: f.source });
      }
      if (!folders.length) items.push({ kind: "missing", repo, label: repo, detail: "not on this computer", why, disabled: true });
    }
    items.push({ kind: "pick", label: "Choose folder…", detail: "", why: "" });
    items.push({ kind: "scratch", label: "No repo", detail: tilde(`${home()}/.any-agents/collabs/${scratchName(c)}`, home()), why: "a scratch folder" });
    // The agents already running, after the folders for a new one.
    const running = runningJoiners(agents(), panes(), this.tab);
    if (running.length) {
      items.unshift({ kind: "header", label: "New agent in", disabled: true });
      items.push({ kind: "header", label: "Running agents", disabled: true });
      for (const r of running) {
        const detail = [r.place, r.folder ? tilde(r.folder, home()) : ""].filter(Boolean).join(" · ");
        items.push({ kind: "agent", address: r.address, pane: r.pane, label: r.label, detail, why: r.here ? "this tab" : r.status });
      }
    }
    this.items = items;
  }

  move(d) {
    const n = this.items.length;
    if (!n) return;
    for (let i = 1; i <= n; i++) {
      const at = (this.at + d * i + n * i) % n;
      if (!this.items[at].disabled) {
        this.at = at;
        return;
      }
    }
  }

  key(e, cx) {
    if (this.busy) return;
    if (this.modelOpen) {
      const opts = this.modelOptions(this.agent);
      if (e.key === "down" || e.key === "up") {
        if (opts.length) {
          this.modelAt = (this.modelAt + (e.key === "down" ? 1 : -1) + opts.length) % opts.length;
          this.modelScroll.scroll_to_item(this.modelAt);
        }
        cx.stop_propagation();
        cx.notify();
      } else if (e.key === "enter") {
        cx.stop_propagation();
        this.selectModel(opts[this.modelAt]?.id ?? "", cx);
      } else if (e.key === "escape") {
        this.modelOpen = false;
        cx.stop_propagation();
        cx.notify();
      }
      return;
    }
    if (e.key === "down" || e.key === "up") {
      this.move(e.key === "down" ? 1 : -1);
      this.reveal();
      cx.notify();
    } else if (e.key === "enter") this.start(cx);
  }

  // Scrolls the list to the selected row, with its group's title when it is
  // the group's first row.
  reveal() {
    this.listScroll.scroll_to_item(this.items[this.at - 1]?.kind === "header" ? this.at - 1 : this.at);
  }

  start(cx) {
    const item = this.items[this.at];
    const c = this.collab;
    if (item?.kind === "agent" && !item.disabled && c && !this.busy) return this.ask(cx, item);
    if (!item || item.disabled || !c || !this.agent || this.busy) return;
    this.busy = true;
    this.modelOpen = false;
    cx.spawn(async (cx) => {
      try {
        const folder = await this.prepare(item, cx);
        if (!folder) {
          this.busy = false;
          this.status = "";
          cx.notify();
          return;
        }
        const model = this.selectedModel();
        setShared(AGENT_KEY, this.agent.key);
        setShared(MODELS_KEY, this.pickedModels);
        this.status = "Starting the agent…";
        cx.notify();
        const launch = agentLaunch(this.agent.key, this.agent.run, { model, task: joinMessage(c) });
        await startAgent(cx, {
          space: item.kind === "folder" ? item.space : null,
          folder,
          argv: launch.argv,
          task: launch.task,
          name: shortTitle(c.name),
          link: c.link,
        });
        for (const id of props()?.closeAfter ?? []) closeOverlay(id);
        const o = props()?.overlay;
        if (o) closeOverlay(o);
      } catch (e) {
        this.status = `Could not start: ${e?.message ?? e}`;
        this.busy = false;
        cx.notify();
      }
    });
  }

  // Asks a running agent to join: herdr-core types the join message into it
  // and presses Enter (`hc send` waits while a person has a draft there and
  // refuses while it waits on a dialog of its own). Then the dialogs close
  // and its pane is focused; the collab pane comes beside it once its
  // session names the collab.
  ask(cx, item) {
    this.busy = true;
    this.status = `Asking ${item.label} to join…`;
    cx.notify();
    cx.spawn(async (cx) => {
      try {
        const r = await hc(["send", item.address, joinMessage(this.collab)]);
        if (r.code !== 0) throw new Error((r.stderr || r.stdout || `hc send exited with ${r.code}`).trim().split("\n")[0]);
        for (const id of props()?.closeAfter ?? []) closeOverlay(id);
        if (item.pane) run("pane.focus", { pane: item.pane });
        const o = props()?.overlay;
        if (o) closeOverlay(o);
      } catch (e) {
        this.status = `Could not ask ${item.label}: ${e?.message ?? e}`;
        this.busy = false;
        cx.notify();
      }
    });
  }

  // The folder to start in, making it when needed; null when cancelled.
  async prepare(item, cx) {
    const remember = (repo, folder) => setShared(FOLDERS_KEY, { ...(shared(FOLDERS_KEY) ?? {}), [repo]: folder });
    if (item.kind === "folder") {
      remember(item.repo, item.folder);
      return item.folder;
    }
    if (item.kind === "pick") return await pickFolder({ prompt: "Join here" });
    if (item.kind === "scratch") {
      const path = `${home()}/.any-agents/collabs/${scratchName(this.collab)}`;
      await exec("mkdir", ["-p", path]);
      return path;
    }
    if (item.kind === "worktree") {
      if ((await git(item.path, ["rev-parse", "--show-toplevel"])).ok) return item.path;
      this.status = `Fetching PR #${item.number}…`;
      cx.notify();
      const fetch = await git(item.main, ["fetch", "origin", `pull/${item.number}/head`]);
      if (!fetch.ok) throw new Error(fetch.err || "git fetch failed");
      const add = await git(item.main, ["worktree", "add", "-B", `pr-${item.number}`, item.path, "FETCH_HEAD"]);
      if (!add.ok) throw new Error(add.err || "git worktree add failed");
      return item.path;
    }
    return null;
  }

  close() {
    this.live.stop();
  }

  render() {
    const t = theme();
    const c = this.collab;
    const asking = this.items[this.at]?.kind === "agent";
    // A group's title: "New agent in", "Running agents".
    const header = (item, i) => div().id(`join-${i}`).px(12).pt(i ? 10 : 2).pb(2).text_size(11).font_medium().text_color(t.dim).child(item.label);
    const row = (item, i) =>
      h_flex()
        .id(`join-${i}`)
        .px(12)
        .py(6)
        .gap(10)
        .rounded(6)
        .items_center()
        .when(!item.disabled, (el) => el.cursor_pointer().hover((s) => s.bg(t.hover)))
        .when(i === this.at, (el) => el.bg(t.selected))
        .on_click((_e, cx) => {
          if (item.disabled) return;
          this.at = i;
          this.start(cx);
        })
        .child(div().w(12).flex_none().text_color(t.accent).child(i === this.at ? "▸" : ""))
        .child(div().flex_none().text_size(13).text_color(item.disabled ? t.dim : t.foreground).child(item.label))
        .child(div().flex_1().min_w(0).truncate().text_size(12).text_color(t.muted).child(item.detail))
        .child(div().flex_none().text_size(11.5).text_color(t.dim).child(item.why ? `(${item.why})` : ""));
    const agentButton = (a) =>
      div()
        .id(`agent-${a.key}`)
        .flex_none()
        .px(10)
        .py(3)
        .rounded(5)
        .text_size(12)
        .cursor_pointer()
        .bg(this.agent?.key === a.key ? t.selected : t.raised)
        .text_color(t.foreground)
        .hover((s) => s.bg(t.hover))
        .on_click((_e, cx) => this.selectAgent(a, cx))
        .child(a.name);
    const curModel = this.selectedModel();
    const opts = this.modelOptions();
    const loadingModels = Boolean(this.agent && this.loadingModels.has(this.agent.key) && !(this.modelsByAgent[this.agent.key]?.length));
    const modelOption = (opt, i) =>
      h_flex()
        .id(`model-opt-${i}`)
        .h(28)
        .flex_none()
        .px(10)
        .gap(8)
        .rounded(5)
        .items_center()
        .cursor_pointer()
        .when(i === this.modelAt, (el) => el.bg(t.selected))
        .hover((s) => s.bg(t.hover))
        .tooltip(opt.id || "Use the agent's default model")
        .on_click((_e, cx) => {
          cx.stop_propagation();
          this.selectModel(opt.id, cx);
        })
        .child(div().w(12).flex_none().text_size(11.5).text_color(t.accent).child(opt.id === curModel ? "✓" : ""))
        .child(div().flex_1().min_w(0).truncate().text_size(12.5).text_color(t.foreground).child(opt.label));
    const menuH = Math.min(260, opts.length * 29 + 10);
    return v_flex()
      .id("collab-join")
      .relative()
      .track_focus(this.handle)
      .on_key_down((e, cx) => this.key(e, cx))
      .size_full()
      .bg(t.popover)
      .text_color(t.foreground)
      .child(
        v_flex()
          .px(16)
          .py(12)
          .gap(4)
          .border_b(1)
          .border_color(t.border)
          .child(div().text_size(15).font_semibold().child(c ? `Join "${c.name}"` : "Join"))
          .child(div().text_size(12).text_color(t.muted).child(c ? [c.spaceName, c.pr].filter(Boolean).join(" · ") : "")),
      )
      .child(v_flex().id("join-list").flex_1().overflow_y_scrollbar().track_scroll(this.listScroll).p(6).gap(2).children(this.items.map((item, i) => (item.kind === "header" ? header(item, i) : row(item, i)))))
      .child(
        v_flex()
          .flex_none()
          .px(16)
          .py(10)
          .gap(6)
          .border_t(1)
          .border_color(t.border)
          .child(
            h_flex()
              .gap(8)
              .items_center()
              // the new agent's tool and model: not for a running agent
              .when(asking, (el) => el.opacity(0.4))
              .child(div().flex_none().text_size(12).text_color(t.muted).child("Agent"))
              .children(this.agents.map(agentButton))
              .when(Boolean(this.agent), (el) =>
                el
                  .child(div().flex_none().w(1).h(14).mx(2).bg(t.border))
                  .child(div().flex_none().text_size(12).text_color(t.muted).child("Model"))
                  .child(
                    h_flex()
                      .id("join-model-btn")
                      .px(10)
                      .py(3)
                      .gap(6)
                      .max_w(260)
                      .rounded(5)
                      .items_center()
                      .text_size(12)
                      .cursor_pointer()
                      .bg(this.modelOpen ? t.selected : t.raised)
                      .text_color(t.foreground)
                      .hover((s) => s.bg(t.hover))
                      .tooltip(curModel || "Use the agent's default model")
                      .on_click((_e, cx) => this.toggleModelMenu(cx))
                      .child(div().min_w(0).truncate().child(this.modelLabel()))
                      .child(div().flex_none().text_size(10).text_color(t.muted).child(this.modelOpen ? "▴" : "▾")),
                  )
                  .when(loadingModels, (el) => el.child(div().flex_none().text_size(11.5).text_color(t.dim).child("loading…"))),
              )
              .child(div().flex_1()),
          )
          .child(
            h_flex()
              .gap(8)
              .items_center()
              .child(div().flex_1().min_w(0).truncate().text_size(12).text_color(this.status.startsWith("Could") ? t.blocked : t.dim).child(this.status))
              .child(
                div()
                  .flex_none()
                  .text_size(11.5)
                  .text_color(t.dim)
                  .child(this.modelOpen ? "↑↓ model · Enter picks · Esc back" : asking ? "↑↓ pick · Enter asks it to join · Esc closes" : "↑↓ pick · Enter joins · Esc closes"),
              ),
          ),
      )
      .when(this.modelOpen && Boolean(this.agent), (el) =>
        el
          .child(
            div()
              .id("model-backdrop")
              .absolute()
              .top(0)
              .left(0)
              .size_full()
              .on_mouse_down("left", (_e, cx) => {
                this.modelOpen = false;
                cx.notify();
              }),
          )
          .child(
            div()
              .id("model-menu")
              .absolute()
              .bottom(68)
              .left(240)
              .w(340)
              .h(menuH)
              .rounded(8)
              .bg(t.popover)
              .border(1)
              .border_color(t.border)
              .shadow_lg()
              .overflow_hidden()
              .on_mouse_down("left", (_e, cx) => cx.stop_propagation())
              .child(
                v_flex()
                  .id("model-menu-list")
                  .size_full()
                  .overflow_y_scrollbar()
                  .track_scroll(this.modelScroll)
                  .p(4)
                  .gap(1)
                  .children(opts.map(modelOption)),
              ),
          ),
      );
  }
}
