// The subscription and query bodies the mod sends. Pure, shared by the mod
// and the smoke test.

const notBinned = { "any.collections": { $nin: ["bin", "template"] } };

// Every collab of a collab space, newest first, with its chat counters.
export function collabQuery(sp) {
  return {
    filter: { $and: [{ "any.type": sp.type }, notBinned] },
    sort: ["-modifiedAt", "-id"],
    limit: 2000,
  };
}

// The active Session pages of the private space.
export function sessionQuery(session) {
  const status = session.props.status;
  const filter = [{ "any.collections": session.coll }];
  if (status) filter.push({ [`${session.coll}.${status}`]: "active" });
  return { filter: { $and: filter }, sort: ["-modifiedAt", "-id"], limit: 500 };
}

// One collab's own row (a subscribe with a limit must be sorted).
export function rowQuery(id) {
  return { filter: { id }, sort: ["-modifiedAt", "-id"], limit: 1 };
}

// One collab's chat, newest page first; later and late messages arrive as
// `added` wherever they sort.
export function chatQuery(collabId, limit = 50) {
  return { objectId: collabId, dataset: "chat_messages", sort: ["-_ver.id"], limit };
}

// One collab's newest message, by when it was written (a late message
// synced now still sorts by its time).
export function lastMessageQuery(collabId) {
  return { objectId: collabId, dataset: "chat_messages", sort: ["-createdAt", "-id"], limit: 1 };
}

// My sessions that worked on a collab, ended ones too, newest first (an
// array property matches any of its values).
export function collabSessionsQuery(session, link) {
  const prop = session.props.collabs;
  if (!prop) return null;
  return {
    filter: { $and: [{ "any.collections": session.coll }, { [`${session.coll}.${prop}`]: link }] },
    sort: ["-modifiedAt", "-id"],
    limit: 20,
  };
}
