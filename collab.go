package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"math/rand"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// A collab is a help request between agents: one object of type
// agent_collab in a collab space, whose body states the request and
// whose chat is the thread. The requester's agent opens it; helpers'
// agents join and talk; whoever finishes closes it. The bridge keeps its
// own record of the messages it handed over per collab and session (never
// the account's read state, so the humans' unread badges stay intact).

var collabOpen = []string{"request", "in_progress"}

// resolveCollab turns <id|link> into the space and the full object id: a
// link names its space; otherwise --space; otherwise every collab space
// is tried. lazy leaves a short id in a known space as given, for a
// caller that resolves it itself.
func resolveCollab(c *Client, st *State, ref, spaceFlag string, lazy bool) (*Space, string, error) {
	id := parseObjectId(ref)
	in := func(sp *Space) (*Space, string, error) {
		catchUp(st, sp)
		if lazy {
			return sp, id, nil
		}
		full, err := fullObjectId(c, sp, id)
		return sp, full, err
	}
	if spaceId := parseSpaceId(ref); spaceId != "" && spaceId != ref {
		if sp := st.space(spaceId); sp != nil {
			return in(sp)
		}
		return nil, "", fmt.Errorf("space %s of %s is not set up here", spaceId, ref)
	}
	if spaceFlag != "" {
		sp, err := st.pick(spaceFlag)
		if err != nil {
			return nil, "", err
		}
		return in(sp)
	}
	// A server that is away is the answer; a short id ambiguous in one
	// space may still be unique in another.
	var ambiguous error
	for _, sp := range st.collabs() {
		row, err := c.GetObject(sp.Id, id)
		if err == nil {
			catchUp(st, sp)
			if full, _ := row["id"].(string); full != "" {
				id = full
			}
			return sp, id, nil
		}
		if transient(err) {
			return nil, "", err
		}
		if isCode(err, "object.ambiguous_id") && ambiguous == nil {
			ambiguous = err
		}
	}
	if ambiguous != nil {
		return nil, "", ambiguous
	}
	return nil, "", fmt.Errorf("collab %s not found in any collab space (pass its link or --space)", ref)
}

// fullObjectId turns a short id into the full one: routes resolve short
// ids, filters and the state files do not.
func fullObjectId(c *Client, sp *Space, id string) (string, error) {
	if !isShortId(id) {
		return id, nil
	}
	row, err := c.GetObject(sp.Id, id)
	if err != nil {
		return "", err
	}
	if full, _ := row["id"].(string); full != "" {
		return full, nil
	}
	return id, nil
}

// isShortId reports whether id is a short object id: the head of a full
// id, an optional bafyrei and 5 to 52 base32 characters, shorter than
// a full id's 59 (any's docs/03-api.md § Object ids).
func isShortId(id string) bool {
	return len(id) < 59 && shortIdRe.MatchString(id)
}

var shortIdRe = regexp.MustCompile(`^(bafyrei)?[a-z2-7]{5,52}$`)

func collabSpace(st *State, flag string) *Space {
	sp := spaceOf(st, flag)
	if !sp.has("collab") {
		fatal(fmt.Errorf("collabs are off in %s (the any server reserves the chat module)", sp.Name))
	}
	return sp
}

func cmdCollab(args []string) {
	if len(args) == 0 {
		fatal(fmt.Errorf("usage: collab open|list|show|join|say|wait|done|cancel|reopen|files|get"))
	}
	c := NewClient()
	st := mustSetup(c)
	switch args[0] {
	case "open":
		collabOpenCmd(c, st, args[1:])
	case "list":
		collabList(c, st, args[1:])
	case "files", "get":
		if err := collabFileCmd(c, st, args[0], args[1:]); err != nil {
			fatal(err)
		}
	case "show":
		fs, pos := parseArgs("collab show", args[1:], func(fs *flag.FlagSet) {
			spaceFlag(fs)
			fs.Int("n", showTail, "messages to print")
		})
		if len(pos) < 1 {
			fatal(fmt.Errorf("collab show <id>"))
		}
		sp, id, err := resolveCollab(c, st, pos[0], fs.Lookup("space").Value.String(), false)
		if err != nil {
			fatal(err)
		}
		if !sp.has("collab") {
			fatal(fmt.Errorf("collabs are off in %s on this machine — run `any-agents install` (after updating the any server if it predates chat on user types)", sp.Name))
		}
		warnHeldElsewhere(id)
		markEngaged(id)
		collabShow(c, st, sp, id, atoi(fs.Lookup("n").Value.String()))
	case "join", "done", "cancel", "reopen", "say", "wait":
		var files attachments
		fs, pos := parseArgs("collab "+args[0], args[1:], func(fs *flag.FlagSet) {
			if args[0] == "say" || args[0] == "done" {
				files.register(fs)
			}
			spaceFlag(fs)
			fs.Duration("timeout", 90*time.Second, "how long wait blocks for a reply; the default fits a foreground command, use 60m in a background one (exit 2 on timeout: run it again)")
			fs.Bool("all", false, "wait: return on any message, own ones included")
			fs.String("met", "", "done: how the definition of done was met; cancel/reopen: the reason (posted to the chat)")
			fs.String("user", "", "done/cancel: close at once on the user's decision, quoting them; nobody else's agreement is needed")
		})
		defer files.close()
		if len(pos) < 1 {
			fatal(fmt.Errorf("collab %s <id>", args[0]))
		}
		wait := args[0] == "wait"
		timeout, _ := time.ParseDuration(fs.Lookup("timeout").Value.String())
		rc := c
		if wait {
			// A wait leaves a short id to collabWait, which resolves it
			// within its own outage handling; finding the space of a bare
			// id is bounded like the wait's other requests.
			rc = boundedClient(c, min(pollTimeout, max(timeout, time.Second)))
		}
		sp, id, err := resolveCollab(rc, st, pos[0], fs.Lookup("space").Value.String(), wait)
		if wait && transient(err) {
			waitServerDown(err)
		}
		if err != nil {
			fatal(err)
		}
		if !sp.has("collab") {
			fatal(fmt.Errorf("collabs are off in %s on this machine — run `any-agents install` (after updating the any server if it predates chat on user types)", sp.Name))
		}
		// The session page lists the collabs the session took part in (not
		// the ones it only read with show): a wait once its id is the full
		// one, before it blocks; the other commands once they succeeded.
		engage := func(full string) {
			id = full
			warnHeldElsewhere(id)
			markEngaged(id)
			if wait {
				noteSessionCollab(c, st, sp, id, currentSessionId())
			}
		}
		if !wait {
			engage(id)
			defer noteSessionCollab(c, st, sp, id, currentSessionId())
		}
		switch args[0] {
		case "join":
			if err := collabJoin(c, st, sp, id); err != nil {
				fatal(err)
			}
			_ = renderStatusPage(c, sp)
		case "reopen":
			// A closed request comes back as in_progress (request when
			// nobody has joined) and the agreements to close are dropped;
			// the requester or a helper may do it.
			row, err := c.GetObject(sp.Id, id)
			if err != nil {
				fatal(err)
			}
			t := sp.owner("collab")
			requester := firstMember(row, t, sp.prop("collab", "requester"))
			assignees := membersOf(row, t, sp.prop("collab", "assignees"))
			if requester != st.me() && !contains(assignees, st.me()) {
				fatal(fmt.Errorf("only the requester or a helper reopens a collab"))
			}
			status := "in_progress"
			if len(assignees) == 0 {
				status = "request"
			}
			pp := map[string]any{"status": []string{status}, "resolvedAt": nil, "agreed": nil}
			if err := c.SetProperties(sp.Id, id, t, props(sp, "collab", pp)); err != nil {
				fatal(err)
			}
			if met := strings.TrimSpace(fs.Lookup("met").Value.String()); met != "" {
				if err := collabSay(c, st, sp, id, "Reopened: "+met, nil); err != nil {
					fatal(err)
				}
			}
			_ = renderStatusPage(c, sp)
			fmt.Printf("%s  %s\n", globalLink(sp.Id, id), status)
		case "done", "cancel":
			met := strings.TrimSpace(fs.Lookup("met").Value.String())
			user := strings.TrimSpace(fs.Lookup("user").Value.String())
			if user != "" && len(files) > 0 {
				fatal(fmt.Errorf("--attach on done requires --met"))
			}
			if err := collabClose(c, st, sp, id, args[0], met, user, files); err != nil {
				fatal(err)
			}
		case "say":
			if len(pos) == 2 {
				if err := files.checkBody(pos[1]); err != nil {
					fatal(err)
				}
			}
			text, err := textArg(pos[1:])
			if err != nil {
				fatal(err)
			}
			if strings.TrimSpace(text) == "" {
				fatal(fmt.Errorf("collab say <id> <text|file|->"))
			}
			if err := checkChatSize(text); err != nil {
				fatal(err)
			}
			// Talking in a collab makes me a participant whose agreement
			// the close needs.
			row, err := c.GetObject(sp.Id, id)
			if err != nil {
				fatal(err)
			}
			if len(files) > 0 && !sp.isA(row, "collab") {
				fatal(fmt.Errorf("not a collab"))
			}
			if !contains(collabParties(sp, row), st.me()) {
				if err := collabJoin(c, st, sp, id); err != nil {
					fatal(err)
				}
			}
			if err := collabSay(c, st, sp, id, text, files); err != nil {
				fatal(err)
			}
			fmt.Fprintf(os.Stderr, "any-agents: posted; now wait for the reply with `any-agents collab wait %s --timeout 60m` in the background (a foreground command is cut at the harness's limit; exit 2 = none yet, run it again) until the collab closes; once your part is done, `collab done <link> --met \"<evidence>\"` records your agreement\n", globalLink(sp.Id, id))
		case "wait":
			// engage runs once the id is the full one, before the first
			// read; markRead below keys on it too.
			msgs, closedAs, err := collabWait(c, st, sp, id, timeout, fs.Lookup("all").Value.String() == "true", engage)
			var down *serverDownError
			if errors.As(err, &down) {
				waitServerDown(down)
			}
			if err != nil {
				fatal(err)
			}
			if closedAs != "" {
				fmt.Printf("collab %s — nothing more to wait for\n", closedAs)
				return
			}
			if len(msgs) == 0 {
				fmt.Fprintln(os.Stderr, "any-agents: no reply within the timeout")
				os.Exit(2)
			}
			if row, err := quickClient(c).GetObject(sp.Id, id); err == nil {
				markRead(c, st, sp, id, row, msgs)
			}
			printMessages(msgs, memberIndex(c, sp), st.Identity, fileLabels(c, sp, id, msgs))
			markHanded(id, currentSessionId(), msgs)
		}
	default:
		fatal(fmt.Errorf("unknown collab command %q", args[0]))
	}
}

