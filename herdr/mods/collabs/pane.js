// The collab pane: one or more collabs beside the agent working on them.
// props: { part: "pane", collabs: ["any://o/<space>/<id>", …] }
//
// Reads the collab row and its chat through subscriptions, the request body
// through the markdown endpoint. Writes go straight to the server as the
// user: a reply is a plain message (no agent label), a close, cancel or
// reopen posts the user's words and then sets the properties the way
// any-agents does.

import { div, svg, PathBuilder, Background } from "gpui-kit";
import { v_flex, h_flex, InputState, Input, ScrollHandle, TextView } from "gpui-base";
import { props, theme, checking, exec, window, run, panes, focused, shared, setShared, settings, spaces, machines, home, closeOverlay, pickFiles } from "herdr";
import { Live } from "./live.js";
import { decodeCollab, decodeSession, globalLink, sameTab, sessionTerminal, waitingFor, prLabel, ago, parseLink, decisionPatch, decisionText, thread, reactionsOf, seenBy, agentLabel, isLong, foldCode, pinFor, CHAT_PAD, CHAT_GAP, PIN_H, PIN_TOP, topOf, anchorFor, bodyHeight, SPLIT_MIN, DIVIDER_H, closeTab, authorColors, authorPalette, shortTitle, spaceFor, toolName, tilde, attachmentIds, attachmentCards, fileSize } from "./model.js";
import { chatQuery, rowQuery, collabSessionsQuery } from "./queries.js";
import { openJoin, openCollab, openFile, startAgent, showCollab, SHOW_KEY, closedIn, setClosed } from "./open.js";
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
// The request's last lines fade out over this much while more is below.
const BODY_FADE = 40;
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
// How often the shown collab's file list is asked for again while a message
// names a file it lacks.
const FILES_EVERY = 5000;
// A chat message takes at most this many files (the any server's limit).
const ATTACH_MAX = 32;
const UPLOAD_TIMEOUT = 600000;
// A long message folds to this height, its last FADE_H px fading out.
const FOLDED_H = 160;
const FADE_H = 48;
// A big message is laid out before its markdown is parsed (that runs in the
// background), so "short" is only provisional this long after its first
// measure; a long one in that time still folds it.
const FOLD_SETTLE = 2000;
// While the chat scrolls, where it is gets read once a frame, until it has
// stood still this long (and no button is held on it).
const WATCH_MS = 16;
const WATCH_IDLE = 200;
// The fade's shape: the whole layer it fills.
const RECT = () => PathBuilder.fill().move_to("0%", "0%").line_to("100%", "0%").line_to("100%", "100%").line_to("0%", "100%").close().build();

