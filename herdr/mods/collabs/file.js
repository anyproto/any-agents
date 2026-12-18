// A collab attachment in a dialog: a preview where herdr can draw one
// (images; Markdown, rendered; a patch as the Changes panel draws it; other
// text in herdr's read-only editor, highlighted by its language) and Open
// in default app, or Show in Finder
// for a file the system may run when opened. Nothing opens by itself: a
// file with no preview (video, PDF, an archive) says so and waits for the
// button.
// props: { part: "file", space, collab: <collab id>, file: <file id>, addr, overlay }
//
// The file must be in the collab's own file list: a link in a message alone
// is never followed. A download goes to the app folder (image() reads only
// there), once per file id: a file id's content never changes.

import { div, svg, image } from "gpui-kit";
import { v_flex, h_flex, TextView, Editor, EditorState, Scrollbar, v_virtual_list } from "gpui-base";
import { props, theme, checking, exec, appHome, window, closeOverlay, settings, shared, setShared } from "herdr";
import { fileKind, editorLanguage, parseDiff, riskyFile, cacheName, fileSize } from "./model.js";
import { openFile, PREVIEW_MAX_KEY } from "./open.js";

const FILES_DIR = "data/collabs/files"; // in the app folder
const DOWNLOAD_TIMEOUT = 300000;
// The editor shows at most this much of a file, as the Files panel does.
const EDITOR_MAX = 400000;
// A diff row's height and a character's width, as the Changes panel sizes them.
const rowHeight = (size) => Math.ceil(size * 1.8);
const charWidth = (size) => size * 0.64;
const enc = encodeURIComponent;
const firstLine = (s) => String(s ?? "").trim().split("\n")[0];

export class FilePreview {
  init(cx) {
    this.p = props() ?? {};
    this.file = null; // { fileId, name, size, mime } from the collab's list
    this.kind = null; // fileKind
    this.text = null; // Markdown, rendered
    this.code = null; // EditorState: other text, read-only
    this.rows = null; // parseDiff's rows, for a patch
    this.longest = 0; // a diff's longest line, in characters
    this.imagePath = null; // app-relative, for image()
    this.status = "Loading…";
    this.busy = false;
    const { space, collab, file, addr } = this.p;
    if (checking() || !space || !collab || !file || !addr) return;
    cx.spawn(async (cx) => this.load(cx));
  }

  content() {
    return `http://${this.p.addr}/v1/spaces/${enc(this.p.space)}/files/${enc(this.p.file)}/content`;
  }

  async load(cx) {
    try {
      const r = await fetch(`http://${this.p.addr}/v1/spaces/${enc(this.p.space)}/files?objectId=${enc(this.p.collab)}`);
      if (!r.ok) throw new Error(`${r.status} ${firstLine(await r.text())}`);
      const f = ((await r.json())?.files ?? []).find((x) => x.fileId === this.p.file && x.objectId === this.p.collab);
      if (!f) {
        this.status = "This file isn't on this collab here yet: it may still be syncing.";
        cx.notify();
        return;
      }
      this.file = f;
      this.kind = fileKind(f);
      if (this.kind === "markdown" || this.kind === "code" || this.kind === "diff") {
        const res = await fetch(this.content());
        if (!res.ok) throw new Error(`${res.status} ${firstLine(await res.text())}`);
        const text = await res.text();
        if (this.kind === "markdown") this.text = text;
        else if (this.kind === "diff") {
          this.rows = parseDiff(text);
          this.longest = this.rows.reduce((n, r) => Math.max(n, r.text.length), 0);
        } else {
          // As the Files panel shows a file: the theme's colors, the app's font.
          const t = theme();
          const language = editorLanguage(f);
          this.code = EditorState.new({
            language,
            readonly: true,
            soft_wrap: language === "txt",
            value: text.length > EDITOR_MAX ? text.slice(0, EDITOR_MAX) + "\n… (shortened here: Open in default app shows all of it)" : text,
            syntax: { keyword: t.ansi5, string: t.ansi2, comment: t.dim, function: t.ansi4, type: t.ansi3, number: t.ansi1, constant: t.ansi6, boolean: t.ansi6 },
          });
        }
      } else if (this.kind === "image") {
        this.imagePath = await this.download();
      }
      this.status = "";
    } catch (e) {
      this.status = `Could not load it: ${firstLine(e?.message ?? e)}`;
    }
    cx.notify();
  }