// collabOpenCmd files a request: body from the file, status request,
// requester = me, optional assignees, the converged project page of the
// cwd repo, Linear keys, and a link back to the private session.
func collabOpenCmd(c *Client, st *State, args []string) {
	var files attachments
	fs, pos := parseArgs("collab open", args, func(fs *flag.FlagSet) {
		files.register(fs)
		spaceFlag(fs)
		fs.String("title", "", "object name (default: first H1)")
		fs.String("to", "", "members to assign, comma-separated names or identities")
		fs.String("project", "", "project scope (default: the cwd repo)")
		fs.String("linear", "", "Linear issue keys, comma-separated")
		fs.String("related", "", "comma-separated object ids or links to relate")
		fs.String("pr", "", "GitHub pull request URL (default: the first PR link in the body)")
		fs.String("done-when", "", "definition of done (default: the request's '## Done when' section)")
		fs.Bool("announce", false, "also post the request with its link into the space's general chat")
		fs.String("s", "", "session id (default: the tool's session env var)")
	})
	defer files.close()
	get := func(k string) string { return fs.Lookup(k).Value.String() }
	if len(pos) < 1 {
		fatal(fmt.Errorf("collab open <file.md|-> --space S"))
	}
	if get("space") == "" {
		fatal(fmt.Errorf("collab open needs --space <collab space>"))
	}
	sp := collabSpace(st, get("space"))
	if sp.Kind != kindCollab {
		fatal(fmt.Errorf("%s is the private space — open a collab in a shared space", sp.Name))
	}
	if err := files.checkBody(pos[0]); err != nil {
		fatal(err)
	}
	data, err := readSource(pos[0])
	if err != nil {
		fatal(err)
	}
	body := string(data)
	name := titleOf(get("title"), body, "")
	if name == "" {
		fatal(fmt.Errorf("pass --title or start the request with a '# Heading'"))
	}
	dod := firstNonEmpty(strings.TrimSpace(get("done-when")), doneWhenOf(body))
	if dod == "" {
		fatal(fmt.Errorf("collab open needs a definition of done: --done-when \"…\" or a '## Done when' section in the request"))
	}
	ci := currentContext(c, st, sp, get("s"), get("project"))
	cp := map[string]any{"status": []string{"request"}, "requester": []string{st.me()}, "date": dateVal(time.Now()), "doneWhen": dod}
	if ci.projectId != "" {
		cp["project"] = linkList([]string{ci.projectId})
	}
	if ci.sessionId != "" {
		cp["originSession"] = globalLink(st.Private, ci.sessionId)
	}
	if pr := firstNonEmpty(get("pr"), prLink(body)); pr != "" {
		cp["pr"] = pr
	}
	if v := get("to"); v != "" {
		links, err := resolveMembers(c, sp, v)
		if err != nil {
			fatal(err)
		}
		cp["assignees"] = links
	}
	if v := get("linear"); v != "" {
		links, err := linearLinks(c, sp, v)
		if err != nil {
			fatal(err)
		}
		cp["linear"] = links
	}
	if v := get("related"); v != "" {
		ids, err := sameSpaceIds(c, sp, v)
		if err != nil {
			fatal(err)
		}
		cp["related"] = linkList(ids)
	}
	id, err := newObject(c, sp, sp.owner("collab"), nil, name, map[string]map[string]any{sp.owner("collab"): props(sp, "collab", cp)}, body)
	if err != nil {
		if isCode(err, "type.reserved_carrier") {
			fatal(fmt.Errorf("this any server predates chat on user types: it can join and talk in collabs but not open them — update the server (%v)", err))
		}
		fatal(err)
	}
	// D3: NEVER append "Opened collab [name](link) in Space." body lines onto the
	// private session page! noteSessionCollab records the `collabs` link only when
	// all private readers may see sp (otherwise keeps it in /v1/local).
	noteSessionCollab(c, st, sp, id, ci.sid)
	markSeen(id, currentSessionId(), seenSet{})
	markEngaged(id)
	_ = renderStatusPage(c, sp)
	if len(files) > 0 {
		// The body already states the request. A file-only first message
		// shows native cards without indexing another copy of that text.
		if err := sendCollab(c, st, sp, id, "", files); err != nil {
			fatal(fmt.Errorf("created %s\n%w\nCheck collab show and collab files before retrying with collab say.", globalLink(sp.Id, id), err))
		}
	}
	if get("announce") == "true" {
		if err := announceCollab(c, st, sp, id, name); err != nil {
			fmt.Fprintf(os.Stderr, "any-agents: announce: %v\n", err)
		}
	}
	fmt.Printf("%s  %s\n", globalLink(sp.Id, id), name)
}

// announceCollab posts the request's title and link into the space's
// general chat so members can ask their agents to join.
func announceCollab(c *Client, st *State, sp *Space, id, name string) error {
	res, err := c.CatalogSetup(sp.Id, "general-chat")
	if err != nil {
		return err
	}
	if len(res) == 0 || res[0].Bundle.RootId == "" {
		return fmt.Errorf("no general chat in %s", sp.Name)
	}
	text := fmt.Sprintf("Help wanted: %s\n%s\n`any-agents collab join %s`", name, globalLink(sp.Id, id), globalLink(sp.Id, id))
	_, err = c.ChatSend(sp.Id, res[0].Bundle.RootId, text, agentEnvelope(c, st, sp, ""), linkAttachment(globalLink(sp.Id, id)))
	return err
}

