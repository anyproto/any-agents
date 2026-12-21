// Collabs: any-agents help requests in herdr.
//
// props.part:
//   "block"  a sidebar row in a personal layout: counts, toasts and the Dock
//            badge; it stays alive with its layout, so it is what notifies.
//   "pane"   a collab pane beside an agent: props.collabs lists the collabs.
//   "join"   the Join dialog for props.link.
//   (none)   the inbox, opened from the block, the palette or a toast.
//
// Live data comes straight from the any server (live.js); the rules are in
// model.js.

import { View, div, svg, image } from "gpui-kit";
import { v_flex, h_flex, InputState, Input } from "gpui-base";
import { props, theme, checking, notify, setBadge, closeOverlay, exec, window, run, panes, agents, focused, shared, setShared, machines, readTextFile, home } from "herdr";
import { Live } from "./live.js";
import { Pane } from "./pane.js";
import { Join } from "./join.js";
import { FilePreview } from "./file.js";
import { openInbox, openCollab, showCollab } from "./open.js";
import { errorLine } from "./ui.js";
import { inbox, collabMatches, waitingFor, prLabel, changes, ago, agentLinks, sameTab, OPEN, lastMessage, turnSince, nextTurn, parseLink, receiptPath, receiptAnimal } from "./model.js";
import { lastMessageQuery } from "./queries.js";

const TABS_KEY = "collabs.tabs"; // tab id → collab links of its agents
const ADDED_KEY = "collabs.added"; // "terminal|link" a pane was added for
const FOLDED_KEY = "collabs.folded"; // localStorage: the sidebar groups folded

const GROUPS = [
  { id: "asking", label: "Asks you", color: "blocked" },
  { id: "yours", label: "Yours", color: "accent" },
  { id: "unreadClosed", label: "Closed", color: "dim" }, // closed, mine, still unread
  { id: "open", label: "Nobody took", color: "muted" },
];

const STATUS_COLOR = { request: "working", in_progress: "accent", done: "done", canceled: "idle" };

// The tab of an agent of mine that works on `link`, from what the block
// publishes (tab id → its agents' collabs), with a terminal pane in it to
// focus: { tab, pane }, or null.
function agentAt(link) {
  const tabs = shared(TABS_KEY) ?? {};
  const tab = Object.keys(tabs).find((t) => (tabs[t] ?? []).includes(link));
  if (!tab) return null;
  const pane = panes().find((p) => sameTab(p.tab, tab) && p.terminal)?.pane ?? null;
  return { tab, pane };
}

// A program's icon as herdr's Agents list draws it: a one-color glyph
// (tint) in the text color, else the picture.
function programIcon(program, size, t) {
  if (!program?.icon) return null;
  return program.tint ? svg(program.icon).size(size).flex_none().text_color(t.foreground) : image(program.icon).size(size).flex_none();
}

// The most a collab's row shows of the agents of mine on it, and how
// strongly: quieter than the title, as the word "agent" was.
const ROW_AGENTS = 3;
const AGENT_OPACITY = 0.75;
// How often an agent's animal is looked for again while it has none yet.
const ANIMAL_RETRY = 15000;

function openUrl(url) {
  if (!url) return;
  exec(window()?.platform === "macos" ? "open" : "xdg-open", [url]).catch(() => {});
}