// A text color a little softer than c: c at 70%, or the theme's dim when c
// is not a plain #rrggbb.
const soften = (c, t) => (/^#[0-9a-f]{6}$/i.test(c ?? "") ? c + "b3" : t.dim);

// How far a scroll area is scrolled. GPUI adds a wheel's delta to the offset
// at once and clamps it only at the next layout, so between the two a wheel
// past the end reads as scrolled further than the content allows (and an
// area with nothing to scroll as scrolled at all); clamp it as layout will.
function scrolledY(h) {
  return Math.min(h.offset().y, Math.max(0, h.content_size().height - h.viewport_size().height));
}

// A path's last part: the name a file is attached under.
const baseName = (path) => String(path ?? "").replace(/[\\/]+$/, "").split(/[\\/]/).pop() || "file";

function openUrl(url) {
  if (!url) return;
  exec(window()?.platform === "macos" ? "open" : "xdg-open", [url]).catch(() => {});
}

export class Pane {
  // dialog: a collab shown in a dialog (openCollab), not in a tab's pane: no
  // picker, nothing taken from the tab, the pane's title left alone.
  init(cx, dialog = false) {
    this.dialog = dialog;
    // The collabs it opened with, but those closed here since (see the end).
    const opened = (props()?.collabs ?? []).filter((l) => parseLink(l));
    const closed = dialog ? [] : closedIn(props()?.tab);
    this.links = opened.filter((l) => !closed.includes(l));
    this.at = 0;
    this.attached = new Set(); // links this tab's agents took part in while the pane was open
    this.bodyOpen = new Map(); // link → whether its request shows, where it has a choice of its own (requestShown)
    this.files = new Map(); // file id → { fileId, name, size, mime }: the shown collab's attachments (loadFiles)
    this.pending = []; // absolute paths of the files the next reply attaches
    this.uploaded = new Map(); // path → its card, uploaded for a reply that wasn't posted yet
    this.filesAt = 0; // when the list was last asked for
    this.hoverPick = -1; // the picker entry under the pointer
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
    this.sizes = new Map(); // message id → { msg, body } heights, logical px
    this.folds = new Map(); // message id → "short" | "fold" | "open", settled once measured
    this.codeOpen = new Set(); // "<message id>/<k>" of opened long code blocks
    this.pin = null; // { index, y } of the pinned header last drawn
    this.watch = null; // the scroll watch's timer, while it runs
    this.watchY = -1;
    this.watchAt = 0;
    this.held = false; // a button is down on the chat (a scrollbar drag)
    this.anchorY = null; // where jump's zero-height child sits, while it scrolls there
    this.anchorAt = 0;
    this.bodyScroll = ScrollHandle.new();
    this.bodyNat = null; // the request's natural height, logical px
    this.space = 0; // the height the request, the divider and the chat share
    this.bodyShown = 0; // the request's height as last drawn
    this.bodyMore = false; // the request has more below where it is scrolled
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
    // With the collabs of this tab's agents; when everything was closed
    // here, the ones it opened with (a pane always shows one).
    if (!checking() && !dialog) this.syncLinks();
    if (!this.links.length) this.links = opened;
    if (checking() || !this.links.length) return;
    if (!dialog) this.findPane();
    this.live.start(cx, (cx) => cx.notify(), { collabs: false, sessions: false, connected: (cx) => this.open(cx) });
  }

  // A click on a collab elsewhere (sidebar, inbox) asks this tab's pane to
  // show it: add it to the picker and select it. Called from render (shared
  // state re-renders every mod); the subscriptions move after the render.
  takeShow(cx) {
    const show = shared(SHOW_KEY);
    if (!show || show.n === this.lastShow) return;
    if (!sameTab(show.tab, this.tabId()) || !parseLink(show.link)) return;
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

  // Collabs the agents of this tab joined since the pane opened, but those
  // closed here. Called from render: setShared re-renders every mod, so
  // nothing polls. Only appends to the picker; the shown collab and its
  // subscriptions stay.
  syncLinks() {
    const tab = this.tabId();
    const closed = closedIn(tab);
    for (const [t, links] of Object.entries(shared(TABS_KEY) ?? {})) {
      if (!sameTab(t, tab)) continue;
      for (const l of links) {
        if (!parseLink(l)) continue;
        this.attached.add(l);
        if (!this.links.includes(l) && !closed.includes(l)) this.links.push(l);
      }
    }
  }

  // A collab in the picker that none of this tab's agents took part in
  // (put here from a dialog): its entry has an eye.
  viewed(l) {
    return !this.dialog && !this.attached.has(l);
  }

  // The herdr tab this pane is in.
  tabId() {
    return props()?.tab ?? panes().find((p) => p.pane === this.findPane())?.tab;
  }

  // Closes collab i of the picker (never the last one): it stays closed in
  // this tab until it is opened here again (sidebar, inbox, a link).
  closePick(i, cx) {
    if (this.links.length < 2 || !this.links[i]) return;
    setClosed(this.tabId(), this.links[i], true);
    const r = closeTab(this.links, this.at, i);
    this.links = r.links;
    this.at = r.at;
    this.hoverPick = -1;
    if (r.moved) this.open(cx);
    cx.notify();
  }

  // herdr does not tell a pane mod its pane. A split focuses the new pane, so
  // right after opening it is the focused one; later (a restored pane), the
  // only collabs pane is taken, and with several none is.
  findPane() {
    if (this.paneId && panes().some((p) => p.pane === this.paneId)) return this.paneId;
    const tab = props()?.tab;
    if (tab) {
      const own = panes().filter((p) => p.mod === "collabs" && sameTab(p.tab, tab));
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
    if (this.dialog) return;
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
    this.pin = null;
    this.bodyNat = null;
    this.bodyMore = false;
    this.bodyScroll.scroll_to_item(0);
    this.files = new Map();
    this.filesAt = 0;
    if (this.uploadedFor !== this.links[this.at]) {
      this.pending = [];
      this.uploaded = new Map();
      this.uploadedFor = this.links[this.at];
    }
    const t = this.target;
    const sp = this.sp;
    if (!t || !sp) {
      this.note = "This collab's space is not set up in any-agents here.";
      cx.notify();
      return;
    }
    this.headerSent = null;
    this.loadFiles(cx);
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
        if (event === "snapshot") this.chatOpened(globalLink(t.space, t.id));
        if (event === "snapshot" && window()?.active) this.markRead(cx);
        this.chatChanged(cx);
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

  // The shown collab's files (names, sizes, types): the collab's own list,
  // which is what says a file is the collab's. Asked again at most every
  // FILES_EVERY while a message names one it lacks (still syncing here).
  loadFiles(cx) {
    const t = this.target;
    const any = this.live.any;
    if (!t || !any || Date.now() - this.filesAt < FILES_EVERY) return;
    this.filesAt = Date.now();
    cx.spawn(async (cx) => {
      try {
        const r = await any.get(`/spaces/${encodeURIComponent(t.space)}/files?objectId=${encodeURIComponent(t.id)}`);
        if (this.target?.id !== t.id) return;
        const files = new Map();
        for (const f of r?.files ?? []) if (f.objectId === t.id && f.fileId && !f.variantOf) files.set(f.fileId, f);
        this.files = files;
        cx.notify();
      } catch {
        // asked again with the next message that names a file
      }
    });
  }

  // An attachment's preview dialog (file.js).
  openAttachment(fileId) {
    const t = this.target;
    if (!t || !this.files.has(fileId) || !this.live.any) return;
    openFile({ space: t.space, collab: t.id, file: fileId, addr: this.live.any.addr });
  }

  // A message's files, under its text: a chip each (name, size); one the
  // collab's list doesn't have yet reads as syncing and doesn't open.
  renderFiles(t, m, ids) {
    return h_flex()
      .flex_wrap()
      .gap(6)
      .pt(2)
      .children(
        ids.map((id, i) => {
          const f = this.files.get(id);
          return h_flex()
            .id(`mfile-${m.id}-${i}`)
            .max_w(320)
            .px(8)
            .py(3)
            .gap(6)
            .items_center()
            .rounded(6)
            .border(1)
            .border_color(t.border)
            .text_size(12)
            .when(Boolean(f), (el) => el.cursor_pointer().hover((s) => s.bg(t.hover)).tooltip(`${f.name}\nPreview, or open it`).on_click(() => this.openAttachment(id)))
            .child(svg("mods/collabs/paperclip.svg").size(12).flex_none().text_color(t.muted))
            .child(div().min_w(0).truncate().text_color(f ? t.foreground : t.dim).child(f ? f.name : "a file, still syncing"))
            .when(Boolean(f), (el) => el.child(div().flex_none().text_color(t.dim).child(fileSize(f.size))));
        }),
      );
  }

  // The files the next reply attaches: a chip each, × takes it off.
  renderPending(t) {
    return h_flex()
      .flex_wrap()
      .gap(6)
      .children(
        this.pending.map((path, i) =>
          h_flex()
            .id(`pending-${i}`)
            .max_w(300)
            .pl(8)
            .pr(3)
            .py(2)
            .gap(5)
            .items_center()
            .rounded(6)
            .border(1)
            .border_color(t.border)
            .text_size(12)
            .tooltip(path)
            .child(svg("mods/collabs/paperclip.svg").size(12).flex_none().text_color(t.muted))
            .child(div().min_w(0).truncate().child(baseName(path)))
            .child(
              h_flex()
                .id(`pending-x-${i}`)
                .size(16)
                .flex_none()
                .items_center()
                .justify_center()
                .rounded(4)
                .text_color(t.dim)
                .cursor_pointer()
                .hover((s) => s.bg(t.hover).text_color(t.foreground))
                .tooltip("Don't attach")
                .on_click((_e, cx) => {
                  cx.stop_propagation();
                  this.removeAttachment(path, cx);
                })
                .child(svg("mods/pane/close.svg").size(10)),
            ),
        ),
      );
  }

  // Whether a collab's request shows. In a dialog, and for a collab whose
  // chat was empty when it opened, it starts shown and Hide request there
  // is that collab's own choice (bodyOpen); elsewhere the remembered switch
  // (CHAT_ONLY_KEY) decides, for every pane.
  requestShown(link) {
    const own = this.bodyOpen.get(link);
    if (own !== undefined) return own;
    return this.dialog || !shared(CHAT_ONLY_KEY);
  }

  toggleRequest(link) {
    if (this.dialog || this.bodyOpen.has(link)) this.bodyOpen.set(link, !this.requestShown(link));
    else setShared(CHAT_ONLY_KEY, !shared(CHAT_ONLY_KEY));
  }

  // The chat's first answer: an empty one shows the request, and keeps it
  // shown when messages come (until Hide request).
  chatOpened(link) {
    if (this.messages.size === 0 && !this.bodyOpen.has(link)) this.bodyOpen.set(link, true);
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
    const t = sessionTerminal(s, machines());
    return Boolean(t) && panes().some((p) => p.terminal === t && (p.app || p.status || p.program?.agent));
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
        if (this.dialog) this.closeDialog();
      } catch (e) {
        this.note = `Could not resume: ${e?.message ?? e}`;
        setShared(RESUMING_KEY, null);
        cx.notify();
      }
    });
  }

  // Put in pane: the dialog's collab goes to the collab pane of the tab
  // under the dialog (added to its picker, or a new pane), and the dialog
  // closes.
  putInPane() {
    const link = this.links[this.at];
    if (!link) return;
    showCollab(link, props()?.tab ? { tab: props().tab } : null);
    this.closeDialog();
  }

  // Closes the dialog, and the overlay it was opened from.
  closeDialog() {
    const p = props();
    if (p?.under) closeOverlay(p.under);
    if (p?.overlay) closeOverlay(p.overlay);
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
  chatChanged(cx) {
    const msgs = thread(this.messages.values());
    // A message naming a file the list doesn't have yet (it came with it).
    const space = this.target?.space;
    if (msgs.some((m) => attachmentIds(m, space).some((id) => !this.files.has(id)))) this.loadFiles(cx);
    const first = !this.lastVer;
    const fresh = msgs.filter((m) => (m._ver?.id ?? "") > this.lastVer).length;
    const newest = msgs[msgs.length - 1]?._ver?.id ?? "";
    if (newest > this.lastVer) this.lastVer = newest;
    if (first || this.end || Date.now() - this.sentAt < SENT_FOLLOW) this.toEnd(cx);
    else this.below += fresh;
  }

  // Scrolls to the end marker after the last message: GPUI reveals a child
  // taller than the chat from its top, so a long last message would stop
  // the scroll at its start.
  toEnd(cx) {
    this.scroll.scroll_to_item(Math.max(1, this.messages.size));
    this.end = true;
    this.below = 0;
    if (cx) this.watchScroll(cx);
  }

  // Scrolls message i's header just past where the pinned header takes it
  // over, so it lands pinned (its text where the header's was, the chevrons
  // there for the next press), and leaves following the end.
  // GPUI scrolls a plain area only to a child, by the smallest scroll, which
  // would leave a message below at the bottom edge, or not move to one in
  // view; so a zero-height child is put where that scroll lands the chat
  // (see anchorFor) and scrolled to, after the last child.
  jump(i, cx) {
    const msgs = thread(this.messages.values());
    if (i < 0 || i >= msgs.length) return;
    const s = this.scroll;
    const top = topOf(msgs.map((m) => this.sizes.get(m.id)?.msg), i);
    if (top === null) s.scroll_to_item(i);
    else {
      const a = anchorFor(top - PIN_TOP + 2, scrolledY(s), s.viewport_size().height, s.content_size().height);
      if (a !== null) {
        this.anchorY = a;
        this.anchorAt = Date.now();
        s.scroll_to_item(msgs.length + 1);
      }
    }
    this.end = false;
    this.watchScroll(cx);
    cx.notify();
  }

  // Whether the chat shows its end, from the last layout; true before one.
  atEnd() {
    const vh = this.scroll.viewport_size().height;
    if (!vh) return true;
    return scrolledY(this.scroll) + vh >= this.scroll.content_size().height - END_SLACK;
  }

  // The chat scrolls or is about to (the wheel, a scrollbar drag, a jump):
  // where it is shows only after a layout, so it is read once a frame until
  // it stands still, and the pane redraws when the pinned header or the end
  // state changes.
  watchScroll(cx) {
    this.watchAt = Date.now();
    this.watchY = null; // look at least once more
    if (this.watch) return;
    this.watch = cx.timer.every(WATCH_MS, (cx) => {
      const y = `${scrolledY(this.scroll)}/${scrolledY(this.bodyScroll)}`;
      if (y !== this.watchY) {
        this.watchY = y;
        this.watchAt = Date.now();
        if (this.settle()) cx.notify();
      }
      // jump's child has done its work once the next frame has scrolled.
      if (this.anchorY !== null && Date.now() - this.anchorAt > 150) {
        this.anchorY = null;
        cx.notify();
      } else if (!this.held && Date.now() - this.watchAt > WATCH_IDLE) {
        this.watch.cancel();
        this.watch = null;
      }
    });
  }

  // Works out the pinned header, the end state and whether the request has
  // more below, from the last layout; true when any changed.
  settle() {
    const msgs = thread(this.messages.values());
    const pin = pinFor(msgs.map((m) => this.sizes.get(m.id)?.msg), scrolledY(this.scroll));
    const end = this.atEnd();
    const b = this.bodyScroll;
    const more = scrolledY(b) + b.viewport_size().height < b.content_size().height - 2;
    const same = (a, b) => (!a && !b) || (a && b && a.index === b.index && Math.round(a.y) === Math.round(b.y));
    if (same(pin, this.pin) && end === this.end && more === this.bodyMore) return false;
    this.pin = pin;
    this.bodyMore = more;
    if (end !== this.end) {
      this.end = end;
      if (end) this.below = 0;
    }
    return true;
  }

  // A message's height ("msg") or its body's natural height ("body") came
  // from layout, in window px. Body heights from a real width settle whether
  // the message folds: a long one folds it, a short one may still turn long
  // for FOLD_SETTLE after the first (its markdown still parsing). After that
  // nothing refolds, so nothing shrinks while it is read.
  sized(id, kind, size, cx) {
    const zoom = Number(settings()?.zoom) || 1;
    const s = this.sizes.get(id) ?? {};
    s[kind] = size.height / zoom;
    this.sizes.set(id, s);
    if (kind === "body" && size.width / zoom >= 100) {
      s.at ??= Date.now();
      const fold = this.folds.get(id);
      if (!fold || (fold === "short" && Date.now() - s.at < FOLD_SETTLE)) {
        const long = isLong(s.body, this.scroll.viewport_size().height);
        this.folds.set(id, long ? "fold" : "short");
        if (long) return cx.notify();
      }
    }
    if (kind === "msg" && this.settle()) cx.notify();
  }

  // Show more / Show less on message i.
  toggleFold(m, i, cx) {
    const open = this.folds.get(m.id) === "fold";
    this.folds.set(m.id, open ? "open" : "fold");
    // Folding a message read from its middle brings its start back.
    if (!open && this.pin?.index === i) this.jump(i, cx);
    cx.notify();
  }

  // A message I posted counts as unread on my account until read is marked:
  // marked up to it at once, by the id the post answered with (it hasn't
  // come back through the chat's subscription yet).
  markPosted(space, collab, posted) {
    const id = posted?.recordIds?.[0];
    if (!id) return;
    this.lastRead = id;
    this.live.any
      .post(`/spaces/${space}/objects/${collab}/chat/messages/${id}/read`)
      .catch(() => {
        if (this.lastRead === id) this.lastRead = null;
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
    const files = [...this.pending];
    if ((!text && !files.length) || !sp || !t || this.busy) return;
    this.busy = true;
    this.sentAt = Date.now();
    cx.spawn(async (cx) => {
      try {
        const cards = [];
        for (const [i, path] of files.entries()) {
          if (!this.uploaded.has(path)) {
            this.note = `Attaching ${files.length > 1 ? `${i + 1} of ${files.length}: ` : ""}${baseName(path)}…`;
            cx.notify();
            this.uploaded.set(path, await this.upload(sp.id, t.id, path));
          }
          cards.push(this.uploaded.get(path));
        }
        const body = { text };
        if (cards.length) body.attachments = attachmentCards(cards);
        const posted = await this.live.any.post(`/spaces/${sp.id}/objects/${t.id}/chat/messages`, body);
        this.markPosted(sp.id, t.id, posted);
        this.reply.set_value("");
        this.pending = [];
        this.uploaded = new Map();
        this.note = "";
      } catch (e) {
        this.note = `Not sent: ${e?.message ?? e}`;
      }
      this.busy = false;
      cx.notify();
    });
  }

  // Uploads one file to the collab (the raw file as the body; the server
  // tells its type from the bytes and the name) and answers its card.
  // Through curl: a mod reads no binary files.
  async upload(space, collab, path) {
    const name = baseName(path);
    const url = `http://${this.live.any.addr}/v1/spaces/${encodeURIComponent(space)}/objects/${encodeURIComponent(collab)}/files?name=${encodeURIComponent(name)}`;
    const r = await exec("curl", ["-sS", "-X", "POST", "-T", path, "--max-time", String(UPLOAD_TIMEOUT / 1000), "-w", "\n%{http_code}", url], {
      timeout: UPLOAD_TIMEOUT + 10000,
    });
    const out = r.stdout ?? "";
    const cut = out.lastIndexOf("\n");
    const code = Number(out.slice(cut + 1));
    const reply = out.slice(0, cut);
    if (r.code !== 0 || code < 200 || code >= 300) {
      let why = (r.stderr || "").trim().split("\n")[0];
      try {
        why = JSON.parse(reply)?.error?.message || JSON.parse(reply)?.message || why || reply;
      } catch {
        why = why || reply.slice(0, 200) || `HTTP ${code}`;
      }
      throw new Error(`${name}: ${why}`);
    }
    const fileId = JSON.parse(reply)?.fileId;
    if (!fileId) throw new Error(`${name}: the server gave no file id`);
    return { type: "file", link: `any://f/${space}/${fileId}` };
  }

  // Files for the next reply: from the picker or dropped on the pane.
  // Folders and files already there are left out; ATTACH_MAX at most.
  addAttachments(paths, cx) {
    cx.spawn(async (cx) => {
      let skipped = 0;
      for (const path of paths ?? []) {
        if (this.pending.includes(path)) continue;
        if (this.pending.length >= ATTACH_MAX) {
          this.note = `A message takes at most ${ATTACH_MAX} files.`;
          break;
        }
        let isFile = false;
        try {
          isFile = (await exec("test", ["-f", path])).code === 0;
        } catch {
          // can't tell: left out
        }
        if (isFile) this.pending.push(path);
        else skipped++;
      }
      if (skipped) this.note = skipped === 1 ? "Only files can be attached, not folders." : `${skipped} were not files and were left out.`;
      cx.notify();
    });
  }

  pickAttachments(cx) {
    cx.spawn(async (cx) => {
      let paths = null;
      try {
        paths = await pickFiles({ prompt: "Attach", multiple: true });
      } catch {
        // no picker here
      }
      if (paths?.length) this.addAttachments(paths, cx);
    });
  }

  removeAttachment(path, cx) {
    this.pending = this.pending.filter((p) => p !== path);
    this.uploaded.delete(path);
    cx.notify();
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
        const posted = await this.live.any.post(`/spaces/${sp.id}/objects/${c.id}/chat/messages`, { text: decisionText(action, words) });
        this.markPosted(sp.id, c.id, posted);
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
    if (url.startsWith("collab-fold:")) {
      const key = url.slice("collab-fold:".length);
      if (!this.codeOpen.delete(key)) this.codeOpen.add(key);
      cx.notify();
      return;
    }
    const target = parseLink(url);
    if (target && this.live.space(target.space)) {
      const i = this.links.indexOf(url);
      if (i >= 0) this.at = i;
      else if (this.dialog) {
        // A dialog shows the linked collab in its place.
        this.links = [url];
        this.at = 0;
      } else {
        // Another collab: in a dialog, as from the sidebar.
        openCollab(url);
        return;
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
      .on_drop((event, cx) => this.addAttachments(event?.paths, cx))
      .on_mouse_down("left", (_e, cx) => {
        if (window()?.active) this.markRead(cx);
      });
    if (!checking()) {
      this.live.healLater(cx);
      if (!this.dialog) {
        this.syncLinks();
        this.takeShow(cx);
      }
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
    const msgs = thread(this.messages.values());
    const pinned = this.pin ? msgs[this.pin.index] : null;
    const withBody = Boolean(this.body) && this.requestShown(c.link);
    this.bodyShown = bodyHeight(this.bodyNat, this.split, this.space, msgs.length > 0);
    return root
      // The row of names: for several collabs, or one with an eye.
      .when(this.links.length > 1 || this.links.some((l) => this.viewed(l)), (el) => el.child(this.renderPicker(t)))
      .child(this.renderHead(t, c))
      .child(
        // The request above, the chat below, each scrolling on its own; the
        // divider between them drags while there are messages.
        v_flex()
          .id("collab-mid")
          .flex_1()
          .min_h(0)
          .w_full()
          .on_size_change((size, cx) => {
            const h = Math.round(size.height / (Number(settings()?.zoom) || 1));
            if (h === this.space) return;
            this.space = h;
            cx.notify();
          })
          .when(withBody, (el) => el.child(this.renderBody(t, c)).child(this.renderDivider(t, msgs.length > 0)))
          .child(this.renderChatArea(t, msgs, pinned)),
      )
      .child(this.renderFoot(t, c));
  }

  // The chat, with the pinned header and the scroll-down button over it.
  renderChatArea(t, msgs, pinned) {
    return div()
      .id("chat-area")
      .relative()
      .flex_1()
      .min_h(0)
      .w_full()
      .overflow_hidden()
      .on_scroll_wheel((_e, cx) => this.watchScroll(cx))
      .on_mouse_down("left", (_e, cx) => {
        this.held = true;
        this.watchScroll(cx);
      })
      .on_mouse_up("left", (_e, cx) => {
        this.held = false;
        this.watchScroll(cx);
      })
      .child(this.renderChat(t, msgs))
      .when(Boolean(pinned), (el) => el.child(this.renderPin(t, pinned, this.pin.index, msgs.length, this.pin.y)))
      .when(!this.end, (el) => el.child(this.renderToEnd(t)));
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
      .children(this.links.map((l, i) => this.renderPick(t, l, i)));
  }

  // One collab of the picker: a click shows it, its × (on the shown one and
  // under the pointer) or a middle click closes it. One none of this tab's
  // agents took part in has an eye.
  renderPick(t, l, i) {
    const on = i === this.at;
    const viewed = this.viewed(l);
    return h_flex()
      .id(`pick-${i}`)
      .flex_none()
      .max_w(260)
      .items_center()
      .gap(2)
      .pl(8)
      .pr(3)
      .py(2)
      .rounded(5)
      .text_size(11.5)
      .cursor_pointer()
      .bg(on ? t.selected : t.background)
      .text_color(on ? t.foreground : t.muted)
      .hover((s) => s.bg(t.hover))
      .on_hover((hovered, cx) => {
        const v = hovered ? i : this.hoverPick === i ? -1 : this.hoverPick;
        if (v === this.hoverPick) return;
        this.hoverPick = v;
        cx.notify();
      })
      .on_click((_e, cx) => {
        this.at = i;
        this.open(cx);
      })
      .on_mouse_up("middle", (_e, cx) => this.closePick(i, cx))
      .tooltip(viewed ? `${this.names.get(l) ?? l}\nNot attached to this tab's agents: put here to read.` : this.names.get(l) ?? l)
      .when(viewed, (el) => el.child(svg("mods/collabs/eye.svg").size(12).flex_none().mr(2).text_color(on ? t.muted : t.dim)))
      .child(div().min_w(0).truncate().child(this.names.get(l) ?? "…"))
      .child(
        h_flex()
          .id(`pick-x-${i}`)
          .size(16)
          .flex_none()
          .items_center()
          .justify_center()
          .rounded(4)
          .text_color(t.dim)
          .hover((s) => s.bg(t.border).text_color(t.foreground))
          .when(!on && this.hoverPick !== i, (el) => el.invisible())
          .tooltip("Close")
          .on_click((_e, cx) => {
            cx.stop_propagation();
            this.closePick(i, cx);
          })
          .child(svg("mods/pane/close.svg").size(11)),
      );
  }

  // An icon button of the dialog's title row (Put in pane, Close).
  headButton(t, id, icon, tip, act) {
    return h_flex()
      .id(id)
      .size(24)
      .flex_none()
      .items_center()
      .justify_center()
      .rounded(5)
      .text_color(t.dim)
      .cursor_pointer()
      .hover((s) => s.bg(t.hover).text_color(t.foreground))
      .tooltip(tip)
      .on_click(() => act())
      .child(svg(icon).size(14));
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
      .child(
        h_flex()
          .gap(8)
          .items_start()
          .child(div().flex_1().min_w(0).text_size(17).font_semibold().child(c.name))
          .when(this.dialog, (el) =>
            el
              .child(this.headButton(t, "head-put", "mods/collabs/panel-right.svg", "Put in pane: show it in this tab's collab pane, beside your terminals", () => this.putInPane()))
              .child(this.headButton(t, "dialog-close", "mods/pane/close.svg", "Close (Esc)", () => this.closeDialog())),
          ),
      )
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
                .on_click((_e, cx) => {
                  this.toggleRequest(c.link);
                  cx.notify();
                })
                .child(this.requestShown(c.link) ? "Hide request" : "Show request"),
            ),
          ),
      );
  }

  // The line under the request. With messages it drags the request's
  // height, from the height it is drawn at; with none the request sizes
  // itself and the line stays put.
  renderDivider(t, drags) {
    const zoom = () => settings()?.zoom || 1;
    const line = div().w_full().h(1).bg(this.drag ? t.accent : t.border);
    if (!drags) return div().id("collab-divider").flex_none().w_full().h(DIVIDER_H).child(line);
    return div()
      .id("collab-divider")
      .flex_none()
      .w_full()
      .h(DIVIDER_H)
      .cursor_row_resize()
      .on_mouse_down("left", (e) => {
        this.drag = { y: e.position.y, from: this.bodyShown };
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
      .child(line);
  }

  // The request on its own panel: the theme's canvas, padded inside, its
  // last lines fading out while there is more below.
  renderBody(t, c) {
    const bg = t.canvas || t.background;
    const clear = /^#[0-9a-f]{6}$/i.test(bg ?? "") ? bg + "00" : bg;
    return div()
      .id("collab-body-box")
      .flex_none()
      .relative()
      .w_full()
      .h(this.bodyShown)
      .overflow_hidden()
      .bg(bg)
      .child(
        v_flex()
          .id("collab-body")
          .size_full()
          .overflow_y_scrollbar()
          .track_scroll(this.bodyScroll)
          .on_scroll_wheel((_e, cx) => this.watchScroll(cx))
          .child(
            div()
              .id("collab-body-in")
              .flex_none()
              .w_full()
              .px(16)
              .py(12)
              .text_size(MD_SIZE)
              .on_size_change((size, cx) => {
                const h = Math.round(size.height / (Number(settings()?.zoom) || 1));
                if (h !== this.bodyNat) {
                  this.bodyNat = h;
                  cx.notify();
                }
                this.watchScroll(cx);
              })
              .child(
                TextView.markdown(`body-${c.id}`, this.body)
                  .raw_html(false)
                  .selectable(true)
                  .on_link_click((url, cx) => this.link(url, cx)),
              ),
          ),
      )
      .when(this.bodyMore, (el) =>
        el.child(
          globalThis.window
            .paint_path(RECT(), Background.linear_gradient(180, clear, bg))
            .absolute()
            .left(0)
            .right(10)
            .bottom(0)
            .h(BODY_FADE),
        ),
      );
  }

  // A message's header: who, via which agent, when, and who read it. `key`
  // keeps element ids apart between the message and the pinned copy.
  renderWho(t, m, now, key) {
    const human = !m.agent?.name;
    const mine = m.creator === this.live.me;
    // "Alex via Claude 🐪": the member first, the agent after.
    const { who, via } = human ? { who: mine ? "You" : this.live.name(m.creator), via: "" } : agentLabel(m.agent.name);
    const at = m.createdAt?.$date ? Date.parse(m.createdAt.$date) : 0;
    const rx = reactionsOf(m);
    return h_flex()
      .gap(6)
      .min_w(0)
      .text_size(11.5)
      .child(div().font_semibold().text_color(human ? t.accent : t.muted).child(who))
      .when(Boolean(via), (el) => el.child(div().ml(-2).text_color(soften(t.muted, t)).child(`via ${via}`)))
      .child(div().text_color(t.dim).child(ago(at, now)))
      .when(Boolean(m.unread), (el) => el.child(div().text_color(t.working).child("new")))
      .when(rx.length > 0, (el) =>
        el.child(
          h_flex()
            .id(`${key}rx-${m.id}`)
            .gap(3)
            .items_center()
            .tooltip(seenBy(rx, (id) => this.live.name(id)))
            .child(div().text_color(t.accent).font_semibold().child("✓"))
            .children(rx.map((r) => div().child(r.by.length > 1 ? `${r.emoji}${r.by.length}` : r.emoji))),
        ),
      );
  }

  // The left bar's color: the account's own, from renderChat's last list
  // (see authorColors), so a member and their agents share it; the user's
  // own is the accent.
  barColor(t, m) {
    return t[this.hues?.get(m.creator ?? "")] || t.accent;
  }

  renderChat(t, msgs) {
    const now = Date.now();
    const bg = t.background;
    const clear = /^#[0-9a-f]{6}$/i.test(bg ?? "") ? bg + "00" : bg;
    this.hues = authorColors(msgs, this.live.me, authorPalette(t));
    return v_flex()
      .id("collab-chat")
      .size_full()
      .overflow_y_scrollbar()
      .track_scroll(this.scroll)
      .px(14)
      .py(CHAT_PAD)
      .gap(CHAT_GAP)
      .children(
        msgs.length
          ? msgs.map((m, i) => {
              const fold = this.folds.get(m.id);
              const folded = fold === "fold";
              return v_flex()
                .id(`m-${m.id}`)
                .gap(3)
                .pl(8)
                .border_l(2)
                .border_color(this.barColor(t, m))
                .on_size_change((size, cx) => this.sized(m.id, "msg", size, cx))
                .child(this.renderWho(t, m, now, ""))
                .child(
                  // The body at its natural height, clipped while folded.
                  v_flex()
                    .id(`mc-${m.id}`)
                    .relative()
                    .overflow_hidden()
                    .when(folded, (el) => el.h(FOLDED_H))
                    .child(
                      div()
                        .id(`mb-${m.id}`)
                        .flex_none()
                        .w_full()
                        .text_size(MD_SIZE)
                        .on_size_change((size, cx) => this.sized(m.id, "body", size, cx))
                        .child(
                          TextView.markdown(`mt-${m.id}`, foldCode(m.text ?? "", m.id, this.codeOpen))
                            .raw_html(false)
                            .selectable(true)
                            .on_link_click((url, cx) => this.link(url, cx)),
                        ),
                    )
                    .when(folded, (el) =>
                      el.child(
                        globalThis.window
                          .paint_path(RECT(), Background.linear_gradient(180, clear, bg))
                          .absolute()
                          .left(0)
                          .right(0)
                          .bottom(0)
                          .h(FADE_H),
                      ),
                    ),
                )
                .when(fold === "fold" || fold === "open", (el) =>
                  el.child(
                    div()
                      .id(`mf-${m.id}`)
                      .text_size(12)
                      .text_color(t.accent)
                      .cursor_pointer()
                      .hover((s) => s.text_color(t.foreground))
                      .on_click((_e, cx) => this.toggleFold(m, i, cx))
                      .child(folded ? "Show more" : "Show less"),
                  ),
                )
                // its files, last: under a folded text too
                .when(attachmentIds(m, this.target?.space).length > 0, (el) => el.child(this.renderFiles(t, m, attachmentIds(m, this.target?.space))));
            })
          : [div().text_size(12).text_color(t.dim).child("No messages yet.")],
      )
      // The end marker toEnd scrolls to: the child after the last message.
      .child(div().id("chat-end").flex_none().w_full().h(0))
      // jump's marker, after it.
      .when(this.anchorY !== null, (el) => el.child(div().id("chat-anchor").absolute().top(this.anchorY).left(0).w(1).h(0)));
  }

  // The header of the message the chat's top is in, pinned over the chat
  // once the message's own header reaches PIN_TOP from the top: its text and
  // its colored line start PIN_TOP down, where the header's were, so nothing
  // moves as it takes over. The next message pushes it up (y <= 0). The
  // header goes to the message's start; the chevrons to the one before and
  // after. They sit apart from the header so they never shift its line.
  renderPin(t, m, i, n, y) {
    const arrow = (id, icon, to, tip) =>
      div()
        .id(id)
        .size(20)
        .rounded(4)
        .flex()
        .items_center()
        .justify_center()
        .cursor_pointer()
        .hover((s) => s.bg(t.hover))
        .tooltip(tip)
        .on_click((_e, cx) => this.jump(to, cx))
        .child(svg(icon).size(14).text_color(t.muted));
    return div()
      .absolute()
      .top(y)
      .left(0)
      .right(10)
      .h(PIN_H)
      .bg(t.background)
      .border_b(1)
      .border_color(t.border)
      .child(div().absolute().left(14).top(PIN_TOP).bottom(0).w(2).bg(this.barColor(t, m)))
      .child(
        v_flex()
          .id("pin-who")
          .absolute()
          .top(0)
          .bottom(0)
          .left(14)
          .right(72)
          .pt(PIN_TOP)
          .pl(10)
          .overflow_hidden()
          .cursor_pointer()
          .tooltip("Go to the start of this message")
          .on_click((_e, cx) => this.jump(i, cx))
          .child(this.renderWho(t, m, Date.now(), "pin-")),
      )
      .child(
        h_flex()
          .absolute()
          .top(0)
          .bottom(0)
          .right(4)
          .items_center()
          .gap(2)
          .child(div().mr(2).text_size(11).text_color(t.dim).child(`${i + 1}/${n}`))
          .when(i > 0, (el) => el.child(arrow("pin-prev", "mods/collabs/chevron-up.svg", i - 1, "Previous message")))
          .when(i < n - 1, (el) => el.child(arrow("pin-next", "mods/workspace-chrome/chevron-down.svg", i + 1, "Next message"))),
      );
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
    // With an agent of mine already on the collab here, joining means adding
    // another, so the button says so and is not the main action.
    const on = this.agentOn(c.link);
    const r = !closed && this.resumable && !on && !this.running(this.resumable.session) ? this.resumable : null;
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
      .when(this.pending.length > 0, (el) => el.child(this.renderPending(t)))
      .child(
        h_flex()
          .gap(6)
          .items_center()
          .child(div().flex_1().min_w(0).child(field(this.reply, "reply")))
          .child(
            h_flex()
              .id("reply-attach")
              .size(30)
              .flex_none()
              .items_center()
              .justify_center()
              .rounded(6)
              .text_color(t.muted)
              .cursor_pointer()
              .hover((s) => s.bg(t.hover).text_color(t.foreground))
              .tooltip("Attach files (or drop them here)")
              .on_click((_e, cx) => this.pickAttachments(cx))
              .child(svg("mods/collabs/paperclip.svg").size(15)),
          ),
      )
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
              .child(
                strong("act-join", () => openJoin(c.link, this.dialog ? [props()?.overlay, props()?.under].filter(Boolean) : []), !r && !on)
                  .when(on, (el) => el.tooltip("Start another agent on this collab"))
                  .child(on ? "Add agent…" : "Join…"),
              )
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
