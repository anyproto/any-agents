// The Join dialog: pick where an agent joins a collab, then start it.
// props: { part: "join", link: "any://o/<space>/<id>", overlay }
//
// Folder candidates, strongest first, per repo (the PR link's repo, then the
// collab's project): a worktree on the PR head; open herdr spaces on that
// repo; folders of this computer's past sessions for that project; the folder
// picked last time. Always also "Choose folder…" and "No repo". Enter takes
// the selected one. The agent starts with a first message that tells it to
// join, and the collab pane opens next to it.

import { div } from "gpui-kit";
import { v_flex, h_flex } from "gpui-base";
import { props, theme, checking, exec, spaces, panes, closeOverlay, knownAgents, pickFolder, home, shared, setShared, settings } from "herdr";
import { Live } from "./live.js";
import { decodeCollab, decodeSession, parseLink, prRepo, repoNameFromUrl, shortTitle, joinMessage, scratchName, tilde } from "./model.js";
import { rowQuery } from "./queries.js";
import { startAgent } from "./open.js";

const FOLDERS_KEY = "collabs.folders"; // repo → folder picked last
const AGENT_KEY = "collabs.agent"; // program key picked last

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
    this.status = "Looking for folders…";
    this.busy = false;
    this.collab = null;
    this.handle = cx.focus_handle();
    if (checking() || !parseLink(this.link)) return;
    this.handle.focus();
    this.live.start(cx, (cx) => cx.notify(), { collabs: false, sessions: false, connected: (cx) => this.load(cx) });
    cx.spawn(async (cx) => {
      try {
        const all = (await knownAgents()).filter((a) => a.installed);
        const preferred = all.filter((a) => a.key === "claude" || a.key === "codex");
        this.agents = preferred.length ? preferred : all;
        this.agent = this.agents.find((a) => a.key === shared(AGENT_KEY)) ?? this.agents[0] ?? null;
      } catch {
        this.agents = [];
      }
      cx.notify();
    });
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
    if (e.key === "down" || e.key === "up") {
      this.move(e.key === "down" ? 1 : -1);
      cx.notify();
    } else if (e.key === "enter") this.start(cx);
  }

  start(cx) {
    const item = this.items[this.at];
    const c = this.collab;
    if (!item || item.disabled || !c || !this.agent || this.busy) return;
    this.busy = true;
    cx.spawn(async (cx) => {
      try {
        const folder = await this.prepare(item, cx);
        if (!folder) {
          this.busy = false;
          this.status = "";
          cx.notify();
          return;
        }
        setShared(AGENT_KEY, this.agent.key);
        this.status = "Starting the agent…";
        cx.notify();
        await startAgent(cx, {
          space: item.kind === "folder" ? item.space : null,
          folder,
          argv: this.agent.run,
          task: joinMessage(c),
          name: shortTitle(c.name),
          link: c.link,
        });
        const o = props()?.overlay;
        if (o) closeOverlay(o);
      } catch (e) {
        this.status = `Could not start: ${e?.message ?? e}`;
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
        .px(10)
        .py(3)
        .rounded(5)
        .text_size(12)
        .cursor_pointer()
        .bg(this.agent?.key === a.key ? t.selected : t.raised)
        .text_color(t.foreground)
        .hover((s) => s.bg(t.hover))
        .on_click((_e, cx) => {
          this.agent = a;
          cx.notify();
        })
        .child(a.name);
    return v_flex()
      .id("collab-join")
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
      .child(v_flex().id("join-list").flex_1().overflow_y_scrollbar().p(6).gap(2).children(this.items.map(row)))
      .child(
        h_flex()
          .px(16)
          .py(10)
          .gap(8)
          .items_center()
          .border_t(1)
          .border_color(t.border)
          .child(div().text_size(12).text_color(t.muted).child("Agent"))
          .children(this.agents.map(agentButton))
          .child(div().flex_1().min_w(0).truncate().text_size(12).text_color(this.status.startsWith("Could") ? t.blocked : t.dim).child(this.status))
          .child(div().text_size(11.5).text_color(t.dim).child("↑↓ pick · Enter joins · Esc closes")),
      );
  }
}