export default class Collabs extends View {
  init(_props, cx) {
    this.part = ["block", "pane", "dialog", "join", "file"].includes(props()?.part) ? props().part : "inbox";
    if (["pane", "dialog", "join", "file"].includes(this.part)) {
      this.pane = this.part === "join" ? new Join() : this.part === "file" ? new FilePreview() : new Pane();
      this.pane.init(cx, this.part === "dialog");
      return;
    }
    this.live = new Live();
    this.view = { asking: [], yours: [], open: [], others: [], closed: [], unreadClosed: [], unread: 0 };
    if (this.part === "inbox") {
      this.filter = InputState.new({ placeholder: "Filter: words of a title, a person, a space or a PR" });
      this.filter.on("change", (_e, cx) => cx.notify());
    }
    this.seen = null; // what the block last told the user about
    this.badge = undefined;
    this.tabsSent = null;
    this.entries = []; // live agents' collabs, from link()
    this.animals = new Map(); // "<collab id>|<session id>" → { animal, at, busy }: loadAnimals
    this.lasts = new Map(); // collab id → { sig, creator, at }: its newest message as of the row's sig
    this.turnAt = null; // when the armed render for the next your-turn mark runs
    try {
      this.folded = new Set(JSON.parse(localStorage.getItem(FOLDED_KEY) ?? '["open"]'));
    } catch {
      this.folded = new Set(["open"]);
    }
    if (checking()) return;
    this.filter?.focus();
    this.live.start(cx, (cx) => this.changed(cx));
    this.linkSig = null;
  }

  // Collab panes for live agents: publishes which collabs the agents of
  // each tab are in (a collab pane there picks them up), and gives the shown
  // tab a pane when it has none, once per terminal and collab. A pane the
  // user closed is not added again. Focus goes back where it was.
  // Runs on every subscription event (changed) and after a render that
  // follows a change of herdr's panes or focus: nothing polls.
  link(cx) {
    if (!this.live.ready) return;
    const open = new Set(this.live.collabs().filter((c) => OPEN.includes(c.status)).map((c) => c.link));
    const ps = panes();
    const entries = (this.entries = agentLinks(this.live.sessions(), ps, open, machines()));
    if (cx) this.loadAnimals(cx);
    const tabs = {};
    for (const e of entries) if (!(tabs[e.tab] ??= []).includes(e.link)) tabs[e.tab].push(e.link);
    const json = JSON.stringify(tabs);
    if (json !== this.tabsSent) {
      this.tabsSent = json;
      setShared(TABS_KEY, tabs);
    }
    const f = focused();
    const here = entries.filter((e) => e.tab === f?.tab);
    const added = new Set(shared(ADDED_KEY) ?? []);
    const key = (e) => `${e.terminal}|${e.link}`;
    const fresh = here.filter((e) => !added.has(key(e)));
    if (!fresh.length) return;
    for (const e of here) added.add(key(e));
    setShared(ADDED_KEY, [...added].slice(-500));
    if (ps.some((p) => p.mod === "collabs" && p.tab === f.tab)) return;
    run("pane.split", { pane: fresh[0].pane, direction: "right", mod: "collabs", props: { part: "pane", collabs: tabs[f.tab], tab: f.tab } });
    if (f.pane) run("pane.focus", { pane: f.pane });
  }

  changed(cx) {
    const me = this.live.me;
    const collabs = this.live.collabs();
    this.view = inbox(collabs, me);
    if (this.part === "block" && this.live.ready) {
      this.tell(collabs, me);
      this.link(cx);
    }
    if (this.part === "block") this.fetchLasts(cx);
    cx.notify();
  }

  // Who wrote last in each in-progress collab of mine, for the your-turn
  // mark. A message changes its collab's row (modifiedAt, and the unread
  // count for one of someone else), so a collab is asked again only after
  // its row changed; nothing polls.
  fetchLasts(cx) {
    const any = this.live.any;
    if (!any) return;
    const want = new Map(this.view.yours.filter((c) => c.status === "in_progress").map((c) => [c.id, c]));
    for (const id of this.lasts.keys()) if (!want.has(id)) this.lasts.delete(id);
    for (const c of want.values()) {
      const sig = `${c.modifiedAt}|${c.unread}`;
      const had = this.lasts.get(c.id);
      if (had && had.sig === sig) continue;
      this.lasts.set(c.id, { ...had, sig });
      cx.spawn(async (cx) => {
        let last;
        try {
          last = lastMessage((await any.post(`/spaces/${c.space}/query`, lastMessageQuery(c.id)))?.records);
        } catch {
          // asked again on the row's next change
          if (this.lasts.get(c.id)?.sig === sig) this.lasts.set(c.id, { ...had, sig: null });
          return;
        }
        if (this.lasts.get(c.id)?.sig !== sig) return; // a newer answer is coming
        this.lasts.set(c.id, { sig, ...last });
        this.armTurn(cx);
        cx.notify();
      });
    }
  }

