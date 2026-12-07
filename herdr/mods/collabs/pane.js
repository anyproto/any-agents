// The collab pane: one or more collabs beside the agent working on them.
// props: { part: "pane", collabs: ["any://o/<space>/<id>", …] }
//
// Reads the collab row and its chat through subscriptions, the request body
// through the markdown endpoint. Writes go straight to the server as the
// user: a reply is a plain message (no agent label), a close, cancel or
// reopen posts the user's words and then sets the properties the way
// any-agents does.

import { div } from "gpui-kit";
import { v_flex, h_flex, InputState, Input, ScrollHandle, TextView } from "gpui-base";
import { props, theme, checking, exec, window, run, panes, focused, shared, setShared, settings, spaces, machines, home } from "herdr";
import { Live } from "./live.js";
import { decodeCollab, decodeSession, globalLink, waitingFor, prLabel, ago, parseLink, decisionPatch, decisionText, thread, reactionsOf, seenBy, agentLabel, shortTitle, spaceFor, toolName, tilde } from "./model.js";
import { chatQuery, rowQuery, collabSessionsQuery } from "./queries.js";
import { openJoin, startAgent, SHOW_KEY } from "./open.js";
import { findResumable } from "./resume.js";
import { errorLine } from "./ui.js";

const TABS_KEY = "collabs.tabs"; // published by the collabs block

const STATUS = {
  request: ["request", "working"],
  in_progress: ["in progress", "accent"],
  done: ["done", "done"],
  canceled: ["canceled", "idle"],
};
// Markdown text gets an explicit size: left to the markdown view's own
// default it would not follow herdr's zoom (cmd+/cmd-), unlike px sizes.
const MD_SIZE = 14;
// The request's height above the chat, dragged by the divider and shared by
// every collab pane.
const SPLIT_KEY = "collabs.split";
const SPLIT_MIN = 48;
// Chat only: the request folded away, shared by every collab pane.
const CHAT_ONLY_KEY = "collabs.chatOnly";
// { link, until }: a resumed agent is starting; every pane holds its Resume
// button back until the agent shows up beside the collab (or time runs out).
const RESUMING_KEY = "collabs.resuming";
const RESUME_WAIT = 20000;
// The chat counts as at its end this close to it: scrolling to the last
// message leaves the padding below it.
const END_SLACK = 16;
// After the user sends, the chat follows their message even if they had
// scrolled up, for this long.
const SENT_FOLLOW = 5000;