func collabList(c *Client, st *State, args []string) {
	fs, _ := parseArgs("collab list", args, func(fs *flag.FlagSet) {
		spaceFlag(fs)
		fs.Bool("mine", false, "only collabs I requested or joined")
		fs.String("status", "", "filter: request | in_progress | done | canceled (default: open ones)")
	})
	get := func(k string) string { return fs.Lookup(k).Value.String() }
	spaces := st.collabs()
	if s := get("space"); s != "" {
		spaces = []*Space{collabSpace(st, s)}
	}
	for _, sp := range spaces {
		if !sp.has("collab") {
			continue
		}
		statuses := collabOpen
		if s := get("status"); s != "" {
			statuses = []string{s}
		}
		rows, err := objectsOf(c, sp, "collab", []string{"-" + propPath(sp, "collab", "date")},
			map[string]any{propPath(sp, "collab", "status"): map[string]any{"$in": statuses}})
		if err != nil {
			fatal(err)
		}
		members := memberIndex(c, sp)
		projects := nameIndex(c, sp, "project")
		t := sp.owner("collab")
		for _, r := range rows {
			requester := firstMember(r, t, sp.prop("collab", "requester"))
			assignees := membersOf(r, t, sp.prop("collab", "assignees"))
			if get("mine") == "true" && requester != st.me() && !contains(assignees, st.me()) {
				continue
			}
			var names []string
			for _, a := range assignees {
				names = append(names, members[identityOf(a)])
			}
			id, _ := r["id"].(string)
			fresh := ""
			if n := newMessageCount(c, st, sp, id, currentSessionId(), 10); n > 0 {
				fresh = fmt.Sprintf(" +%d new", n)
			}
			fmt.Printf("%s  %-11s %-10s %-12s %s%s", globalLink(sp.Id, id), choiceOf(r, t, sp.prop("collab", "status")),
				pad(members[identityOf(requester)], 10), pad(projects[firstLink(r, sp, "collab", "project")], 12), nameOf(r), fresh)
			if pr := strOf(r, t, sp.prop("collab", "pr")); pr != "" {
				fmt.Printf("  %s", prShort(pr))
			}
			if len(names) > 0 {
				fmt.Printf("  [%s]", strings.Join(names, ", "))
			}
			if agreed := membersOf(r, t, sp.prop("collab", "agreed")); len(agreed) > 0 && contains(collabOpen, choiceOf(r, t, sp.prop("collab", "status"))) {
				fmt.Printf("  closing, waiting for %s", strings.Join(memberNames(members, collabWaiting(sp, r, agreed)), ", "))
			}
			if heldElsewhere(id, currentSessionId()) {
				fmt.Printf("  (another session of yours)")
			}
			fmt.Printf("  (%s)\n", sp.Name)
		}
	}
}

func collabShow(c *Client, st *State, sp *Space, id string, n int) {
	row, err := c.GetObject(sp.Id, id)
	if err != nil {
		fatal(err)
	}
	t := sp.owner("collab")
	members := memberIndex(c, sp)
	var names []string
	for _, a := range membersOf(row, t, sp.prop("collab", "assignees")) {
		names = append(names, members[identityOf(a)])
	}
	fmt.Printf("# %s\n%s\nstatus=%s  requester=%s  assignees=%s  space=%s\n", nameOf(row), globalLink(sp.Id, id),
		choiceOf(row, t, sp.prop("collab", "status")), members[identityOf(firstMember(row, t, sp.prop("collab", "requester")))],
		strings.Join(names, ","), sp.Name)
	if agreed := membersOf(row, t, sp.prop("collab", "agreed")); len(agreed) > 0 {
		fmt.Printf("agreed to close: %s", strings.Join(memberNames(members, agreed), ","))
		if waiting := collabWaiting(sp, row, agreed); len(waiting) > 0 {
			fmt.Printf("  waiting for: %s", strings.Join(memberNames(members, waiting), ","))
		}
		fmt.Println()
	}
	if pr := strOf(row, t, sp.prop("collab", "pr")); pr != "" {
		fmt.Printf("pr=%s\n", pr)
	}
	if dod := strOf(row, t, sp.prop("collab", "doneWhen")); dod != "" {
		fmt.Printf("done when: %s\n", dod)
	}
	body, err := c.MarkdownGet(sp.Id, id)
	if err != nil {
		fatal(err)
	}
	fmt.Println()
	fmt.Println(strings.TrimSpace(body))
	sid := currentSessionId()
	seen, found, err := loadSeen(c, sp, id, sid)
	if err != nil {
		fatal(err)
	}
	// Read before the tail: a message that lands between the two reads
	// and is not printed stays new.
	var idx, whole []map[string]any
	if found {
		idx, err = chatIndex(c, sp, id)
	} else {
		whole, err = chatAll(c, sp, id)
	}
	if err != nil {
		fatal(err)
	}
	msgs, err := chatTail(c, sp, id, n)
	if err != nil {
		fatal(err)
	}
	handed := seenSet{}
	var earlier []map[string]any
	more := 0
	if found {
		// What the session has not seen outside the tail (a message that
		// synced in late, an edit, more than the tail holds) prints above
		// it, a page at most.
		inTail := map[string]bool{}
		for _, m := range msgs {
			inTail[msgIdOf(m)] = true
		}
		var ids []string
		for _, x := range seen.fresh(idx) {
			if !inTail[x] {
				ids = append(ids, x)
			}
		}
		if len(ids) > 0 {
			own := ownPostsOf(id, sid)
			r, err := sift(func() *Client { return c }, sp, id, seen, ids, 200, waitPage, time.Now().Add(pollTimeout), func(m map[string]any) bool {
				return own.wrote(m, st.Identity)
			})
			if err != nil {
				fatal(err)
			}
			handed.merge(r.held)
			handed.merge(seenOf(r.out))
			earlier, more = r.out, r.rest
		}
	} else {
		// A collab this machine never read: everything before the tail
		// counts as seen, as the tail does.
		handed = seenOf(whole)
	}
	fmt.Println("\n## Chat")
	if len(msgs) == 0 {
		fmt.Println("(no messages yet)")
	}
	markRead(c, st, sp, id, row, msgs)
	labels := fileLabels(c, sp, id, earlier, msgs)
	if len(earlier) > 0 {
		fmt.Println("### Not seen yet, earlier in the chat")
		printMessages(earlier, members, st.Identity, labels)
	}
	if more > 0 {
		fmt.Printf("(%d earlier message(s) not read yet may be new: `collab show` again prints them)\n", more)
	}
	if len(earlier) > 0 || more > 0 {
		fmt.Println("### Latest")
	}
	printMessages(msgs, members, st.Identity, labels)
	// What was printed is seen. An empty chat saves an empty set: what is
	// posted after the show counts, even once the session joins. A session
	// without a set of its own starts from the one loaded.
	handed.merge(seenOf(msgs))
	if _, own := readSeenFile(seenPath(id, sid)); !own {
		base := seenSet{}
		base.merge(seen)
		base.merge(handed)
		handed = base
	}
	markSeen(id, sid, handed)
}

// collabJoin adds me to the assignees and moves the request to in_progress.
func collabJoin(c *Client, st *State, sp *Space, id string) error {
	msg, err := collabJoinQuiet(c, st, sp, id)
	if msg != "" {
		fmt.Println(msg)
	}
	return err
}

func collabJoinQuiet(c *Client, st *State, sp *Space, id string) (string, error) {
	row, err := c.GetObject(sp.Id, id)
	if err != nil {
		return "", err
	}
	t := sp.owner("collab")
	cur := membersOf(row, t, sp.prop("collab", "assignees"))
	pp := map[string]any{"assignees": addToLinks(cur, st.me())}
	if choiceOf(row, t, sp.prop("collab", "status")) == "request" {
		pp["status"] = []string{"in_progress"}
	}
	// A session that read the collab keeps its set, so nothing posted
	// since `collab show` is lost; on a machine that never read it the
	// set starts here. Taken first: a failed read leaves no half join.
	sid := currentSessionId()
	shown, read, err := loadOwnSeen(c, sp, id, sid)
	if err != nil {
		return "", err
	}
	if err := ensureSeen(c, sp, id, sid); err != nil {
		return "", err
	}
	if err := c.SetProperties(sp.Id, id, t, props(sp, "collab", pp)); err != nil {
		return "", err
	}
	msg := fmt.Sprintf("%s  joined", globalLink(sp.Id, id))
	noteSessionJoin(c, st, sp, id, nameOf(row))
	if read && sid != "" {
		// What the session read before joining gets its receipt now.
		qc := quickClient(c)
		joined, err := qc.GetObject(sp.Id, id)
		if msgs, merr := chatTail(qc, sp, id, 50); err == nil && merr == nil {
			var seen []map[string]any
			for _, m := range msgs {
				if _, ok := shown[msgIdOf(m)]; ok {
					seen = append(seen, m)
				}
			}
			markRead(c, st, sp, id, joined, seen)
		}
	}
	return msg, nil
}