  // The file in the app folder, downloaded once: data/collabs/files/<file
  // id>/<its name>. Complete downloads only: it is fetched to a .part file,
  // checked against the listed size, then renamed. Answers the app-relative
  // path.
  async download() {
    const f = this.file;
    const rel = `${FILES_DIR}/${f.fileId}/${cacheName(f.name)}`;
    const abs = `${appHome()}/${rel}`;
    if ((await exec("test", ["-f", abs]).catch(() => null))?.code === 0) return rel;
    const dir = abs.slice(0, abs.lastIndexOf("/"));
    await exec("mkdir", ["-p", dir]);
    const part = `${abs}.part`;
    const r = await exec("curl", ["-fsS", "--max-time", String(DOWNLOAD_TIMEOUT / 1000), "-o", part, "-w", "%{size_download}", this.content()], {
      timeout: DOWNLOAD_TIMEOUT + 10000,
    });
    if (r.code !== 0) {
      await exec("rm", ["-f", part]).catch(() => null);
      throw new Error(firstLine(r.stderr) || `curl exited with ${r.code}`);
    }
    if (Number(r.stdout.trim()) !== Number(f.size)) {
      await exec("rm", ["-f", part]).catch(() => null);
      throw new Error(`incomplete download: ${r.stdout.trim()} of ${f.size} bytes`);
    }
    const mv = await exec("mv", ["-f", part, abs]);
    if (mv.code !== 0) throw new Error(firstLine(mv.stderr) || "could not save it");
    return rel;
  }

  // Open in default app, or Show in Finder (the folder) for a risky file.
  openIt(cx) {
    if (!this.file || this.busy) return;
    this.busy = true;
    const reveal = riskyFile(this.file.name);
    this.status = reveal ? "Getting it to show in its folder…" : "Getting it to open…";
    cx.notify();
    cx.spawn(async (cx) => {
      try {
        const abs = `${appHome()}/${await this.download()}`;
        const mac = window()?.platform === "macos";
        const r = mac
          ? await exec("open", reveal ? ["-R", abs] : [abs])
          : await exec("xdg-open", [reveal ? abs.slice(0, abs.lastIndexOf("/")) : abs]);
        if (r.code !== 0) throw new Error(firstLine(r.stderr) || `exited with ${r.code}`);
        this.status = "";
      } catch (e) {
        this.status = `Could not open it: ${firstLine(e?.message ?? e)}`;
      }
      this.busy = false;
      cx.notify();
    });
  }

  close() {
    this.code?.release();
  }

  // Maximize or restore: herdr's dialogs keep their size, so this one
  // reopens at the other size (remembered for the next preview).
  toggleSize() {
    const { space, collab, file, addr, overlay } = props() ?? {};
    setShared(PREVIEW_MAX_KEY, !shared(PREVIEW_MAX_KEY));
    if (overlay) closeOverlay(overlay);
    openFile({ space, collab, file, addr });
  }

  // A diff row, as the Changes panel draws one.
  diffRow(row, t, size) {
    const { kind, number, text } = row;
    const height = rowHeight(size);
    if (kind === "@") return div().w_full().px(12).h(height).flex_none().truncate().bg(t.raised).text_color(t.dim).child(text);
    if (kind === "h") return div().w_full().px(12).h(height).flex_none().truncate().text_color(t.muted).font_medium().child(text);
    return h_flex()
      .w_full()
      .h(height)
      .flex_none()
      .gap(10)
      .when(kind === "+", (e) => e.bg(t.ansi2 + "18"))
      .when(kind === "-", (e) => e.bg(t.ansi1 + "18"))
      .child(div().w(this.gutter(size)).flex_none().text_right().text_color(t.dim).child(number === undefined ? "" : String(number)))
      .child(div().flex_1().min_w(0).truncate().child(text));
  }

  gutter(size) {
    const digits = String(this.rows.reduce((n, r) => Math.max(n, r.number ?? 0), 0)).length;
    return Math.ceil(Math.max(3, digits) * charWidth(size)) + 2;
  }