  // A render when the next collab becomes my turn, so its mark shows then.
  armTurn(cx) {
    const at = nextTurn(this.lasts.values(), this.live.me, Date.now());
    if (at === null || (this.turnAt !== null && this.turnAt <= at)) return;
    this.turnAt = at;
    cx.timer.after(Math.max(0, at - Date.now()) + 1000, (cx) => {
      if (this.turnAt !== at) return;
      this.turnAt = null;
      cx.notify();
      this.armTurn(cx);
    });
  }

  // herdr re-renders on a change of panes, tabs or focus. The block links
  // after such a render (side effects don't belong in render itself).
  watchHerdr(cx) {
    const f = focused();
    const sig = `${f?.tab}|${panes()
      .map((p) => `${p.pane}:${p.terminal ?? p.mod}:${p.tab}:${p.cwd ?? ""}`)
      .join(",")}`;
    if (sig === this.linkSig) return;
    this.linkSig = sig;
    cx.timer.after(0, (cx) => this.link(cx));
  }

  // Toasts and the badge, from the block only.
  tell(collabs, me) {
    const { asking, closed, next } = changes(this.seen, collabs, me);
    this.seen = next;
    for (const c of asking) {
      notify({
        title: "A collab asks you",
        body: `${c.name} (${this.live.name(c.requester)})`,
        level: "info",
        action: { name: "mod.open", args: { name: "collabs" } },
      });
    }
    for (const c of closed) notify({ title: `Collab ${c.status}`, body: c.name, level: "success" });
    const badge = this.view.asking.length ? String(this.view.asking.length) : null;
    if (badge !== this.badge) {
      this.badge = badge;
      setBadge(badge);
    }
  }

  async close() {
    if (this.pane) return this.pane.close();
    this.live.stop();
    if (this.part === "block" && this.badge) setBadge(null);
  }

  render(cx) {
    if (this.pane) return this.pane.render(cx);
    if (!checking()) this.live.healLater(cx);
    if (this.part === "block") this.watchHerdr(cx);
    return this.part === "block" ? this.renderBlock(cx) : this.renderInbox(cx);
  }

  // The animals of the agents of mine on collabs (their chat labels, "Claude
  // 🦊"), from any-agents' files on this computer: one found stays; one
  // not chosen yet (the agent hasn't read or written the collab) is looked
  // for again at most every ANIMAL_RETRY. An agent on another machine keeps
  // its icon: its files are there.
  loadAnimals(cx) {
    const now = Date.now();
    for (const e of this.entries) {
      const id = parseLink(e.link)?.id;
      if (e.remote || !e.sessionId || !id) continue;
      const key = `${id}|${e.sessionId}`;
      const had = this.animals.get(key);
      if (had && (had.animal || had.busy || now - had.at < ANIMAL_RETRY)) continue;
      this.animals.set(key, { animal: "", at: now, busy: true });
      cx.spawn(async (cx) => {
        let animal = "";
        try {
          animal = receiptAnimal(await readTextFile(receiptPath(`${home()}/.any-agents`, id, e.sessionId)));
        } catch {
          // not there yet
        }
        this.animals.set(key, { animal, at: Date.now(), busy: false });
        if (animal) cx.notify();
      });
    }
  }

  animalOf(e) {
    const id = parseLink(e.link)?.id;
    return (id && e.sessionId && this.animals.get(`${id}|${e.sessionId}`)?.animal) || "";
  }