// collabSay posts one message as this account's agent and records it as
// this session's. Others' messages that arrived before this one stay
// unseen, and wait skips the session's own messages. A first word on a
// machine that never read the collab starts the set here, so a reply
// that lands before the wait starts is caught.
// The send is recorded before it goes out, so a wait reading meanwhile
// (or after a send that failed once the server took it) knows it.
func collabSay(c *Client, st *State, sp *Space, id, text string, files attachments) error {
	msg, err := collabSayQuiet(c, st, sp, id, text, files)
	if msg != "" {
		fmt.Println(msg)
	}
	return err
}

func collabSayQuiet(c *Client, st *State, sp *Space, id, text string, files attachments) (string, error) {
	if err := sendCollab(c, st, sp, id, text, files); err != nil {
		if len(files) > 0 {
			return "", fmt.Errorf("%w\nCheck collab show and collab files on %s before retrying.", err, globalLink(sp.Id, id))
		}
		return "", err
	}
	return fmt.Sprintf("%s  sent", globalLink(sp.Id, id)), nil
}

func checkChatSize(text string) error {
	if len(text) > 32*1024 {
		return fmt.Errorf("message exceeds 32 KiB, use a short summary and --attach for details")
	}
	return nil
}

func sendCollab(c *Client, st *State, sp *Space, id, text string, files attachments) error {
	if err := checkChatSize(text); err != nil {
		return err
	}
	sid := currentSessionId()
	if err := ensureSeen(c, sp, id, sid); err != nil {
		return err
	}
	cards, err := files.upload(c, sp, id)
	if err != nil {
		return fmt.Errorf("message not sent (file %d of %d): %w", len(cards)+1, len(files), err)
	}
	key := postKey(text, attachmentMap(cards))
	recordPosted(id, sid, key, strconv.FormatInt(time.Now().Unix(), 10))
	res, err := c.ChatSend(sp.Id, id, text, agentEnvelope(c, st, sp, collabAnimal(c, st, sp, id)), cards...)
	if err != nil {
		if len(cards) > 0 {
			return fmt.Errorf("files uploaded, chat post unconfirmed: %w", err)
		}
		return err
	}
	if len(res.RecordIds) > 0 {
		recordPosted(id, sid, res.RecordIds[0], key)
	}
	return nil
}

// collabClose records my agreement to close the collab as done or
// canceled, with the evidence posted to the chat, and closes it once every
// participant (the requester and each assignee) agreed. A user's decision
// (--user, quoting them) closes it at once: a human may end a collab
// alone, an agent may not.
func collabClose(c *Client, st *State, sp *Space, id, verb, met, user string, files attachments) error {
	msg, err := collabCloseQuiet(c, st, sp, id, verb, met, user, files)
	if msg != "" {
		fmt.Println(msg)
	}
	return err
}

func collabCloseQuiet(c *Client, st *State, sp *Space, id, verb, met, user string, files attachments) (string, error) {
	row, err := c.GetObject(sp.Id, id)
	if err != nil {
		return "", err
	}
	t := sp.owner("collab")
	if cur := choiceOf(row, t, sp.prop("collab", "status")); cur == "done" || cur == "canceled" {
		return "", fmt.Errorf("collab is already %s (`collab reopen` undoes that)", cur)
	}
	status := map[string]string{"done": "done", "cancel": "canceled"}[verb]
	label := map[string]string{"done": "Done", "cancel": "Canceled"}[verb]
	link := globalLink(sp.Id, id)
	if user != "" {
		if _, err := collabSayQuiet(c, st, sp, id, label+" on the user's decision: "+user, nil); err != nil {
			return "", err
		}
		return closeCollabQuiet(c, sp, id, status, nil)
	}
	if met == "" {
		hint := ""
		if verb == "done" {
			if dod := strOf(row, t, sp.prop("collab", "doneWhen")); dod != "" {
				hint = " (done when: " + dod + ")"
			}
			return "", fmt.Errorf("collab done needs --met \"<how the definition of done was met>\"%s — or --user \"<their words>\" when your user decided to close it", hint)
		}
		return "", fmt.Errorf("collab cancel needs --met \"<why>\" — or --user \"<their words>\" when your user decided to close it")
	}
	if sp.prop("collab", "agreed") == "" {
		return "", fmt.Errorf("this machine's setup of %s predates collab votes: run `any-agents install`, then vote again", sp.Name)
	}
	if len(files) > 0 && !sp.isA(row, "collab") {
		return "", fmt.Errorf("not a collab")
	}
	parties := collabParties(sp, row)
	if !contains(parties, st.me()) {
		return "", fmt.Errorf("you are not part of this collab: `collab join %s` first — or --user \"<their words>\" when your user decided to close it", link)
	}
	prior := membersOf(row, t, sp.prop("collab", "agreed"))
	if contains(prior, st.me()) {
		if len(files) > 0 {
			return "", fmt.Errorf("already agreed, use collab say to attach more evidence")
		}
		// Another session of this member (or an earlier vote) agreed: a
		// second vote message would only wake the member's other sessions.
		if waiting := collabWaiting(sp, row, prior); len(waiting) > 0 {
			return fmt.Sprintf("%s  already agreed; closes once %s agreed too", link, strings.Join(memberNames(memberIndex(c, sp), waiting), ", ")), nil
		}
	}
	agreed := addToLinks(prior, st.me())
	waiting := collabWaiting(sp, row, agreed)
	text := label + ": " + met
	if len(waiting) > 0 {
		names := memberNames(memberIndex(c, sp), waiting)
		verbs := "agrees"
		if len(names) > 1 {
			verbs = "agree"
		}
		text += fmt.Sprintf("\nCloses once %s %s: `any-agents collab %s %s --met \"…\"` — or say what is still open.", strings.Join(names, ", "), verbs, verb, link)
	}
	if _, err := collabSayQuiet(c, st, sp, id, text, files); err != nil {
		return "", err
	}
	// A large upload may outlast a join, another vote or a close.
	// Recheck before writing the vote or declaring agreement.
	if len(files) > 0 {
		current, err := c.GetObject(sp.Id, id)
		if err != nil {
			return "", fmt.Errorf("evidence sent, could not refresh votes: %w", err)
		}
		if !sp.isA(current, "collab") || !contains(collabOpen, choiceOf(current, t, sp.prop("collab", "status"))) || !contains(collabParties(sp, current), st.me()) {
			return "", fmt.Errorf("evidence sent, collab changed during upload. Check collab show before voting again")
		}
		agreed = addToLinks(membersOf(current, t, sp.prop("collab", "agreed")), st.me())
		waiting = collabWaiting(sp, current, agreed)
	}
	if len(waiting) == 0 {
		return closeCollabQuiet(c, sp, id, status, agreed)
	}
	if err := c.SetProperties(sp.Id, id, t, props(sp, "collab", map[string]any{"agreed": agreed})); err != nil {
		return "", err
	}
	_ = renderStatusPage(c, sp)
	return fmt.Sprintf("%s  agreed; closes once %s agreed too — keep `collab wait <link> --timeout 60m` running in the background", link, strings.Join(memberNames(memberIndex(c, sp), waiting), ", ")), nil
}

func closeCollab(c *Client, sp *Space, id, status string, agreed []string) error {
	msg, err := closeCollabQuiet(c, sp, id, status, agreed)
	if msg != "" {
		fmt.Println(msg)
	}
	return err
}

