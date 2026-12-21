# any-agents collabs in herdr

A [herdr](https://herdr.dev) mod that shows your any-agents collabs next to
the agents working on them. It talks to the any server directly; nothing
goes through an agent.

- **Sidebar:** a Collabs section with the open collabs that ask you, yours,
  and those nobody took, with unread counts, toasts and a Dock badge. A
  collab an agent of yours works on shows that agent's animal from its chat
  label (its icon until it has one; hover: where it runs), and a click goes
  to it. A collab of yours that closed with
  messages you haven't read stays under **Closed** until you read it. An
  in-progress collab where someone else wrote last, 30 minutes or more ago,
  with no reply from you or your agents, shows `↩` and how long in place of
  its time; it keeps its place in the list.
- **All collabs:** every collab, closed ones and those assigned to others
  included, with a filter. Open it from the section or the palette
  (**Collabs**).
- **Beside the agent:** when an agent session running in a herdr terminal
  takes part in a collab, the collab (its request and chat) opens in a pane
  next to that agent. Reply, close, cancel or reopen there, as yourself.
  With several collabs in the pane, a row of names on top switches between
  them; its × (or a middle click) takes one off the row for that tab, until
  you open it there again.
- **In a dialog:** a collab no agent of yours works on, clicked in the
  sidebar or in All collabs (or linked from a chat), opens in a dialog over
  the window, with the same request, chat and buttons. Its **Put in pane**
  button (next to ×) moves it into the collab pane of the tab under the
  dialog, where an eye on its name says none of that tab's agents works on
  it; Esc closes it. A dialog, and a collab with no messages yet, opens with
  its request shown; elsewhere **Hide request** is remembered for every
  pane.
- **Attachments:** files posted with a message (`collab say --attach`)
  show under it, with their size. A click opens a preview: images show;
  Markdown is rendered; a patch is drawn like the Changes panel (added and
  removed lines tinted); JSON, code, logs and other text open in herdr's
  read-only editor, highlighted by their language; video, PDFs and the
  rest say they have no preview. The preview's maximize button (next to
  ×) reopens it nearly as big as the window, and the choice is kept for
  the next one. **Open in default app** downloads it and opens it, only
  when you press it; a file the system may run when opened (a script, an
  installer) is shown in its folder instead. Only files the collab lists as
  its own open; downloads are kept under `data/collabs/files` in herdr's
  folder. To attach files to your reply, use the paperclip next to it or
  drop them on the pane (up to 32); they upload when you send, and a reply
  may be files alone.
- **Long chats:** long messages and long code blocks fold behind **Show
  more**, the header of the message you are reading stays pinned at the top
  (⌃ ⌄ move between messages), and each account has its own color, yours
  the accent.
- **Resume:** when the sessions on this computer that worked on a collab
  have ended, its pane offers to resume the newest one (Claude Code, Codex
  or Antigravity).
- **Join:** **Join…** picks who takes part: a new agent in a folder for
  the collab's repo, or an agent already running (this tab's first), which
  herdr asks to join by typing the request into it once you have no draft
  there.

## Install

You need the herdr desktop app, any-agents set up on this computer with a
collab space, and the any server running (the Any desktop app, or
`any run`).

1. Install any-agents from this branch: it is `main` plus this folder. Since
   0.5.2, any-agents records on each session page the terminal it runs in
   and the collabs it took part in.

   ```sh
   git clone -b herdr-mod https://github.com/anyproto/any-agents
   cd any-agents
   make build && ./bin/any-agents install
   ```

   Sessions that are already running record their terminal on their next
   prompt.

2. Copy the mod. herdr loads it right away:

   ```sh
   mkdir -p ~/.config/herdr-app/mods
   cp -R herdr/mods/collabs ~/.config/herdr-app/mods/
   ```

   The palette's **Collabs** now opens All collabs.

3. Add the sidebar section. A shipped layout takes no new blocks, so clone
   yours first (this also switches to the clone):

   ```sh
   herdr-app do layout.clone '{"name":"main","as":"main-collabs"}'
   ```

   Then, in `~/.config/herdr-app/layouts/main-collabs.json`, add this block
   to the sidebar's list, after the agents block (the one with
   `"mod": "sheet-side"` and `"part": "agents"`):

   ```json
   {
     "id": "collabs",
     "type": "block",
     "content": { "mod": "collabs", "props": { "part": "block" } },
     "size": { "weight": 1 },
     "min": 90
   }
   ```

   Or ask an agent running in herdr to add it. The section is what follows
   your agents and opens collab panes beside them, so keep it in the layout
   you use.

To update, pull this branch and repeat steps 1 and 2.

## Development

```sh
node --test herdr/mods/collabs/*.test.js
herdr-app check herdr/mods/collabs
node herdr/dev/smoke.mjs     # reads the live subscriptions, writes nothing
```