  // The agents of mine on a collab, as their animals (the ones in the chat),
  // else their icons (as in the Agents list), with where they run on hover;
  // "agent" for one with neither.
  agentMarks(t, c) {
    const ps = panes();
    const ag = agents();
    const seen = new Set();
    const mine = this.entries.filter((e) => e.link === c.link && !seen.has(e.pane) && seen.add(e.pane));
    const tip = mine
      .map((e) => {
        const a = ag.find((x) => x.pane === e.pane);
        const name = [ps.find((p) => p.pane === e.pane)?.program?.name ?? "Agent", this.animalOf(e)].filter(Boolean).join(" ");
        return [name, a ? [a.space_name, a.tab_name].filter(Boolean).join(" / ") : ""].filter(Boolean).join(" · ");
      })
      .join("\n");
    const icons = mine.slice(0, ROW_AGENTS).map((e) => {
      const animal = this.animalOf(e);
      return animal ? div().flex_none().text_size(13).child(animal) : programIcon(ps.find((p) => p.pane === e.pane)?.program, 14, t);
    });
    return h_flex()
      .id(`collab-agents-${c.id}`)
      .flex_none()
      .gap(3)
      .items_center()
      .opacity(AGENT_OPACITY)
      .tooltip(tip)
      .when(icons.every(Boolean), (el) => el.children(icons))
      .when(!icons.every(Boolean), (el) => el.child(div().text_size(11).text_color(t.dim).child("agent")));
  }

  // The sidebar section, grouped like the Agents list: who asks me, what I
  // take part in, mine that closed with messages I haven't read, and
  // (folded) what nobody took.
  renderBlock() {
    const t = theme();
    const { asking, yours, unreadClosed, open } = this.view;
    const count = asking.length + yours.length;
    const now = Date.now();
    const tab = focused()?.tab;
    const heading = h_flex()
      .h(30)
      .flex_none()
      .mx(8)
      .mt(6)
      .px(8)
      .items_center()
      .justify_between()
      .text_size(11.5)
      .font_medium()
      .text_color(t.dim)
      .child(
        h_flex()
          .gap(6)
          .items_center()
          .child("Collabs")
          .when(count > 0, (el) => el.child(div().text_color(t.dim).opacity(0.8).child(String(count)))),
      )
      .child(
        h_flex()
          .id("collabs-inbox-open")
          .size(26)
          .flex_none()
          .items_center()
          .justify_center()
          .rounded(7)
          .text_color(t.dim)
          .hover((s) => s.bg(t.hover).text_color(t.foreground))
          .cursor_pointer()
          .tooltip("All collabs")
          .on_click(() => openInbox())
          .child("⋯"),
      );
    const row = (c) => {
      const agent = this.entries.find((e) => e.link === c.link);
      const here = this.entries.some((e) => e.link === c.link && e.tab === tab);
      const dot = t[STATUS_COLOR[c.status]] ?? t.dim;
      const last = this.lasts.get(c.id);
      const turn = turnSince(c, last, this.live.me, now);
      return h_flex()
        .id(`collab-row-${c.id}`)
        .h(30)
        .px(8)
        .gap(7)
        .rounded(7)
        .flex_none()
        .items_center()
        .cursor_pointer()
        .when(here, (el) => el.bg(t.selected))
        .hover((s) => s.bg(t.hover))
        .tooltip(c.name)
        .on_click(() => {
          // An agent of mine works on it: go to it, with the collab beside it
          // (back again if its pane was closed). Else it opens in a dialog,
          // and Put in pane there moves it into this tab's pane.
          if (agent) {
            showCollab(c.link, { tab: agent.tab, pane: agent.pane });
            run("pane.focus", { pane: agent.pane });
          } else openCollab(c.link);
        })
        .child(div().size(7).flex_none().rounded(4).bg(dot))
        .child(div().flex_1().min_w(0).truncate().text_color(t.foreground).child(c.name))
        .when(Boolean(agent), (el) => el.child(this.agentMarks(t, c)))
        .child(
          c.unread > 0
            ? div().flex_none().px(5).h(18).rounded(5).bg(t.accent + "26").text_size(10.5).font_semibold().text_color(t.accent).flex().items_center().child(`+${c.unread}`)
            : turn
              ? div()
                  .id(`collab-turn-${c.id}`)
                  .flex_none()
                  .text_size(11.5)
                  .text_color(t.blocked)
                  .tooltip(`${this.live.name(last.creator)} wrote ${ago(turn, now)} ago; no reply from you or your agents yet`)
                  .child(`↩ ${ago(turn, now)}`)
              : div().flex_none().text_size(11.5).text_color(t.dim).child(ago(c.modifiedAt, now)),
        );
    };
    const lists = { asking, yours, unreadClosed, open };
    const groups = GROUPS.flatMap((g) => {
      const items = lists[g.id];
      if (!items.length) return [];
      const isOpen = !this.folded.has(g.id);
      const header = h_flex()
        .id(`collab-group-${g.id}`)
        .mt(4)
        .h(26)
        .px(8)
        .gap(7)
        .flex_none()
        .items_center()
        .text_size(11.5)
        .text_color(t[g.color] ?? t.dim)
        .rounded(7)
        .hover((s) => s.bg(t.hover))
        .cursor_pointer()
        .on_click((_e, cx) => {
          if (isOpen) this.folded.add(g.id);
          else this.folded.delete(g.id);
          localStorage.setItem(FOLDED_KEY, JSON.stringify([...this.folded]));
          cx.notify();
        })
        .child(div().font_medium().truncate().child(g.label))
        .child(div().text_color(t.dim).child(String(items.length)))
        .child(div().flex_1())
        .when(!isOpen || g.id === "open", (el) => el.child(svg(`mods/workspace-chrome/chevron-${isOpen ? "down" : "right"}.svg`).size(13).text_color(t.dim)));
      return [header, ...(isOpen ? items.map(row) : [])];
    });
    return v_flex()
      .id("collabs-block")
      .size_full()
      .min_h(0)
      .text_size(13)
      .child(heading)
      .when(Boolean(this.live.error), (el) => el.child(div().px(16).text_size(12).child(errorLine(t, this.live, "block-error"))))
      .when(!this.live.error && this.live.ready && !groups.length, (el) => el.child(div().px(16).text_size(12).text_color(t.dim).child("No open collabs of yours.")))
      .child(v_flex().id("collabs-groups").flex_1().min_h(0).px(8).overflow_y_scrollbar().children(groups));
  }