  render(cx) {
    const t = theme();
    const f = this.file;
    const reveal = f ? riskyFile(f.name) : false;
    const mac = window()?.platform === "macos";
    const openLabel = reveal ? (mac ? "Show in Finder" : "Show in folder") : "Open in default app";
    const button = (id) =>
      div()
        .id(id)
        .flex_none()
        .px(10)
        .py(4)
        .rounded(6)
        .text_size(12.5)
        .bg(t.raised)
        .text_color(this.busy ? t.dim : t.foreground)
        .when(!this.busy, (el) => el.cursor_pointer().hover((s) => s.bg(t.hover)))
        .tooltip(reveal ? "Opening this kind of file could run it: this shows it in its folder instead" : "Download it and open it with the app your system uses for it")
        .on_click((_e, cx) => this.openIt(cx))
        .child(openLabel);
    const head = h_flex()
      .flex_none()
      .px(16)
      .py(10)
      .gap(10)
      .items_center()
      .border_b(1)
      .border_color(t.border)
      .child(svg("mods/collabs/paperclip.svg").size(15).flex_none().text_color(t.muted))
      .child(
        v_flex()
          .flex_1()
          .min_w(0)
          .gap(1)
          .child(div().truncate().text_size(14).font_semibold().child(f?.name ?? "Attachment"))
          .child(div().truncate().text_size(11.5).text_color(t.dim).child(f ? [fileSize(f.size), f.mime].filter(Boolean).join(" · ") : "")),
      )
      .when(Boolean(f), (el) => el.child(button("file-open")))
      .child(
        h_flex()
          .id("file-size")
          .size(24)
          .flex_none()
          .items_center()
          .justify_center()
          .rounded(5)
          .text_color(t.dim)
          .cursor_pointer()
          .hover((s) => s.bg(t.hover).text_color(t.foreground))
          .tooltip(shared(PREVIEW_MAX_KEY) ? "Restore" : "Maximize")
          .on_click(() => this.toggleSize())
          .child(svg(`mods/collabs/${shared(PREVIEW_MAX_KEY) ? "minimize-2" : "maximize-2"}.svg`).size(13)),
      )
      .child(
        h_flex()
          .id("file-close")
          .size(24)
          .flex_none()
          .items_center()
          .justify_center()
          .rounded(5)
          .text_color(t.dim)
          .cursor_pointer()
          .hover((s) => s.bg(t.hover).text_color(t.foreground))
          .tooltip("Close (Esc)")
          .on_click(() => {
            const o = props()?.overlay;
            if (o) closeOverlay(o);
          })
          .child(svg("mods/pane/close.svg").size(13)),
      );
    const centered = (...kids) => v_flex().size_full().items_center().justify_center().gap(10).p(24).children(kids);
    let body;
    const font = settings();
    const mono = font?.font_family ?? "JetBrains Mono";
    const size = font?.font_size ?? 13;
    if (!f || (this.status && !this.text && !this.code && !this.rows && !this.imagePath)) {
      body = centered(div().text_size(13).text_color(this.status.startsWith("Could") ? t.blocked : t.muted).child(this.status || "Loading…"));
    } else if (this.kind === "image") {
      body = div().size_full().p(12).child(image(this.imagePath).size_full());
    } else if (this.kind === "markdown") {
      body = v_flex()
        .id("file-text")
        .size_full()
        .overflow_y_scrollbar()
        .px(18)
        .py(12)
        .child(TextView.markdown("file-text-view", this.text).raw_html(false).selectable(true));
    } else if (this.kind === "code" && this.code) {
      // edge to edge: the editor's own background and gutter fill the body
      body = Editor.new(this.code).font_family(mono).text_size(size).size_full();
    } else if (this.kind === "diff" && this.rows) {
      const rows = this.rows;
      body = div()
        .size_full()
        .relative()
        .font_family(mono)
        .text_size(size)
        .child(
          div()
            .id("file-diff-x")
            .size_full()
            .overflow_x_scrollbar()
            .child(
              div()
                .w_full()
                .min_w(Math.max(300, this.longest * charWidth(size) + this.gutter(size) + 30))
                .h_full()
                .child(
                  v_virtual_list("file-diff", rows.length, rowHeight(size), (i) => String(i), (range) =>
                    rows.slice(range.start, range.end).map((row) => this.diffRow(row, t, size)),
                  ).size_full(),
                ),
            ),
        )
        .child(Scrollbar.vertical("file-diff").viewport_from_layout().absolute().inset_0());
    } else {
      const video = String(f.mime ?? "").startsWith("video/");
      body = centered(
        div().text_size(14).text_color(t.foreground).child("No preview for this file"),
        div()
          .text_size(12)
          .text_color(t.muted)
          .child(video ? "herdr can't play video here." : reveal ? "Opening this kind of file could run it." : "herdr can't show this kind of file."),
        button("file-open-big"),
      );
    }
    return v_flex()
      .id("collab-file")
      .size_full()
      .bg(t.popover)
      .text_color(t.foreground)
      .child(head)
      .child(div().flex_1().min_h(0).child(body))
      .when(Boolean(f && this.status && (this.text || this.code || this.rows || this.imagePath || this.busy || this.status.startsWith("Could"))), (el) =>
        el.child(div().flex_none().px(16).py(6).border_t(1).border_color(t.border).text_size(12).text_color(this.status.startsWith("Could") ? t.blocked : t.dim).child(this.status)),
      );
  }
}