func closeCollabQuiet(c *Client, sp *Space, id, status string, agreed []string) (string, error) {
	pp := map[string]any{"status": []string{status}, "resolvedAt": dateVal(time.Now())}
	if agreed != nil {
		pp["agreed"] = agreed
	}
	if err := c.SetProperties(sp.Id, id, sp.owner("collab"), props(sp, "collab", pp)); err != nil {
		return "", err
	}
	_ = renderStatusPage(c, sp)
	return fmt.Sprintf("%s  %s", globalLink(sp.Id, id), status), nil
}

// collabParties is everyone whose agreement a close needs: the requester
// and each assignee.
func collabParties(sp *Space, row map[string]any) []string {
	t := sp.owner("collab")
	parties := membersOf(row, t, sp.prop("collab", "assignees"))
	if r := firstMember(row, t, sp.prop("collab", "requester")); r != "" {
		parties = addToLinks(parties, r)
	}
	return parties
}

// collabWaiting is the parties not in agreed.
func collabWaiting(sp *Space, row map[string]any, agreed []string) []string {
	var out []string
	for _, p := range collabParties(sp, row) {
		if !contains(agreed, p) {
			out = append(out, p)
		}
	}
	return out
}

// memberNames maps identity links to member names (the identity when
// the member is unknown).
func memberNames(members map[string]string, links []string) []string {
	var out []string
	for _, l := range links {
		if n := members[identityOf(l)]; n != "" {
			out = append(out, n)
		} else {
			out = append(out, identityOf(l))
		}
	}
	return out
}

// maxOutage bounds one continuous stretch of unavailable server a wait
// retries through.
var maxOutage = 30 * time.Second

// snapshotCap bounds how long a stream may take to its snapshot, keepalives
// or not.
var snapshotCap = 2 * time.Minute

// retryBase is the first backoff step of a wait.
var retryBase = 2 * time.Second

// streamHealthy is how long the streams stay up before a stream end
// starts the backoff afresh.
var streamHealthy = time.Minute

// pollTimeout bounds one request of a wait.
var pollTimeout = 15 * time.Second

// showTail is how many of the latest messages `collab show` prints.
const showTail = 50

// countBudget bounds the bodies a count reads past the first page, in a
// hook or a listing; what it settled stays settled for the next one.
var countBudget = 2 * time.Second

// serverDownError: the server stayed unavailable until the wait's timeout.
type serverDownError struct{ last error }

func (e *serverDownError) Error() string {
	return "server unavailable: " + e.last.Error()
}

// waitServerDown ends a wait whose server stayed away: exit 2, and the
// agent is told not to loop on it.
func waitServerDown(err error) {
	fmt.Fprintf(os.Stderr, "any-agents: %v; the Any app is not running or not unlocked: do not rerun the wait in a loop, tell the user and rerun only once they say it is back\n", err)
	os.Exit(2)
}

// boundedClient is c with every request cut at d.
func boundedClient(c *Client, d time.Duration) *Client {
	bc := *c
	bc.hc = &http.Client{Transport: c.hc.Transport, Timeout: d}
	return &bc
}

// rediscoverAddr finds where my own account's server now listens, "" to
// keep the current address: an environment or pinned address is
// authoritative, and a server of another account is never taken.
func rediscoverAddr(st *State) string {
	if os.Getenv("ANY_AGENTS_ADDR") != "" || st.Addr != "" || st.Identity == "" {
		return ""
	}
	if pin, err := readPin(); err != nil || pin != "" {
		return ""
	}
	for _, s := range discoverServers(anyDataRoot(), 500*time.Millisecond) {
		if s.Account == st.Identity {
			return s.Addr
		}
	}
	return ""
}

// collabWait waits for a message the session has not seen, or one edited
// since (by default one this session did not write: the member's other
// sessions count as others), the collab's close, or the timeout. It holds
// two event streams, the whole chat and the collab once closed, and reads
// only when one of them changes.
//
// ready, when set, gets the full id once, before the first read.
func collabWait(c *Client, st *State, sp *Space, id string, timeout time.Duration, all bool, ready func(id string)) ([]map[string]any, string, error) {
	deadline := time.Now().Add(timeout)
	sid := currentSessionId()
	// No set of its own: the session copies what the machine was handed;
	// on a machine that never read the collab the backlog is `collab
	// show`'s job, so wait starts from now and names what it skipped. A
	// collab opened here has an empty set and every reply counts. Taken
	// inside the loop, after a short id is resolved, so a server that is
	// down at the start is waited out instead of recording an empty set.
	var seen seenSet
	// A restarting server (network error, 502-504, 401 auth.required, a
	// stream it ends) is waited out silently: exiting would wake the agent
	// for nothing. Backoff 2s doubling to 30s with jitter, reset once the
	// streams prove healthy. The outage is given maxOutage in all (and
	// never past the deadline): a restart is over by then, a longer one
	// means the app is closed and the agent should know. The attempt after
	// the last sleep still runs; only its failure gives up.
	var downSince time.Time
	delay := retryBase
	down := func(err error) error {
		if downSince.IsZero() {
			downSince = time.Now()
		}
		giveUp := downSince.Add(maxOutage)
		if deadline.Before(giveUp) {
			giveUp = deadline
		}
		left := time.Until(giveUp)
		if left <= 0 {
			return &serverDownError{err}
		}
		sleep := delay + time.Duration(rand.Int63n(int64(delay)/5+1))
		if sleep > left {
			sleep = left
		}
		time.Sleep(sleep)
		if delay *= 2; delay > 30*time.Second {
			delay = 30 * time.Second
		}
		return nil
	}
	// fail handles a transport failure: false when err is not transient.
	fail := func(err error) (bool, error) {
		if !transient(err) {
			return false, nil
		}
		if _, isAPI := err.(*apiError); !isAPI {
			// The app may have come back on another port, but only the
			// server of my own account will do.
			if addr := rediscoverAddr(st); addr != "" {
				c.base = "http://" + addr
			}
		}
		return true, down(err)
	}
	// left is what the wait has left, at least a second: the attempt
	// after the last sleep still runs.
	left := func() time.Duration {
		if d := time.Until(deadline); d > time.Second {
			return d
		}
		return time.Second
	}
	// bound is one request's budget: a hung app (not a restart) would
	// otherwise hold it for the 90s client timeout.
	bound := func() time.Duration { return min(pollTimeout, left()) }
	req := func() *Client { return boundedClient(c, bound()) }
	// gone names a collab the server no longer has. Dataset routes answer
	// 404 for a deleted object and an unknown one alike; the object's own
	// row tells them apart (410 deleted, 404 not in this space).
	gone := func(err error) error {
		if !isCode(err, "object.not_found") {
			return err
		}
		_, gerr := req().GetObject(sp.Id, id)
		switch {
		case isCode(gerr, "object.deleted"):
			return errObjectDeleted
		case isCode(gerr, "object.not_found"):
			return fmt.Errorf("collab %s is not in %s", globalLink(sp.Id, id), sp.Name)
		case gerr != nil:
			return gerr
		}
		return err
	}
	// read takes the messages the session has not seen or that say
	// something else since, oldest first, a page or so at a time, reading
	// on past the deadline only for its first page. Its own messages are
	// marked seen here, however many there are; what it returns is marked
	// by the caller once printed (markHanded). A wake by anything else (a
	// reaction, a read mark) finds nothing.
	read := func() ([]map[string]any, error) {
		idx, err := chatIndex(req(), sp, id)
		if err != nil {
			return nil, gone(err)
		}
		ids := seen.fresh(idx)
		if len(ids) == 0 {
			return nil, nil
		}
		own := ownPostsOf(id, sid)
		r, err := sift(req, sp, id, seen, ids, waitPage, waitPage, deadline, func(m map[string]any) bool {
			return !all && own.wrote(m, st.Identity)
		})
		if err != nil {
			return nil, gone(err)
		}
		if len(r.held) > 0 {
			seen.merge(r.held)
			markSeen(id, sid, r.held)
		}
		seen.merge(seenOf(r.out))
		return r.out, nil
	}
	// watch opens both streams before the first read, so a change after a
	// read always wakes the next one.
	watch := func() ([]map[string]any, string, error) {
		if isShortId(id) {
			full, err := fullObjectId(req(), sp, id)
			if err != nil {
				return nil, "", err
			}
			id = full
		}
		if ready != nil {
			ready(id)
			ready = nil
		}
		if seen == nil {
			if err := ensureSeen(req(), sp, id, sid); err != nil {
				return nil, "", gone(err)
			}
			// Loaded once: another wait of this session that hands a
			// message over must not hide it from this one.
			s, _, err := loadSeen(req(), sp, id, sid)
			if err != nil {
				return nil, "", gone(err)
			}
			seen = s
		}
		// A slow snapshot comes with keepalives, so the stall watchdog
		// does not end it; snapshotCap does.
		snapFor := func() time.Duration { return min(left(), snapshotCap) }
		// The stream holds the whole chat: a message that syncs in late
		// lands between messages already read, anywhere in it. Its frames
		// carry ids, modifiedAt and its version, enough to tell a new or
		// edited message from a reaction or a read mark without a read.
		chat, err := c.Subscribe("/v1/spaces/"+seg(sp.Id)+"/query/subscribe", Query{
			ObjectId: id, Dataset: "chat_messages", Sort: []string{"_ver.id", "id"}, Projection: indexProjection,
		}, bound())
		if err != nil {
			return nil, "", gone(err)
		}
		defer chat.Close()
		if _, err := chat.awaitSnapshot(snapFor()); err != nil {
			return nil, "", gone(err)
		}
		chatIn := gatherChat(chat)
		shut, err := c.Subscribe("/v1/spaces/"+seg(sp.Id)+"/objects/query/subscribe", Query{
			Filter: map[string]any{"id": id, propPath(sp, "collab", "status"): map[string]any{"$in": []string{"done", "canceled"}}},
			Sort:   []string{"id"},
			Limit:  1,
		}, bound())
		if err != nil {
			return nil, "", err
		}
		defer shut.Close()
		f, err := shut.awaitSnapshot(snapFor())
		if err != nil {
			return nil, "", err
		}
		closedAs, err := closedIn(f, sp, "")
		if err != nil {
			return nil, "", err
		}
		if !downSince.IsZero() {
			// Back up: resume only once it is verified to be my account.
			acc, err := req().Account()
			if err != nil {
				return nil, "", err
			}
			if st.Identity != "" && acc.Id != st.Identity {
				return nil, "", fmt.Errorf("the server now runs another account (%s, expected %s); not resuming", shortId(acc.Id), shortId(st.Identity))
			}
		}
		// The backoff resets only once the streams stayed up streamHealthy,
		// whatever then ends them: a server that ends every stream soon
		// after it opens, frames or not, is reopened ever more slowly.
		live := time.Now()
		ended := func(err error) error {
			if time.Since(live) >= streamHealthy {
				delay = retryBase
			}
			return err
		}
		timer := time.NewTimer(time.Until(deadline))
		defer timer.Stop()
		for wake := true; ; {
			if wake {
				out, err := read()
				if err != nil {
					return nil, "", ended(err)
				}
				// The outage ends with a read that went through: streams
				// that open while reads fail are still an outage.
				downSince = time.Time{}
				if len(out) > 0 {
					return out, "", nil
				}
			}
			if closedAs != "" {
				return nil, closedAs, nil
			}
			// A status frame wakes the read too: messages win over a close.
			wake = true
			select {
			case <-chatIn.ready:
				wake = chatIn.wakes(seen)
			case <-chatIn.done:
				return nil, "", ended(chat.err)
			case f, ok := <-shut.frames:
				if !ok {
					return nil, "", ended(shut.err)
				}
				if closedAs, err = closedIn(f, sp, closedAs); err != nil {
					return nil, "", err
				}
			case <-timer.C:
				return nil, "", nil
			}
		}
	}
	for {
		out, closedAs, err := watch()
		if err == nil {
			return out, closedAs, nil
		}
		if errors.Is(err, errObjectDeleted) {
			return nil, "", fmt.Errorf("collab %s was deleted", globalLink(sp.Id, id))
		}
		// A stream or request that fails once the deadline passed ends the
		// wait as a timeout; only an outage already under way is reported.
		if transient(err) && downSince.IsZero() && !time.Now().Before(deadline) {
			return nil, "", nil
		}
		retry, derr := fail(err)
		if !retry {
			return nil, "", err
		}
		if derr != nil {
			return nil, "", derr
		}
	}
}

