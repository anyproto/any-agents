// A collab attachment in a dialog: a preview where herdr can draw one
// (images, Markdown, other text) and Open in default app, or Show in Finder
// for a file the system may run when opened. Nothing opens by itself: a
// file with no preview (video, PDF, an archive) says so and waits for the
// button.
// props: { part: "file", space, collab: <collab id>, file: <file id>, addr, overlay }
//
// The file must be in the collab's own file list: a link in a message alone
// is never followed. A download goes to the app folder (image() reads only
// there), once per file id: a file id's content never changes.

import { div, svg, image } from "gpui-kit";
import { v_flex, h_flex, TextView } from "gpui-base";
import { props, theme, checking, exec, appHome, window, closeOverlay } from "herdr";
import { fileKind, riskyFile, cacheName, fileSize, codeBlock } from "./model.js";

const FILES_DIR = "data/collabs/files"; // in the app folder
const DOWNLOAD_TIMEOUT = 300000;
const enc = encodeURIComponent;
const firstLine = (s) => String(s ?? "").trim().split("\n")[0];

export class FilePreview {
  init(cx) {
    this.p = props() ?? {};
    this.file = null; // { fileId, name, size, mime } from the collab's list
    this.kind = null; // fileKind
    this.text = null;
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
      if (this.kind === "markdown" || this.kind === "text") {
        const res = await fetch(this.content());
        if (!res.ok) throw new Error(`${res.status} ${firstLine(await res.text())}`);
        this.text = await res.text();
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

  close() {}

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
    if (!f || (this.status && !this.text && !this.imagePath)) {
      body = centered(div().text_size(13).text_color(this.status.startsWith("Could") ? t.blocked : t.muted).child(this.status || "Loading…"));
    } else if (this.kind === "image") {
      body = div().size_full().p(12).child(image(this.imagePath).size_full());
    } else if (this.kind === "markdown" || this.kind === "text") {
      const md = this.kind === "markdown" ? this.text : codeBlock(this.text);
      body = v_flex()
        .id("file-text")
        .size_full()
        .overflow_y_scrollbar()
        .px(18)
        .py(12)
        .child(TextView.markdown("file-text-view", md).raw_html(false).selectable(true));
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
      .when(Boolean(f && this.status && (this.text || this.imagePath || this.busy || this.status.startsWith("Could"))), (el) =>
        el.child(div().flex_none().px(16).py(6).border_t(1).border_color(t.border).text_size(12).text_color(this.status.startsWith("Could") ? t.blocked : t.dim).child(this.status)),
      );
  }
}