  renderInbox() {
    const t = theme();
    const now = Date.now();
    const name = (id) => this.live.name(id);
    const query = this.filter?.value().trim() ?? "";
    const pick = (items) => (query ? items.filter((c) => collabMatches(c, query, name)) : items);
    const { asking, yours, open, others, closed } = Object.fromEntries(
      ["asking", "yours", "open", "others", "closed"].map((k) => [k, pick(this.view[k])]),
    );

    const row = (c) => {
      const waiting = waitingFor(c);
      const who = [name(c.requester), c.assignees.length ? "→ " + c.assignees.map(name).join(", ") : ""].filter(Boolean).join(" ");
      const meta = [OPEN.includes(c.status) ? "" : c.status, c.spaceName, who, ago(c.modifiedAt, now)].filter(Boolean).join(" · ");
      return v_flex()
        .id(`c-${c.id}`)
        .px(12)
        .py(7)
        .gap(2)
        .rounded(6)
        .cursor_pointer()
        .hover((s) => s.bg(t.hover))
        .on_click(() => {
          // As in the sidebar: to the tab of an agent of mine that works on
          // it, else a dialog over this one (Esc comes back here).
          const o = props()?.overlay;
          const at = agentAt(c.link);
          if (!at) return openCollab(c.link, o ?? null);
          showCollab(c.link, at);
          if (at.pane) run("pane.focus", { pane: at.pane });
          if (o) closeOverlay(o);
        })
        .child(
          h_flex()
            .gap(8)
            .items_center()
            .child(div().size(8).flex_none().rounded(4).bg(t[STATUS_COLOR[c.status]] ?? t.dim))
            .child(div().flex_1().min_w(0).truncate().text_size(13).text_color(t.foreground).child(c.name))
            .when(c.unread > 0, (el) =>
              el.child(div().flex_none().px(6).h(18).rounded(5).bg(t.accent + "26").text_size(10.5).font_semibold().text_color(t.accent).flex().items_center().child(`+${c.unread}`)),
            ),
        )
        .child(
          h_flex()
            .gap(8)
            .pl(16)
            .items_center()
            .text_size(11.5)
            .text_color(t.dim)
            .child(div().flex_1().min_w(0).truncate().child(meta))
            .when(waiting.length > 0, (el) => el.child(div().flex_none().text_color(t.working).child(`closing, waiting for ${waiting.map(name).join(", ")}`)))
            .child(
              div()
                .id(`any-${c.id}`)
                .flex_none()
                .text_color(t.muted)
                .cursor_pointer()
                .on_click((_e, cx) => {
                  cx.stop_propagation();
                  openUrl(c.link);
                })
                .child("Any"),
            )
            .when(Boolean(c.pr), (el) =>
              el.child(
                div()
                  .id(`pr-${c.id}`)
                  .flex_none()
                  .text_color(t.accent)
                  .cursor_pointer()
                  .on_click((_e, cx) => {
                    cx.stop_propagation();
                    openUrl(c.pr);
                  })
                  .child(prLabel(c.pr)),
              ),
            ),
        );
    };

    const section = (title, items, hint) =>
      v_flex()
        .gap(2)
        .child(
          h_flex()
            .px(12)
            .pt(10)
            .pb(4)
            .gap(6)
            .text_size(11)
            .font_semibold()
            .text_color(t.dim)
            .child(title.toUpperCase())
            .child(div().text_color(t.dim).child(String(items.length))),
        )
        .children(items.length ? items.map(row) : [div().px(12).py(4).text_size(12).text_color(t.dim).child(hint)]);

    // Unfiltered, the first three show even when empty (with a hint); a
    // filter shows only the sections with a match.
    const sections = [
      ["Asking you", asking, "Nothing addressed to you."],
      ["Yours", yours, "No open collabs of yours."],
      ["Nobody took", open, "No open collab without an assignee."],
      ["Assigned to others", others, null],
      ["Closed", closed, null],
    ].filter(([, items, hint]) => items.length || (!query && hint));
    const body = this.live.error
      ? [div().p(16).text_size(13).child(errorLine(t, this.live, "inbox-error"))]
      : !this.live.ready
        ? [div().p(16).text_size(13).text_color(t.dim).child("Loading collabs…")]
        : sections.length
          ? sections.map(([title, items, hint]) => section(title, items, hint))
          : [div().p(16).text_size(13).text_color(t.dim).child("No collab matches the filter.")];

    return v_flex()
      .id("collabs-inbox")
      .size_full()
      .bg(t.popover)
      .child(
        h_flex()
          .px(16)
          .h(44)
          .flex_none()
          .items_center()
          .border_b(1)
          .border_color(t.border)
          .child(div().flex_1().text_size(14).font_semibold().text_color(t.foreground).child("All collabs"))
          .child(
            div()
              .id("collabs-close")
              .px(8)
              .py(2)
              .rounded(5)
              .cursor_pointer()
              .text_size(12)
              .text_color(t.muted)
              .hover((s) => s.bg(t.hover))
              .on_click(() => {
                const o = props()?.overlay;
                if (o) closeOverlay(o);
              })
              .child("Close"),
          ),
      )
      .child(
        div()
          .px(12)
          .py(8)
          .flex_none()
          .border_b(1)
          .border_color(t.border)
          .child(Input.new(this.filter).h(30).px(10).items_center().rounded(6).border(1).border_color(t.input).bg(t.surface).text_color(t.foreground).text_size(12.5)),
      )
      .child(v_flex().id("collabs-list").flex_1().min_h(0).overflow_y_scrollbar().pb(12).children(body));
  }
}