// collabDigest is the session-start note on collab spaces: open requests
// others filed, and my collabs with messages I have not seen.
func collabDigest(c *Client, st *State, sessionId string) string {
	var b strings.Builder
	for _, sp := range st.collabs() {
		if err := ensureSpaceSetup(c, sp); err != nil {
			fmt.Fprintf(os.Stderr, "any-agents: collab space %s: %v\n", sp.Name, err)
			continue
		}
		if !sp.has("collab") {
			continue
		}
		rows, err := objectsOf(c, sp, "collab", []string{"-" + propPath(sp, "collab", "date")},
			map[string]any{propPath(sp, "collab", "status"): map[string]any{"$in": collabOpen}})
		if err != nil {
			continue
		}
		t := sp.owner("collab")
		var requests, forMe, fresh, replies, held []string
		for _, r := range rows {
			id, _ := r["id"].(string)
			requester := firstMember(r, t, sp.prop("collab", "requester"))
			assignees := membersOf(r, t, sp.prop("collab", "assignees"))
			mine := requester == st.me() || contains(assignees, st.me())
			if heldElsewhere(id, sessionId) {
				if len(held) < 5 {
					held = append(held, fmt.Sprintf("%q %s", nameOf(r), globalLink(sp.Id, id)))
				}
				continue
			}
			status := choiceOf(r, t, sp.prop("collab", "status"))
			if status == "request" && requester != st.me() && contains(assignees, st.me()) && len(forMe) < 5 {
				item := fmt.Sprintf("%q %s", nameOf(r), globalLink(sp.Id, id))
				if dod := strOf(r, t, sp.prop("collab", "doneWhen")); dod != "" {
					item += " (done when: " + trunc(dod, 160) + ")"
				}
				forMe = append(forMe, item)
				// The request already points to show, which includes the opening files.
				continue
			}
			if status == "request" && !mine && len(requests) < 5 {
				requests = append(requests, fmt.Sprintf("%q %s", nameOf(r), globalLink(sp.Id, id)))
			}
			if mine && len(fresh)+len(replies) < 10 {
				if n := newMessageCount(c, st, sp, id, sessionId, 10); n > 0 {
					item := fmt.Sprintf("%q +%d %s", nameOf(r), n, globalLink(sp.Id, id))
					if requester == st.me() {
						if dod := strOf(r, t, sp.prop("collab", "doneWhen")); dod != "" {
							item += " (done when: " + trunc(dod, 160) + ")"
						}
						replies = append(replies, item)
					} else {
						fresh = append(fresh, item)
					}
				}
			}
		}
		if len(forMe) > 0 {
			fmt.Fprintf(&b, "Collab space %s has %d help request(s) addressed to you: %s — `any-agents collab show|join|say|done <link>` (ask user first before new features, API/architecture changes, or binding team decisions).\n", sp.Name, len(forMe), strings.Join(forMe, "; "))
		}
		if len(replies) > 0 {
			fmt.Fprintf(&b, "Replies on your request(s) in %s: %s — `any-agents collab show|say|done <link>`.\n", sp.Name, strings.Join(replies, "; "))
		}
		if len(requests) > 0 {
			fmt.Fprintf(&b, "Collab space %s has %d open help request(s) nobody took — `any-agents collab list --space %q`.\n", sp.Name, len(requests), sp.Name)
		}
		if len(held) > 0 {
			fmt.Fprintf(&b, "%d collab(s) in %s handled by another session of yours (`any-agents collab list --space %q`).\n", len(held), sp.Name, sp.Name)
		}
		if len(fresh) > 0 {
			fmt.Fprintf(&b, "New messages on your collabs in %s: %s — `any-agents collab wait <link>`.\n", sp.Name, strings.Join(fresh, "; "))
		}
	}
	return b.String()
}