// A text color a little softer than c: c at 70%, or the theme's dim when c
// is not a plain #rrggbb.
const soften = (c, t) => (/^#[0-9a-f]{6}$/i.test(c ?? "") ? c + "b3" : t.dim);

function openUrl(url) {
  if (!url) return;
  exec(window()?.platform === "macos" ? "open" : "xdg-open", [url]).catch(() => {});
}

export class Pane {
  init(cx) {
    this.links = (props()?.collabs ?? []).filter((l) => parseLink(l));
    this.at = 0;
    this.live = new Live();
    this.rows = new Map();
    this.messages = new Map();
    this.subs = [];
    this.body = "";
    this.bodyFor = null;
    this.action = null; // "done" | "cancel" | "reopen" while asking for words
    this.busy = false;
    this.note = "";
    this.lastRead = null;
    this.sessionRows = new Map(); // my sessions on the shown collab
    this.resumable = null; // { session, argv } of the newest one this computer can resume
    this.resumeSig = null;
    this.scroll = ScrollHandle.new();
    this.end = true; // the chat shows its newest message, so it follows new ones
    this.below = 0; // messages that arrived below while scrolled up
    this.lastVer = ""; // the newest message's _ver.id
    this.sentAt = 0;
    this.checkingEnd = false;
    this.reply = InputState.new({ placeholder: "Reply as you (Enter sends)" });
    this.reply.on("submit", (_e, cx) => this.send(cx));
    this.words = InputState.new({ placeholder: "In your words: why" });
    this.words.on("submit", (_e, cx) => this.decide(cx));
    this.paneId = null;
    this.headerSent = null;
    this.names = new Map(); // link → collab title, for the picker
    this.lastShow = shared(SHOW_KEY)?.n ?? null; // a request older than this pane is not ours
    this.naming = false;
    this.split = Number(shared(SPLIT_KEY)) || 240;
    this.drag = null;
    if (checking() || !this.links.length) return;
    this.findPane();
    this.live.start(cx, (cx) => cx.notify(), { collabs: false, sessions: false, connected: (cx) => this.open(cx) });
  }

  // A click on a collab elsewhere (sidebar, inbox) asks this tab's pane to
  // show it: add it to the picker and select it. Called from render (shared
  // state re-renders every mod); the subscriptions move after the render.
  takeShow(cx) {
    const show = shared(SHOW_KEY);
    if (!show || show.n === this.lastShow) return;
    const tab = props()?.tab ?? panes().find((p) => p.pane === this.findPane())?.tab;
    if (show.tab !== tab || !parseLink(show.link)) return;
    this.lastShow = show.n;
    if (!this.links.includes(show.link)) this.links.push(show.link);
    const at = this.links.indexOf(show.link);
    if (at === this.at && this.collab) return;
    this.at = at;
    cx.timer.after(0, (cx) => this.open(cx));
  }

  // The titles of the collabs in the picker (the shown one comes with its row).
  loadNames(cx) {
    cx.spawn(async (cx) => {
      for (const l of this.links) {
        if (this.names.has(l)) continue;
        const t = parseLink(l);
        try {
          const r = await this.live.any.post(`/spaces/${t.space}/objects/query`, rowQuery(t.id));
          this.names.set(l, r?.records?.[0]?.any?.name ?? l);
        } catch {
          this.names.set(l, l);
        }
      }
      this.naming = false;
      cx.notify();
    });
  }

  // Collabs the agents of this tab joined since the pane opened. Called from
  // render: setShared re-renders every mod, so nothing polls. Only appends
  // to the picker; the shown collab and its subscriptions stay.
  syncLinks() {
    const tab = props()?.tab ?? panes().find((p) => p.pane === this.findPane())?.tab;
    for (const l of (shared(TABS_KEY) ?? {})[tab] ?? []) {
      if (parseLink(l) && !this.links.includes(l)) this.links.push(l);
    }
  }

  // herdr does not tell a pane mod its pane. A split focuses the new pane, so
  // right after opening it is the focused one; later (a restored pane), the
  // only collabs pane is taken, and with several none is.
  findPane() {
    if (this.paneId && panes().some((p) => p.pane === this.paneId)) return this.paneId;
    const tab = props()?.tab;
    if (tab) {
      const own = panes().filter((p) => p.mod === "collabs" && p.tab === tab);
      if (own.length === 1) return (this.paneId = own[0].pane);
    }
    const f = panes().find((p) => p.pane === focused()?.pane);
    if (f?.mod === "collabs") return (this.paneId = f.pane);
    const mine = panes().filter((p) => p.mod === "collabs");
    this.paneId = mine.length === 1 ? mine[0].pane : null;
    return this.paneId;
  }

  // The pane header: the state at a glance, e.g.
  // "Collab · by alex · in progress · 2 new · waiting for you".
  updateHeader() {
    const c = this.collab;
    if (!c || !this.findPane() || !this.reachable()) return;
    const name = (id) => (id === this.live.me ? "you" : this.live.name(id));
    const waiting = waitingFor(c);
    const text = [
      "Collab",
      c.requester ? `by ${name(c.requester)}` : "",
      (STATUS[c.status] ?? [c.status])[0],
      c.unread > 0 ? `${c.unread} new` : "",
      waiting.length ? `waiting for ${waiting.map(name).join(", ")}` : "",
    ]
      .filter(Boolean)
      .join(" · ");
    if (text === this.headerSent) return;
    this.headerSent = text;
    run("pane.rename", { pane: this.paneId, name: text });
  }

  // A pane in a space on another machine is renamed through that machine's
  // core: while it is unreachable the rename would only fail with a toast.
  reachable() {
    const tab = panes().find((p) => p.pane === this.paneId)?.tab;
    const machine = spaces().find((s) => (s.tabs ?? []).some((t) => t.id === tab))?.machine;
    return !machine || machines().find((m) => m.name === machine)?.layout === "ready";
  }

  get target() {
    return parseLink(this.links[this.at]);
  }

  get sp() {
    return this.live.space(this.target?.space);
  }

  get collab() {
    const row = this.rows.get(this.target?.id);
    return row && this.sp ? decodeCollab(row, this.sp) : null;
  }

  // Subscribes to the shown collab's row and chat.
  open(cx) {
    for (const h of this.subs) h.stop();
    this.subs = [];
    this.rows = new Map();
    this.messages = new Map();
    this.body = "";
    this.bodyFor = null;
    this.lastRead = null;
    this.sessionRows = new Map();
    this.resumable = null;
    this.resumeSig = null;
    this.end = true;
    this.below = 0;
    this.lastVer = "";
    const t = this.target;
    const sp = this.sp;
    if (!t || !sp) {
      this.note = "This collab's space is not set up in any-agents here.";
      cx.notify();
      return;
    }
    this.headerSent = null;
    this.live.loadMembers(cx, sp, (cx) => {
      this.updateHeader();
      cx.notify();
    });
    this.subs.push(
      this.live.follow(cx, `row:${t.id}`, `/spaces/${sp.id}/objects/query/subscribe`, rowQuery(t.id), this.rows, (cx) => {
        this.loadBody(cx);
        this.updateHeader();
        cx.notify();
      }),
    );
    this.subs.push(
      this.live.follow(cx, `chat:${t.id}`, `/spaces/${sp.id}/query/subscribe`, chatQuery(t.id), this.messages, (cx, event) => {
        if (event === "snapshot" && window()?.active) this.markRead(cx);
        this.chatChanged();
        cx.notify();
      }),
    );
    const st = this.live.st;
    const sessions = st?.session && collabSessionsQuery(st.session, globalLink(t.space, t.id));
    if (sessions) {
      this.subs.push(
        this.live.follow(cx, `sessions:${t.id}`, `/spaces/${st.privateId}/objects/query/subscribe`, sessions, this.sessionRows, (cx) =>
          this.checkResume(cx),
        ),
      );
    }
  }

  // Which of my sessions on this collab can be resumed here. Session pages
  // change on every prompt; the files are looked at again only when the
  // sessions themselves change.
  checkResume(cx) {
    const sessions = [...this.sessionRows.values()].map((r) => decodeSession(r, this.live.st.session));
    const sig = sessions.map((s) => `${s.id}:${s.sessionId}:${s.cwd}`).join(",");
    if (sig === this.resumeSig) return;
    this.resumeSig = sig;
    cx.spawn(async (cx) => {
      const r = await findResumable(sessions);
      if (sig !== this.resumeSig) return;
      this.resumable = r;
      cx.notify();
    });
  }

  // The session may still run in its terminal though its page says it ended
  // (the page can fall out of step): then there is nothing to resume.
  running(s) {
    return Boolean(s.terminal) && panes().some((p) => p.terminal === s.terminal && (p.app || p.status || p.program?.agent));
  }

  // True while an agent of mine works on the collab in herdr, or a resumed
  // one is starting.
  agentOn(link) {
    if (Object.values(shared(TABS_KEY) ?? {}).some((links) => links.includes(link))) return true;
    const r = shared(RESUMING_KEY);
    return r?.link === link && r.until > Date.now();
  }

  // Starts the agent's session again in its folder, in a new tab with the
  // collab pane beside it.
  resume(cx) {
    const r = this.resumable;
    const c = this.collab;
    if (!r || !c || this.agentOn(c.link)) return;
    const s = r.session;
    const until = Date.now() + RESUME_WAIT;
    setShared(RESUMING_KEY, { link: c.link, until });
    cx.timer.after(RESUME_WAIT, () => {
      if (shared(RESUMING_KEY)?.until === until) setShared(RESUMING_KEY, null);
    });
    cx.spawn(async (cx) => {
      try {
        await startAgent(cx, { space: spaceFor(spaces(), s.cwd, home()), folder: s.cwd, argv: r.argv, name: shortTitle(c.name), link: c.link });
      } catch (e) {
        this.note = `Could not resume: ${e?.message ?? e}`;
        setShared(RESUMING_KEY, null);
        cx.notify();
      }
    });
  }

  // The request body, fetched again when the collab changes.
  loadBody(cx) {
    const c = this.collab;
    if (!c || this.bodyFor === c.modifiedAt) return;
    this.bodyFor = c.modifiedAt;
    const sp = this.sp;
    cx.spawn(async (cx) => {
      try {
        const r = await this.live.any.get(`/spaces/${sp.id}/objects/${c.id}/editor/editor_blocks/markdown`);
        this.body = r?.content ?? "";
      } catch (e) {
        this.body = `_Could not read the request: ${e?.message ?? e}_`;
      }
      cx.notify();
    });
  }

  // The chat changed: it follows new messages while it shows its end (and
  // for a moment after the user sent one); scrolled up, it stays where the
  // user is and counts what arrived below.
  chatChanged() {
    const msgs = thread(this.messages.values());
    const first = !this.lastVer;
    const fresh = msgs.filter((m) => (m._ver?.id ?? "") > this.lastVer).length;
    const newest = msgs[msgs.length - 1]?._ver?.id ?? "";
    if (newest > this.lastVer) this.lastVer = newest;
    if (first || this.end || Date.now() - this.sentAt < SENT_FOLLOW) this.toEnd();
    else this.below += fresh;
  }

  // Scrolls to the end marker after the last message: GPUI reveals a child
  // taller than the chat from its top, so a long last message would stop
  // the scroll at its start.
  toEnd() {
    this.scroll.scroll_to_item(Math.max(1, this.messages.size));
    this.end = true;
    this.below = 0;
  }

  // Whether the chat shows its end, from the last layout; true before one.
  atEnd() {
    const vh = this.scroll.viewport_size().height;
    if (!vh) return true;
    return this.scroll.offset().y + vh >= this.scroll.content_size().height - END_SLACK;
  }

  // The user scrolled (the wheel, or the scrollbar let go): where the chat
  // is shows after the next layout, so it is looked at a moment later.
  scrolled(cx) {
    if (this.checkingEnd) return;
    this.checkingEnd = true;
    cx.timer.after(80, (cx) => {
      this.checkingEnd = false;
      const end = this.atEnd();
      if (end === this.end) return;
      this.end = end;
      if (end) this.below = 0;
      cx.notify();
    });
  }

  // Marks the chat read up to its newest message, in the user's account.
  markRead(cx) {
    const sp = this.sp;
    const t = this.target;
    const msgs = thread(this.messages.values());
    const last = msgs[msgs.length - 1];
    if (!sp || !t || !last || this.lastRead === last.id || !msgs.some((m) => m.unread)) return;
    this.lastRead = last.id;
    cx.spawn(async () => {
      try {
        await this.live.any.post(`/spaces/${sp.id}/objects/${t.id}/chat/messages/${last.id}/read`);
      } catch {
        this.lastRead = null;
      }
    });
  }

  send(cx) {
    const text = this.reply.value().trim();
    const sp = this.sp;
    const t = this.target;
    if (!text || !sp || !t || this.busy) return;
    this.busy = true;
    this.sentAt = Date.now();
    cx.spawn(async (cx) => {
      try {
        await this.live.any.post(`/spaces/${sp.id}/objects/${t.id}/chat/messages`, { text });
        this.reply.set_value("");
        this.note = "";
        this.markRead(cx);
      } catch (e) {
        this.note = `Not sent: ${e?.message ?? e}`;
      }
      this.busy = false;
      cx.notify();
    });
  }

  ask(action, cx) {
    this.action = this.action === action ? null : action;
    this.words.set_value("");
    if (this.action) this.words.focus();
    cx.notify();
  }

  // Close, cancel or reopen on the user's decision, in their words.
  decide(cx) {
    const words = this.words.value().trim();
    const c = this.collab;
    const sp = this.sp;
    const action = this.action;
    if (!words || !c || !sp || !action || this.busy) return;
    this.busy = true;
    cx.spawn(async (cx) => {
      try {
        await this.live.any.post(`/spaces/${sp.id}/objects/${c.id}/chat/messages`, { text: decisionText(action, words) });
        await this.live.any.post(`/spaces/${sp.id}/properties/${c.id}/set/${sp.type}`, { patch: decisionPatch(sp, c, action) });
        this.action = null;
        this.note = "";
      } catch (e) {
        this.note = `Failed: ${e?.message ?? e}`;
      }
      this.busy = false;
      cx.notify();
    });
  }

  link(url, cx) {
    const target = parseLink(url);
    if (target && this.live.space(target.space)) {
      const i = this.links.indexOf(url);
      if (i >= 0) this.at = i;
      else {
        this.links.push(url);
        this.at = this.links.length - 1;
      }
      this.open(cx);
      return;
    }
    openUrl(url);
  }

  close() {
    for (const h of this.subs) h.stop();
    this.live.stop();
  }

  render(cx) {
    const t = theme();
    const root = v_flex()
      .id("collab-pane")
      .size_full()
      .bg(t.background)
      .text_color(t.foreground)
      .on_mouse_down("left", (_e, cx) => {
        if (window()?.active) this.markRead(cx);
      });
    if (!checking()) {
      this.live.healLater(cx);
      this.syncLinks();
      this.takeShow(cx);
      if (this.live.any && !this.naming && this.links.some((l) => !this.names.has(l))) {
        this.naming = true;
        cx.timer.after(0, (cx) => this.loadNames(cx));
      }
    }
    if (!this.links.length) return root.child(div().p(16).text_color(t.muted).child("No collab to show."));
    const c = this.collab;
    const error = this.live.error || (!c && this.note);
    if (!c) {
      return root.child(
        div()
          .p(16)
          .text_size(13)
          .text_color(t.muted)
          .child(this.live.error ? errorLine(t, this.live, "pane-error") : error || "Loading…"),
      );
    }
    return root
      .when(this.links.length > 1, (el) => el.child(this.renderPicker(t)))
      .child(this.renderHead(t, c))
      // The request above, the chat below, each scrolling on its own; the
      // divider between them drags.
      .when(Boolean(this.body) && !shared(CHAT_ONLY_KEY), (el) =>
        el
          .child(div().flex_none().w_full().h(this.split).min_h(0).overflow_hidden().child(this.renderBody(t, c)))
          .child(this.renderDivider(t)),
      )
      .child(
        div()
          .id("chat-area")
          .relative()
          .flex_1()
          .min_h(0)
          .w_full()
          .overflow_hidden()
          .on_scroll_wheel((_e, cx) => this.scrolled(cx))
          .on_mouse_up("left", (_e, cx) => this.scrolled(cx))
          .child(this.renderChat(t))
          .when(!this.end, (el) => el.child(this.renderToEnd(t))),
      )
      .child(this.renderFoot(t, c));
  }

  renderPicker(t) {
    return h_flex()
      .id("collab-picker")
      .flex_none()
      .gap(4)
      .px(8)
      .py(6)
      .flex_wrap()
      .border_b(1)
      .border_color(t.border)
      .children(
        this.links.map((l, i) =>
          div()
            .id(`pick-${i}`)
            .flex_none()
            .px(8)
            .py(2)
            .rounded(5)
            .text_size(11.5)
            .cursor_pointer()
            .bg(i === this.at ? t.selected : t.background)
            .text_color(i === this.at ? t.foreground : t.muted)
            .hover((s) => s.bg(t.hover))
            .on_click((_e, cx) => {
              this.at = i;
              this.open(cx);
            })
            .max_w(260)
            .truncate()
            .tooltip(this.names.get(l) ?? l)
            .child(this.names.get(l) ?? "…"),
        ),
      );
  }

  renderHead(t, c) {
    const name = (id) => (id === this.live.me ? "you" : this.live.name(id));
    const [label, color] = STATUS[c.status] ?? [c.status, "dim"];
    const waiting = waitingFor(c);
    const linkChip = (id, text, url) =>
      div().id(id).flex_none().text_color(t.accent).cursor_pointer().on_click(() => openUrl(url)).child(text);
    return v_flex()
      .id("collab-head")
      .flex_none()
      .gap(6)
      .px(14)
      .py(10)
      .border_b(1)
      .border_color(t.border)
      .child(div().text_size(17).font_semibold().child(c.name))
      .child(
        h_flex()
          .gap(8)
          .items_center()
          .text_size(11.5)
          .text_color(t.dim)
          .child(div().flex_none().px(6).h(18).rounded(5).bg(t[color] + "26").text_color(t[color]).font_semibold().flex().items_center().child(label))
          .child(div().flex_1().min_w(0).truncate().child([c.spaceName, `${name(c.requester)} → ${c.assignees.map(name).join(", ") || "nobody yet"}`, ago(c.modifiedAt, Date.now())].join(" · "))),
      )
      .child(
        h_flex()
          .gap(10)
          .text_size(11.5)
          .when(waiting.length > 0, (el) => el.child(div().text_color(t.working).child(`closing, waiting for ${waiting.map(name).join(", ")}`)))
          .when(Boolean(c.pr), (el) => el.child(linkChip("head-pr", prLabel(c.pr), c.pr)))
          .child(linkChip("head-any", "Open in Any", c.link))
          .child(div().flex_1())
          .when(Boolean(this.body), (el) =>
            el.child(
              div()
                .id("head-chat-only")
                .flex_none()
                .text_color(t.muted)
                .cursor_pointer()
                .hover((s) => s.text_color(t.foreground))
                .on_click(() => setShared(CHAT_ONLY_KEY, !shared(CHAT_ONLY_KEY)))
                .child(shared(CHAT_ONLY_KEY) ? "Show request" : "Hide request"),
            ),
          ),
      );
  }

  renderDivider(t) {
    const zoom = () => settings()?.zoom || 1;
    return div()
      .id("collab-divider")
      .flex_none()
      .w_full()
      .h(7)
      .flex()
      .items_center()
      .cursor_row_resize()
      .on_mouse_down("left", (e) => {
        this.drag = { y: e.position.y, from: this.split };
      })
      .on_window_mouse_move((e, cx) => {
        if (!this.drag) return;
        if (e.pressed_button !== "left") {
          this.drag = null;
          return;
        }
        this.split = Math.max(SPLIT_MIN, Math.round(this.drag.from + (e.position.y - this.drag.y) / zoom()));
        cx.notify();
      })
      .on_window_mouse_up("left", () => {
        if (!this.drag) return;
        this.drag = null;
        setShared(SPLIT_KEY, this.split);
      })
      .child(div().w_full().h(1).bg(this.drag ? t.accent : t.border));
  }

  renderBody(t, c) {
    return v_flex()
      .id("collab-body")
      .size_full()
      .overflow_y_scrollbar()
      .px(14)
      .py(8)
      .child(
        div()
          .text_size(MD_SIZE)
          .child(
            TextView.markdown(`body-${c.id}`, this.body)
              .raw_html(false)
              .selectable(true)
              .on_link_click((url, cx) => this.link(url, cx)),
          ),
      );
  }

  renderChat(t) {
    const now = Date.now();
    const msgs = thread(this.messages.values());
    return v_flex()
      .id("collab-chat")
      .size_full()
      .overflow_y_scrollbar()
      .track_scroll(this.scroll)
      .px(14)
      .py(8)
      .gap(10)
      .children(
        msgs.length
          ? msgs.map((m) => {
              const human = !m.agent?.name;
              const mine = m.creator === this.live.me;
              // "Roma via Claude 🐪": the member first, the agent after.
              const { who, via } = human ? { who: mine ? "You" : this.live.name(m.creator), via: "" } : agentLabel(m.agent.name);
              const at = m.createdAt?.$date ? Date.parse(m.createdAt.$date) : 0;
              const rx = reactionsOf(m);
              return v_flex()
                .id(`m-${m.id}`)
                .gap(3)
                .pl(8)
                .border_l(2)
                .border_color(human ? t.accent : m.unread ? t.working : t.border)
                .child(
                  h_flex()
                    .gap(6)
                    .text_size(11.5)
                    .child(div().font_semibold().text_color(human ? t.accent : t.muted).child(who))
                    .when(Boolean(via), (el) => el.child(div().ml(-2).text_color(soften(t.muted, t)).child(`via ${via}`)))
                    .child(div().text_color(t.dim).child(ago(at, now)))
                    .when(Boolean(m.unread), (el) => el.child(div().text_color(t.working).child("new")))
                    .when(rx.length > 0, (el) =>
                      el.child(
                        h_flex()
                          .id(`rx-${m.id}`)
                          .gap(3)
                          .items_center()
                          .tooltip(seenBy(rx, (id) => this.live.name(id)))
                          .child(div().text_color(t.accent).font_semibold().child("✓"))
                          .children(rx.map((r) => div().child(r.by.length > 1 ? `${r.emoji}${r.by.length}` : r.emoji))),
                      ),
                    ),
                )
                .child(
                  div()
                    .text_size(MD_SIZE)
                    .child(
                      TextView.markdown(`mt-${m.id}`, m.text ?? "")
                        .raw_html(false)
                        .selectable(true)
                        .on_link_click((url, cx) => this.link(url, cx)),
                    ),
                );
            })
          : [div().text_size(12).text_color(t.dim).child("No messages yet.")],
      )
      // The end marker toEnd scrolls to: the child after the last message.
      .child(div().id("chat-end").flex_none().w_full().h(0));
  }

  // The round button over the chat's bottom right corner while it is
  // scrolled up, with how many messages arrived below.
  renderToEnd(t) {
    return div()
      .absolute()
      .right(14)
      .bottom(10)
      .child(
        div()
          .id("chat-to-end")
          .relative()
          .size(30)
          .rounded(15)
          .flex()
          .items_center()
          .justify_center()
          .cursor_pointer()
          .bg(t.raised)
          .border(1)
          .border_color(t.border)
          .text_color(t.foreground)
          .text_size(15)
          .hover((s) => s.bg(t.hover))
          .tooltip(this.below ? `${this.below} new below` : "Scroll to the newest message")
          .on_click((_e, cx) => {
            this.toEnd();
            if (window()?.active) this.markRead(cx);
            cx.notify();
          })
          .child("↓")
          .when(this.below > 0, (el) =>
            el.child(
              div()
                .absolute()
                .top(-6)
                .right(-6)
                .min_w(16)
                .h(16)
                .px(4)
                .rounded(8)
                .flex()
                .items_center()
                .justify_center()
                .bg(t.accent)
                .text_color(t.background)
                .text_size(10)
                .font_semibold()
                .child(String(this.below)),
            ),
          ),
      );
  }

  renderFoot(t, c) {
    const closed = c.status === "done" || c.status === "canceled";
    const r = !closed && this.resumable && !this.agentOn(c.link) && !this.running(this.resumable.session) ? this.resumable : null;
    const strong = (id, onClick, accent) =>
      div()
        .id(id)
        .flex_none()
        .px(8)
        .py(3)
        .rounded(5)
        .text_size(11.5)
        .cursor_pointer()
        .bg(accent ? t.accent + "33" : t.raised)
        .text_color(t.foreground)
        .hover((s) => s.bg(t.hover))
        .on_click(onClick);
    const button = (id, text, action) =>
      div()
        .id(id)
        .flex_none()
        .px(8)
        .py(3)
        .rounded(5)
        .text_size(11.5)
        .cursor_pointer()
        .bg(this.action === action ? t.selected : t.raised)
        .text_color(t.foreground)
        .hover((s) => s.bg(t.hover))
        .on_click((_e, cx) => this.ask(action, cx))
        .child(text);
    const field = (state, id) =>
      Input.new(state).h(30).px(10).items_center().rounded(6).border(1).border_color(t.input).bg(t.surface).text_color(t.foreground).text_size(12.5);
    return v_flex()
      .flex_none()
      .gap(6)
      .px(14)
      .py(8)
      .border_t(1)
      .border_color(t.border)
      .child(field(this.reply, "reply"))
      .child(
        h_flex()
          .gap(6)
          .items_center()
          .when(Boolean(r), (el) =>
            el.child(
              strong("act-resume", (_e, cx) => this.resume(cx), true)
                .tooltip(`${toolName(r.session.tool)} session in ${tilde(r.session.cwd, home())}, last active ${ago(r.session.modifiedAt, Date.now())} ago`)
                .child(`Resume ${toolName(r.session.tool)}`),
            ),
          )
          .when(!closed, (el) =>
            el
              .child(strong("act-join", () => openJoin(c.link), !r).child("Join…"))
              .child(button("act-done", "Close…", "done"))
              .child(button("act-cancel", "Cancel…", "cancel")),
          )
          .when(closed, (el) => el.child(button("act-reopen", "Reopen…", "reopen")))
          .child(div().flex_1())
          .when(Boolean(this.note), (el) => el.child(div().text_size(11.5).text_color(t.blocked).truncate().child(this.note))),
      )
      .when(Boolean(this.live.error), (el) => el.child(div().text_size(11.5).child(errorLine(t, this.live, "foot-error"))))
      .when(Boolean(this.action), (el) =>
        el.child(
          v_flex()
            .gap(4)
            .child(
              div()
                .text_size(11.5)
                .text_color(t.muted)
                .child(
                  { done: "Close this collab on your decision", cancel: "Cancel this collab on your decision", reopen: "Reopen this collab" }[this.action] +
                    ". Enter posts your words as you, then changes its status.",
                ),
            )
            .child(field(this.words, "words")),
        ),
      );
  }
}
