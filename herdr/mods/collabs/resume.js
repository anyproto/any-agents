// Resuming a collab's agent after it closed: the newest of my sessions on the
// collab that this computer can resume (its agent installed, its folder and
// the agent's session file here).

import * as fs from "fs/promises";
import { home, knownAgents } from "herdr";
import { resumeCandidates, resumeArgv, claudeTranscript, antigravityConversation, codexDayDirs } from "./model.js";

async function has(path) {
  try {
    return await fs.exists(path);
  } catch {
    return false;
  }
}

// True when the session's folder and the agent's file for it are here.
async function here(s) {
  const h = home();
  if (!(await has(s.cwd))) return false;
  if (s.tool === "claude") return has(claudeTranscript(h, s.cwd, s.sessionId));
  if (s.tool === "antigravity") return has(antigravityConversation(h, s.sessionId));
  for (const dir of codexDayDirs(h, s.startedAt)) {
    try {
      if ((await fs.readdir(dir)).some((n) => n.endsWith(`-${s.sessionId}.jsonl`))) return true;
    } catch {
      // no such day
    }
  }
  return false;
}

// { session, argv } for the newest resumable session, or null.
export async function findResumable(sessions) {
  let agents = [];
  try {
    agents = await knownAgents();
  } catch {
    // resume with the tool's own command
  }
  for (const s of resumeCandidates(sessions).slice(0, 5)) {
    const agent = agents.find((a) => a.key === s.tool);
    if (agent && !agent.installed) continue;
    if (!(await here(s))) continue;
    return { session: s, argv: resumeArgv(s.tool, agent?.run, s.sessionId) };
  }
  return null;
}