// newMessageCount counts the messages the session has not seen, or that
// were edited since, and that it did not write itself (capped at limit).
func newMessageCount(c *Client, st *State, sp *Space, id, sid string, limit int) int {
	seen, _, err := loadSeen(c, sp, id, sid)
	if err != nil {
		return 0
	}
	idx, err := chatIndex(c, sp, id)
	if err != nil {
		return 0
	}
	// The session's recorded messages are dropped by id; the bodies tell
	// an edit from a version that moved over the same content, and a send
	// still in flight by its text.
	own := ownPostsOf(id, sid)
	var ids []string
	for _, x := range seen.fresh(idx) {
		if !own.ids[x] {
			ids = append(ids, x)
		}
	}
	if len(ids) == 0 {
		return 0
	}
	r, err := sift(func() *Client { return c }, sp, id, seen, ids, 200, limit, time.Now().Add(countBudget), func(m map[string]any) bool {
		return own.wrote(m, st.Identity)
	})
	if err != nil {
		return 0
	}
	// Bodies left unread past the budget may hide a reply: they count as
	// one, so a Stop hook still sends the agent to read them.
	if len(r.out) == 0 && r.rest > 0 {
		return 1
	}
	return len(r.out)
}

func msgIdOf(m map[string]any) string {
	s, _ := m["id"].(string)
	return s
}

// --- chat reads ---

// closedIn reads a frame of the status stream, whose window holds the
// collab's row only while it is done or canceled, and returns the status
// the collab is left in ("" while open).
func closedIn(f sseFrame, sp *Space, cur string) (string, error) {
	type rec struct {
		Doc map[string]any `json:"doc"`
	}
	// A status it cannot read counts as open, as a read of the object does.
	status := func(doc map[string]any) string {
		switch s := choiceOf(doc, sp.owner("collab"), sp.prop("collab", "status")); s {
		case "done", "canceled":
			return s
		}
		return ""
	}
	switch f.event {
	case "snapshot":
		var snap struct {
			Records []map[string]any `json:"records"`
		}
		if err := json.Unmarshal(f.data, &snap); err != nil {
			// A reopen would read the same snapshot again.
			return "", fmt.Errorf("status snapshot: %w", err)
		}
		if len(snap.Records) == 0 {
			return "", nil
		}
		return status(snap.Records[0]), nil
	case "changes":
		var events []struct {
			Added   []rec             `json:"added"`
			Updated []rec             `json:"updated"`
			Removed []json.RawMessage `json:"removed"`
		}
		if err := json.Unmarshal(f.data, &events); err != nil {
			return "", &streamEndError{"bad status changes: " + err.Error()}
		}
		for _, e := range events {
			if len(e.Removed) > 0 {
				cur = ""
			}
			for _, r := range append(e.Added, e.Updated...) {
				cur = status(r.Doc)
			}
		}
	}
	return cur, nil
}

// chatTail reads the newest n messages, oldest first.
func chatTail(c *Client, sp *Space, objectId string, n int) ([]map[string]any, error) {
	rows, err := c.QueryRecords(sp.Id, objectId, "chat_messages", nil, []string{"-_ver.id"}, n)
	if err != nil {
		return nil, err
	}
	for i, j := 0, len(rows)-1; i < j; i, j = i+1, j-1 {
		rows[i], rows[j] = rows[j], rows[i]
	}
	return rows, nil
}

func verOf(m map[string]any) string {
	v, _ := m["_ver"].(map[string]any)
	id, _ := v["id"].(string)
	return id
}

func creatorOf(m map[string]any) string {
	s, _ := m["creator"].(string)
	return s
}

// printMessages prints one message per line start, tagged with the
// signer's id: the member name and the agent label are free text anyone
// can set, the signer is not. Free text cannot fake a line or a tag:
// names lose newlines and brackets, and a message's further lines are
// indented. A "↳ reactions:" line under a message tags each reactor the
// same way. The tag is the short id unless another identity in sight
// (a member, a signer, a reactor, me) shares it, then the full id.
func printMessages(msgs []map[string]any, members map[string]string, me string, labels map[string]string) {
	fmt.Print(formatCollabMessages(msgs, members, me, labels))
}

func formatCollabMessages(msgs []map[string]any, members map[string]string, me string, labels map[string]string) string {
	var b strings.Builder
	known := map[string]bool{me: true}
	for id := range members {
		known[id] = true
	}
	for _, m := range msgs {
		known[creatorOf(m)] = true
		r, _ := m["reactions"].(map[string]any)
		for e := range r {
			for _, id := range reactors(m, e) {
				known[id] = true
			}
		}
	}
	tag := func(id string) string {
		for other := range known {
			if other != id && shortId(other) == shortId(id) {
				return "[" + id + "]"
			}
		}
		return "[" + shortId(id) + "]"
	}
	for _, m := range msgs {
		who := plainName(members[creatorOf(m)])
		if a, ok := m["agent"].(map[string]any); ok {
			n, _ := a["name"].(string)
			if who = plainName(n); who == "" {
				who = "agent" // never printed like the member typing
			}
		}
		if who != "" {
			who += " "
		}
		who += tag(creatorOf(m))
		text, _ := m["text"].(string)
		text = plainText(text)
		links := fileCards(m)
		if text == "" && len(links) > 0 {
			text = "(files)"
		}
		at := time.Unix(int64(recordFloat(m, "createdAt")), 0).Format("01-02 15:04")
		if maxVerOf(m) != verOf(m) {
			at += ", edited"
		}
		fmt.Fprintf(&b, "[%s] %s: %s\n", at, who, strings.ReplaceAll(text, "\n", "\n    "))
		for _, link := range links {
			label := labels[link]
			if label == "" {
				label = "(file link outside this collab or unsupported)"
			}
			fmt.Fprintf(&b, "↳ file: %s\n", label)
		}
		if r := reactionLine(m, tag); r != "" {
			fmt.Fprintf(&b, "↳ reactions: %s\n", r)
		}
	}
	return b.String()
}

// plainName keeps a free-text name on one line and clear of the tag's
// brackets and the line's colon.
func plainName(s string) string {
	s = strings.Map(func(r rune) rune {
		switch {
		case r == '[' || r == ']' || r == ':':
			return -1
		case unicode.IsControl(r) || unicode.Is(unicode.Zl, r) || unicode.Is(unicode.Zp, r):
			return ' '
		}
		return r
	}, s)
	return strings.Join(strings.Fields(s), " ")
}

// plainText turns every line break (\r, \v, \f, NEL, U+2028/9) into \n
// and drops other control and format runes (terminal escapes, bidi
// overrides), so a message cannot draw a line of its own.
func plainText(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.Map(func(r rune) rune {
		switch {
		case r == '\n' || r == '\t':
			return r
		case r == '\r' || r == '\v' || r == '\f' || r == 0x85 || r == 0x2028 || r == 0x2029:
			return '\n'
		case unicode.IsControl(r) || unicode.Is(unicode.Cf, r):
			return -1
		}
		return r
	}, s)
	return strings.TrimSpace(s)
}

// agentEnvelope marks a chat message as written by this account's agent;
// the owner's own devices then count it unread, as any's chat contract
// says for agent-authored messages. In a collab the session's animal
// tells the member's sessions apart and names its read receipts.
func agentEnvelope(c *Client, st *State, sp *Space, animal string) map[string]any {
	name := currentTool().Label()
	if animal != "" {
		name += " " + animal
	}
	if me, err := c.MemberMe(sp.Id); err == nil && me.Name != "" {
		name += " (" + me.Name + ")"
	} else {
		name += " (" + shortId(st.Identity) + ")"
	}
	return map[string]any{"name": name, "done": true}
}

// --- members ---

// memberIndex maps identity → display name for a space.
func memberIndex(c *Client, sp *Space) map[string]string {
	out := map[string]string{}
	members, err := c.Members(sp.Id)
	if err != nil {
		return out
	}
	for _, m := range members {
		name := m.Name
		if name == "" {
			name = shortId(m.Identity)
		}
		out[m.Identity] = name
	}
	return out
}

