// Opening the mod's dialogs and panes, from any part of it.

import { openOverlay, run, panes, focused, shared, setShared } from "herdr";
import { markClosed, bareTab } from "./model.js";

export const SHOW_KEY = "collabs.show"; // { tab, link, n }: a tab's collab pane shows link
const CLOSED_KEY = "collabs.closed"; // bare tab id → collabs closed in its collab pane

// The collabs closed in a tab's collab pane: its agents don't bring them back.
export const closedIn = (tab) => (tab ? (shared(CLOSED_KEY) ?? {})[bareTab(tab)] ?? [] : []);

// Marks link closed (or open again) in a tab's collab pane.
export function setClosed(tab, link, closed) {
  if (!tab || closedIn(tab).includes(link) === closed) return;
  setShared(CLOSED_KEY, markClosed(shared(CLOSED_KEY), bareTab(tab), link, closed));
}

const sleep = (cx, ms) => new Promise((resolve) => cx.timer.after(ms, () => resolve()));

// closeAfter: overlays to close once the agent started (the collab's
// dialog, and the list it came from), its pane being beside the agent then.
export function openJoin(link, closeAfter = []) {
  openOverlay({ mod: "collabs", props: { part: "join", link, closeAfter }, kind: "dialog", width: 760, height: 460 });
}

// Opens a collab in a dialog over the window: one no agent of mine works
// on, so it doesn't pile up in a tab's collab pane. Put in pane moves it to
// the tab under the dialog (`tab`); `under`: the overlay it was opened from
// (All collabs), closed with it then.
export function openCollab(link, under = null) {
  openOverlay({ mod: "collabs", props: { part: "dialog", collabs: [link], tab: focused()?.tab ?? null, under }, kind: "dialog", width: 760, height: 0.85 });
}

// Opens an attachment of a collab in its preview dialog (file.js).
// at: { space, collab: <collab id>, file: <file id>, addr: the any server }.
// 900 px wide, 85% of the window high; nearly all of the window once
// maximized (the dialog's toggle, remembered): herdr's dialogs keep the
// size they open at.
export const PREVIEW_MAX_KEY = "collabs.previewMax";
export function openFile(at) {
  const max = Boolean(shared(PREVIEW_MAX_KEY));
  openOverlay({ mod: "collabs", props: { part: "file", ...at }, kind: "dialog", width: max ? 0.97 : 900, height: max ? 0.95 : 0.85 });
}

export function openInbox() {
  openOverlay({ mod: "collabs", props: { part: "inbox" }, kind: "dialog", width: 680, height: 0.8 });
}

// Shows a collab in a tab (default: the focused one): in its collab pane
// when it has one (one pane per tab), else in a new pane beside `at.pane`
// (default: the focused pane). A collab closed in that pane comes back.
export function showCollab(link, at = null) {
  const tab = at?.tab ?? focused()?.tab;
  setClosed(tab, link, false);
  if (panes().some((p) => p.mod === "collabs" && p.tab === tab)) setShared(SHOW_KEY, { tab, link, n: Date.now() });
  else run("pane.split", { ...(at?.pane ? { pane: at.pane } : {}), direction: "right", mod: "collabs", props: { part: "pane", collabs: [link], tab } });
}

// Starts an agent in a new tab (in `space`, else in a new space at
// `folder`) and opens the collab pane beside it. When the new tab never
// shows, the pane is left to the collabs block, which adds it once the
// agent's session names the collab.
export async function startAgent(cx, { space, folder, argv, task, name, link }) {
  const before = focused()?.tab;
  const args = { folder, argv, ...(task ? { task } : {}) };
  if (space) run("tab.new", { ...args, space: space.id, name });
  else run("space.new", { ...args, tab: name });
  for (let i = 0; i < 50 && focused()?.tab === before; i++) await sleep(cx, 100);
  const tab = focused()?.tab;
  if (tab === before) return;
  run("pane.split", { direction: "right", mod: "collabs", props: { part: "pane", collabs: [link], tab } });
  run("pane.go", { direction: "left" });
}