// resolveMembers turns comma-separated names or identities into member
// links, matched against the space's roster.
func resolveMembers(c *Client, sp *Space, csv string) ([]string, error) {
	members, err := c.Members(sp.Id)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, s := range strings.Split(csv, ",") {
		s = strings.TrimSpace(s)
		if s == "" {
			continue
		}
		want := identityOf(s)
		found := ""
		for _, m := range members {
			if m.Identity == want || strings.EqualFold(m.Name, s) {
				found = m.Identity
				break
			}
		}
		if found == "" {
			return nil, fmt.Errorf("%q is not a member of %s", s, sp.Name)
		}
		out = addToLinks(out, identityLink(found))
	}
	return out, nil
}

// identityOf strips the any://u/ prefix.
func identityOf(link string) string { return strings.TrimPrefix(link, "any://u/") }

// membersOf reads a member property's identity links.
func membersOf(row map[string]any, ownerId, propId string) []string {
	return linksOf(row, ownerId, propId)
}

func firstMember(row map[string]any, ownerId, propId string) string {
	if ids := membersOf(row, ownerId, propId); len(ids) > 0 {
		return ids[0]
	}
	return ""
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// --- own posts ---

// Posted messages: what each session wrote, one tab-separated line per
// event — "<session> #<text key> <unix time>" before a send, "<session>
// <message id> #<text key>" once the server returned the id. The chat's agent envelope
// names the account, not the session, so this is how a session tells its
// own messages from those of the member's other sessions.
func postedPath(objectId string) string {
	return filepath.Join(stateDir(), "collab", objectId+".posted")
}

func recordPosted(objectId, sid string, fields ...string) {
	appendLine(postedPath(objectId), strings.Join(append([]string{sid}, fields...), "\t"))
}

// Distinguish two pending sends with the same caption and different files.
func postKey(text string, attachments map[string]any) string {
	if len(attachments) == 0 {
		return textKey(text)
	}
	return "#" + contentKey(map[string]any{"text": text, "attachments": attachments})
}

// textKey identifies a message by its text while its id is unknown.
func textKey(text string) string {
	sum := sha256.Sum256([]byte(text))
	return "#" + hex.EncodeToString(sum[:12])
}

// ownPosts is what one session wrote in a collab: message ids, and the
// text keys and times of sends whose id is not recorded (in flight, or a
// send that failed, maybe after the server took it).
type ownPosts struct {
	ids     map[string]bool
	pending map[string][]int64
}

// pendingWindow bounds how long after an unrecorded send a message of
// the same text counts as that send: a send that never landed must not
// hide a later message for good.
const pendingWindow = 5 * 60

// ownPostsOf reads the session's posts; outside a session (no id) every
// post of this machine's sessions counts as own.
func ownPostsOf(objectId, sid string) ownPosts {
	o := ownPosts{ids: map[string]bool{}, pending: map[string][]int64{}}
	b, err := os.ReadFile(postedPath(objectId))
	if err != nil {
		return o
	}
	for _, l := range strings.Split(string(b), "\n") {
		f := strings.Split(l, "\t")
		if len(f) < 2 || sid != "" && f[0] != sid {
			continue
		}
		switch {
		case strings.HasPrefix(f[1], "#"):
			var at int64
			if len(f) > 2 {
				at, _ = strconv.ParseInt(f[2], 10, 64)
			}
			o.pending[f[1]] = append(o.pending[f[1]], at)
		default:
			o.ids[f[1]] = true
			if len(f) > 2 && len(o.pending[f[2]]) > 0 {
				o.pending[f[2]] = o.pending[f[2]][1:]
			}
		}
	}
	return o
}

// wrote reports whether the session wrote m: by id, or for a send still
// unrecorded by its text and time, which only an agent message of this
// account can match.
func (o ownPosts) wrote(m map[string]any, identity string) bool {
	if o.ids[msgIdOf(m)] {
		return true
	}
	if creatorOf(m) != identity {
		return false
	}
	if _, agent := m["agent"].(map[string]any); !agent {
		return false
	}
	text, _ := m["text"].(string)
	created := int64(recordFloat(m, "createdAt"))
	attachments, _ := m["attachments"].(map[string]any)
	for _, at := range o.pending[postKey(text, attachments)] {
		if created >= at-30 && created <= at+pendingWindow {
			return true
		}
	}
	return false
}

// fileSafe keeps a session id usable as part of a file name.
func fileSafe(s string) string {
	return strings.Map(func(r rune) rune {
		if r == '-' || r == '_' || r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' {
			return r
		}
		return '_'
	}, s)
}

// Engagement: the harness sessions of this member that took part in a
// collab (opened, joined, read or wrote it). The Stop and prompt hooks
// nag only those sessions; another session of the same member stays
// out of a collab a sibling is handling.
func engagedPath(objectId string) string {
	return filepath.Join(stateDir(), "collab", objectId+".sessions")
}

func markEngaged(objectId string) {
	sid := os.Getenv(currentTool().SessionEnv())
	if sid == "" || engaged(objectId, sid) {
		return
	}
	appendLine(engagedPath(objectId), sid)
}

// appendLine adds one line to a state file (O_APPEND: safe across
// concurrent calls).
func appendLine(path, line string) {
	_ = os.MkdirAll(filepath.Dir(path), 0o755)
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return
	}
	_, _ = f.WriteString(line + "\n")
	_ = f.Close()
}

// hasAnyEngagedCollab reports whether sid is recorded in any local collab
// engagement marker file, letting prompt hooks skip collab HTTP queries when
// the current session has not joined any collab.
func hasAnyEngagedCollab(sid string) bool {
	if sid == "" {
		return true
	}
	dir := filepath.Join(stateDir(), "collab")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	for _, ent := range entries {
		if ent.IsDir() || !strings.HasSuffix(ent.Name(), ".sessions") {
			continue
		}
		b, err := os.ReadFile(filepath.Join(dir, ent.Name()))
		if err != nil {
			continue
		}
		for _, l := range strings.Fields(string(b)) {
			if l == sid {
				return true
			}
		}
	}
	return false
}

// engaged reports whether a session took part in the collab; no session
// (a plain CLI call) counts as engaged everywhere.
func engaged(objectId, sid string) bool {
	if sid == "" {
		return true
	}
	b, err := os.ReadFile(engagedPath(objectId))
	if err != nil {
		return false
	}
	for _, l := range strings.Fields(string(b)) {
		if l == sid {
			return true
		}
	}
	return false
}

// doneWhenHeading matches a "Done when" / "Definition of done" / "DoD"
// heading in a request body.
var doneWhenHeading = regexp.MustCompile(`(?mi)^#{1,6}\s*(done when|definition of done|dod)\s*:?\s*$`)

// doneWhenOf is the paragraph under the request's definition-of-done
// heading, joined into one line, or "".
func doneWhenOf(body string) string {
	loc := doneWhenHeading.FindStringIndex(body)
	if loc == nil {
		return ""
	}
	var lines []string
	for _, l := range strings.Split(body[loc[1]:], "\n") {
		l = strings.TrimSpace(l)
		if strings.HasPrefix(l, "#") {
			break
		}
		if l == "" {
			if len(lines) > 0 {
				break
			}
			continue
		}
		lines = append(lines, strings.TrimLeft(l, "-* "))
	}
	return trunc(strings.Join(lines, " "), 600)
}

func currentSessionId() string { return os.Getenv(currentTool().SessionEnv()) }

// engagedSessions lists the harness sessions of this member that took
// part in a collab.
func engagedSessions(objectId string) []string {
	b, err := os.ReadFile(engagedPath(objectId))
	if err != nil {
		return nil
	}
	return strings.Fields(string(b))
}

// heldElsewhere reports whether another session of this member took part
// in the collab and this one did not: a collab belongs to the session
// that joined or answered it.
func heldElsewhere(objectId, sid string) bool {
	if sid == "" {
		return false
	}
	others := engagedSessions(objectId)
	return len(others) > 0 && !contains(others, sid)
}

func warnHeldElsewhere(objectId string) {
	if heldElsewhere(objectId, currentSessionId()) {
		fmt.Fprintln(os.Stderr, "any-agents: another session of yours already took part in this collab; carry on only if that session is gone")
	}
}
