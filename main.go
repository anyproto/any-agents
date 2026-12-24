package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const usage = `any-agents — shared context for coding agents, backed by any spaces

  install [--tool claude|codex|antigravity|all] [--all] [--dry-run] [--keep-multimem|--retire-multimem] [--create-space] [--addr HOST:PORT]
  uninstall [--tool claude|codex|antigravity|all] [--all] [--dry-run]   remove any-connect hooks/MCP and restore retired entries
  status | version             show state / versions
  pull [dir] [--allow-deletions]   mirror memories + config down     (session-start hook)
  push [dir]                   mirror memories + config up            (session-end / post-tool hooks)
  search <query> [-n N] [--json] [--space S]

  doc  add <file|->  [--title T] [--kind K] [--project P] [--linear L] [--related ID,…] [--new] [--space S]
  doc  list [--kind K] [--project P] [--all] [--space S] | show <id> | append <id> <text|file|-> | edit <id> --old S --new S
  doc  archive <id> | link <id> <objectId>
  task add <file|->  [--title T] [--project P] [--priority PR] [--assignee M] [--target HOST] [--space S]
  task list [--all] [--mine] [--project P] [--space S] | show <id> | start <id> | done <id> | cancel <id> | link <id> <objectId>
  plan add [<taskId>] <file|-> [--status draft|approved] [--replace] | list [--all] | show <id> | approve <id> | done <id>
  session note <text|file|-> | show | update [--summary S] [--title T] [--linear KEYS] | list [--project P] | transcript [-o FILE]   (-s ID)
  session share --space S [--transcript]     copy this session's page into a collab space
  collab open <file|-> --space S [--title T] [--to MEMBER,…] [--project P] [--linear L] [--attach PATH]…
  collab list [--space S] [--mine] [--status X] | show <id> [-n N] | join <id> | say <id> <text|file|-> [--attach PATH]…
  collab wait <id> [--timeout D] | done <id> --met EVIDENCE [--attach PATH]… | cancel <id>
  collab files <id> | get <id> <filename|file-id> -o PATH [--timeout D]
  memory share <slug|file.md> --space S [--scope P] | list [--space S] [--scope P] | unshare <slug> --space S
  space list | add <name|id> | create <name> | remove <name|id>
  project list | show <scope> [--space S]      machine list
  linear list [--all] | show <KEY> | sync [KEY…]      Linear issue objects (enriched via linctl)
  stats [project] [--global] [--days N]     feedback <text> [--kind K] [--ref ID]     gc [--apply]     eval [--golden FILE]
  hook [--tool T] session-start|session-end|post-tool|prompt|stop|compact|child-start
  any-connect bind --space S [--project P] [--alias REPO,…] [--confirm-local]
  any-connect seat [--reach equal|wider|narrowed_pending_isolation] [--transcript full|metadata-only] [--repo-transcript REPO=MODE] [--show]
  any-connect context|search|read|record|ask|mcp|review

Ids accept an object id or an any://o/<space>/<id> link; a link names its space.
Aliases: save = doc add · prompt = task · scratch append|show = session note|show
Env: ANY_AGENTS_ADDR (default: the running server recorded in ~/.any/*/server.addr, else 127.0.0.1:2046), ANY_AGENTS_SPACE (Agents), ANY_AGENTS_RAG_MIN (0.90, on the server's 0–1 hybrid score), ANY_AGENTS_TOOL (claude), ANY_AGENTS_HOME (~/.any-agents)
`

func main() {
	if len(os.Args) < 2 {
		fmt.Fprint(os.Stderr, usage)
		os.Exit(1)
	}
	args := os.Args[2:]
	switch os.Args[1] {
	case "install":
		cmdInstall(args)
	case "uninstall":
		cmdUninstall(args)
	case "status":
		cmdStatus()
	case "version":
		fmt.Println("any-agents", version)
	case "pull":
		cmdPull(args)
	case "push":
		cmdPush(args)
	case "search":
		cmdSearch(args)
	case "doc":
		cmdDoc(args)
	case "save":
		cmdDoc(append([]string{"add"}, args...))
	case "task", "prompt":
		cmdTask(args)
	case "plan":
		cmdPlan(args)
	case "session":
		cmdSession(args)
	case "scratch":
		if len(args) > 0 && args[0] == "append" {
			args[0] = "note"
		}
		cmdSession(args)
	case "collab":
		cmdCollab(args)
	case "memory":
		cmdMemory(args)
	case "release":
		cmdRelease(args)
	case "space":
		cmdSpace(args)
	case "project":
		cmdProject(args)
	case "machine":
		cmdMachine(args)
	case "linear":
		cmdLinear(args)
	case "stats":
		cmdStats(args)
	case "feedback":
		cmdFeedback(args)
	case "gc":
		cmdGC(args)
	case "eval":
		cmdEval(args)
	case "bind":
		cmdConnectBind(args)
	case "seat":
		cmdConnectSeat(args)
	case "mcp":
		cmdMCP(args)
	case "review":
		cmdReview(args)
	case "context":
		cmdConnectContext(args)
	case "read":
		cmdConnectRead(args)
	case "record":
		cmdConnectRecord(args)
	case "ask":
		cmdConnectAsk(args)
	case "hook":
		fs, pos := parseArgs("hook", args, func(fs *flag.FlagSet) {
			fs.String("tool", "", "the harness that fired the hook (default: $ANY_AGENTS_TOOL, claude)")
		})
		if len(pos) < 1 {
			fatal(fmt.Errorf("hook needs a name"))
		}
		if t := fs.Lookup("tool").Value.String(); t != "" {
			_ = os.Setenv("ANY_AGENTS_TOOL", t)
		}
		tool := currentTool()
		switch pos[0] {
		case "session-start":
			hookSessionStart(tool)
		case "session-end":
			hookSessionEnd(tool)
		case "post-tool":
			hookPostTool(tool)
		case "prompt":
			hookPrompt(tool)
		case "stop":
			hookStop(tool)
		case "compact":
			hookCompact(tool)
		case "child-start":
			hookChildStart(tool)
		default:
			fatal(fmt.Errorf("unknown hook %q", pos[0]))
		}
	default:
		fmt.Fprint(os.Stderr, usage)
		os.Exit(1)
	}
}

func cmdInstall(args []string) {
	fs, _ := parseArgs("install", args, func(fs *flag.FlagSet) {
		fs.String("tool", "", "install hooks and MCP for this harness (claude, codex, antigravity, or all)")
		fs.Bool("all", false, "install for claude, codex, and antigravity")
		fs.Bool("dry-run", false, "print the install plan and run preflight verification without modifying files")
		fs.Bool("keep-multimem", true, "keep Multimem hooks/MCP/plugin/skill active (default)")
		fs.Bool("retire-multimem", false, "retire existing Multimem hooks/MCP/plugin/skill into a reversible receipt")
		fs.Bool("create-space", false, "create the private space when this account does not have it yet")
		fs.String("addr", "", "pin the any server's address (host:port) for every later call; auto returns to discovery")
	})
	selectedTools := resolveInstallTools(fs.Lookup("tool").Value.String(), fs.Lookup("all").Value.String() == "true")
	dryRun := fs.Lookup("dry-run").Value.String() == "true"
	keepMultimem := fs.Lookup("keep-multimem").Value.String() == "true" && fs.Lookup("retire-multimem").Value.String() != "true"
	createSpace := fs.Lookup("create-space").Value.String() == "true"
	addrFlag := fs.Lookup("addr").Value.String()

	if err := runConnectInstall(selectedTools, installOptions{
		DryRun:       dryRun,
		KeepMultimem: keepMultimem,
		CreateSpace:  createSpace,
		AddrFlag:     addrFlag,
	}); err != nil {
		fatal(err)
	}
}

// installBinary copies the running executable to a stable location so
// hooks keep working when the build tree moves. It installs both
// any-connect and any-agents in the same bin dir, backing up any prior
// differing any-agents binary once so uninstall can restore it cleanly.
func installBinary() (string, error) {
	self, err := os.Executable()
	if err != nil {
		return "", err
	}
	home, _ := os.UserHomeDir()
	h := os.Getenv("ANY_AGENTS_HOME")
	dst := filepath.Join(home, ".local", "bin", "any-connect")
	if h != "" {
		dst = filepath.Join(h, "bin", "any-connect")
	}
	compatDst := filepath.Join(filepath.Dir(dst), "any-agents")
	data, err := os.ReadFile(self)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return "", err
	}
	if self != dst {
		tmp := dst + ".tmp"
		if err := os.WriteFile(tmp, data, 0o755); err != nil {
			return "", err
		}
		if err := os.Rename(tmp, dst); err != nil {
			return "", err
		}
	}
	if self != compatDst {
		if prev, rerr := os.ReadFile(compatDst); rerr == nil && !bytes.Equal(prev, data) {
			backup := filepath.Join(stateDir(), "retired", "bin", "any-agents")
			if _, serr := os.Stat(backup); os.IsNotExist(serr) {
				if err := os.MkdirAll(filepath.Dir(backup), 0o700); err != nil {
					return "", err
				}
				if err := os.WriteFile(backup, prev, 0o755); err != nil {
					return "", err
				}
			}
		}
		tmp := compatDst + ".tmp"
		if err := os.WriteFile(tmp, data, 0o755); err != nil {
			return "", err
		}
		if err := os.Rename(tmp, compatDst); err != nil {
			return "", err
		}
	}
	return dst, nil
}

func restoreLegacyBinary() error {
	backup := filepath.Join(stateDir(), "retired", "bin", "any-agents")
	prev, err := os.ReadFile(backup)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	dst := filepath.Join(filepath.Dir(plannedBinaryPath()), "any-agents")
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	tmp := dst + ".tmp"
	if err := os.WriteFile(tmp, prev, 0o755); err != nil {
		return err
	}
	if err := os.Rename(tmp, dst); err != nil {
		return err
	}
	_ = os.Remove(backup)
	return nil
}

func cmdStatus() {
	c := NewClient()
	if err := c.Health(); err != nil {
		fatal(fmt.Errorf("any server not reachable at %s: %w", c.base, err))
	}
	st, err := loadState()
	if err != nil {
		fatal(err)
	}
	fmt.Printf("server: %s (%s)\n", strings.TrimPrefix(c.base, "http://"), resolvedAddrSource)
	b, _ := json.MarshalIndent(st, "", "  ")
	fmt.Println(string(b))
	if sp := st.private(); sp == nil || !sp.ready() {
		fmt.Println("not installed — run `any-agents install`")
	}
}

func cmdSpace(args []string) {
	if len(args) == 0 {
		fatal(fmt.Errorf("usage: space list|add <name|id>|create <name>|remove <name|id>"))
	}
	c := NewClient()
	st := mustSetup(c)
	switch args[0] {
	case "list":
		for _, sp := range append([]*Space{st.private()}, st.collabs()...) {
			collab := "collabs on"
			if !sp.has("collab") {
				collab = "collabs off"
			}
			fmt.Printf("%s  %-8s %-24s %s\n", sp.Id, sp.Kind, pad(sp.Name, 24), collab)
		}
	case "add":
		if len(args) < 2 {
			fatal(fmt.Errorf("space add <name|id>"))
		}
		sp, err := addCollabSpace(c, st, args[1])
		if err != nil {
			fatal(err)
		}
		fmt.Printf("%s  %s set up as a collab space\n", sp.Id, sp.Name)
	case "create":
		if len(args) < 2 {
			fatal(fmt.Errorf("space create <name>"))
		}
		id, err := c.CreateSpace(args[1], "Shared context of a team's coding agents (managed by any-agents)")
		if err != nil {
			fatal(err)
		}
		st.addSpace(id, args[1], kindCollab).Created = true
		sp, err := addCollabSpace(c, st, id)
		if err != nil {
			fatal(err)
		}
		fmt.Printf("%s  %s created; invite members with `any invite create %s`\n", sp.Id, sp.Name, sp.Id)
	case "remove":
		if len(args) < 2 {
			fatal(fmt.Errorf("space remove <name|id>"))
		}
		sp := spaceOf(st, args[1])
		if sp.Kind == kindPrivate {
			fatal(fmt.Errorf("the private space cannot be removed"))
		}
		delete(st.Spaces, sp.Id)
		if err := st.save(); err != nil {
			fatal(err)
		}
		fmt.Printf("%s forgotten on this machine (the space itself is untouched)\n", sp.Name)
	default:
		fatal(fmt.Errorf("unknown space command %q", args[0]))
	}
}

func projectDirArg(pos []string) string {
	if len(pos) > 0 {
		return pos[0]
	}
	cwd, _ := os.Getwd()
	return cwd
}

func cmdPull(args []string) {
	fs, pos := parseArgs("pull", args, func(fs *flag.FlagSet) {
		fs.Bool("allow-deletions", false, "honor a remote that lost most of its records")
	})
	c := NewClient()
	st := mustSetup(c)
	sp := st.private()
	shared := pullSharedMemory(c, st, projectDirArg(pos))
	n, err := pullMemory(c, sp, projectDirArg(pos), fs.Lookup("allow-deletions").Value.String() == "true", shared)
	if err != nil {
		fatal(err)
	}
	fmt.Printf("%d memories in scope, %d shared set(s)\n", n, len(shared))
	if a, err := pullConfig(c, sp); err != nil {
		fatal(err)
	} else if a > 0 {
		fmt.Printf("%d config file(s) updated\n", a)
	}
}

func cmdPush(args []string) {
	_, pos := parseArgs("push", args, func(fs *flag.FlagSet) {})
	c := NewClient()
	st := mustSetup(c)
	sp := st.private()
	if err := pushMemory(c, sp, projectDirArg(pos)); err != nil {
		fatal(err)
	}
	if err := pushSharedMemory(c, st, projectDirArg(pos)); err != nil {
		fatal(err)
	}
	if err := pushConfig(c, sp); err != nil {
		fatal(err)
	}
	fmt.Println("pushed")
}

func cmdSearch(args []string) {
	fs, pos := parseArgs("search", args, func(fs *flag.FlagSet) {
		fs.Int("n", 8, "max hits")
		fs.Bool("json", false, "raw JSON hits")
		spaceFlag(fs)
	})
	if len(pos) == 0 {
		fatal(fmt.Errorf("search <query>"))
	}
	c := NewClient()
	st := mustSetup(c)
	sp := spaceOf(st, fs.Lookup("space").Value.String())
	query := ""
	for i, p := range pos {
		if i > 0 {
			query += " "
		}
		query += p
	}
	res, err := c.Search(sp.Id, query, atoi(fs.Lookup("n").Value.String()))
	if err != nil {
		fatal(err)
	}
	bumpStat("searches", 1)
	if fs.Lookup("json").Value.String() == "true" {
		b, _ := json.MarshalIndent(res, "", "  ")
		fmt.Println(string(b))
		return
	}
	for _, h := range res.Hits {
		if h.Scope == "props" {
			continue // FTS-only property noise; names, bodies and records carry the signal
		}
		fmt.Printf("%.3f  %s\n      %s\n", h.Score, hitLabel(c, sp, h), trunc(oneLine(h.Data), 300))
	}
	fmt.Fprintf(os.Stderr, "(%s, vector %s)\n", res.Mode, res.VectorStatus)
}

func oneLine(s string) string {
	out := make([]rune, 0, len(s))
	for _, r := range s {
		if r == '\n' || r == '\r' || r == '\t' {
			r = ' '
		}
		out = append(out, r)
	}
	return string(out)
}

func cmdConnectContext(args []string) {
	fs, _ := parseArgs("context", args, func(fs *flag.FlagSet) {
		fs.String("scope", "", "private | project | all")
		fs.String("session", "", "optional session token")
		fs.Int("max-items", 0, "optional digest item cap (0 = default)")
		fs.Int("budget-tokens", 0, "optional digest token budget (0 = default)")
		spaceFlag(fs)
	})
	c := NewClient()
	st := mustSetup(c)
	caller, err := ValidateCaller(c, fs.Lookup("session").Value.String(), nil)
	if err != nil {
		fatal(err)
	}
	maxItems := 0
	_, _ = fmt.Sscanf(fs.Lookup("max-items").Value.String(), "%d", &maxItems)
	budgetTokens := 0
	_, _ = fmt.Sscanf(fs.Lookup("budget-tokens").Value.String(), "%d", &budgetTokens)
	cwd, _ := os.Getwd()
	res, err := ConnectContext(c, st, caller, ContextArgs{
		Scope:        fs.Lookup("scope").Value.String(),
		Space:        fs.Lookup("space").Value.String(),
		Cwd:          cwd,
		Session:      fs.Lookup("session").Value.String(),
		MaxItems:     maxItems,
		BudgetTokens: budgetTokens,
	})
	if err != nil {
		fatal(err)
	}
	fmt.Print(res.Text)
}

func cmdConnectRead(args []string) {
	fs, pos := parseArgs("read", args, func(fs *flag.FlagSet) {
		fs.String("section", "", "optional markdown section heading")
		fs.Int("max-tokens", 1500, "token cap")
		fs.String("session", "", "optional session token")
	})
	if len(pos) < 1 {
		fatal(fmt.Errorf("read <space/object[@version]>"))
	}
	c := NewClient()
	st := mustSetup(c)
	caller, err := ValidateCaller(c, fs.Lookup("session").Value.String(), nil)
	if err != nil {
		fatal(err)
	}
	res, err := ConnectRead(c, st, caller, ReadArgs{
		Ref:       pos[0],
		Section:   fs.Lookup("section").Value.String(),
		MaxTokens: atoi(fs.Lookup("max-tokens").Value.String()),
		Session:   fs.Lookup("session").Value.String(),
	})
	if err != nil {
		fatal(err)
	}
	fmt.Print(res.Text)
}

func cmdConnectRecord(args []string) {
	fs, pos := parseArgs("record", args, func(fs *flag.FlagSet) {
		fs.String("kind", "", "decision | learning | session | doc | task | <bundleId>")
		fs.String("title", "", "title")
		fs.String("summary", "", "short summary")
		fs.String("body", "", "markdown body")
		fs.String("scope", "private", "private | project")
		fs.String("key", "", "optional subject key")
		fs.String("ref", "", "optional reference to update")
		fs.String("fields", "", "JSON object of kind-specific fields")
		fs.String("session", "", "optional session token")
		spaceFlag(fs)
	})
	kind := fs.Lookup("kind").Value.String()
	if kind == "" && len(pos) > 0 {
		kind = pos[0]
	}
	var fields map[string]any
	if raw := strings.TrimSpace(fs.Lookup("fields").Value.String()); raw != "" {
		if err := json.Unmarshal([]byte(raw), &fields); err != nil {
			fatal(fmt.Errorf("invalid --fields JSON: %w", err))
		}
	}
	c := NewClient()
	st := mustSetup(c)
	caller, err := ValidateCaller(c, fs.Lookup("session").Value.String(), nil)
	if err != nil {
		fatal(err)
	}
	cwd, _ := os.Getwd()
	res, err := ConnectRecord(c, st, caller, RecordArgs{
		Kind:    kind,
		Title:   fs.Lookup("title").Value.String(),
		Summary: fs.Lookup("summary").Value.String(),
		Body:    fs.Lookup("body").Value.String(),
		Scope:   fs.Lookup("scope").Value.String(),
		Space:   fs.Lookup("space").Value.String(),
		Key:     fs.Lookup("key").Value.String(),
		Ref:     fs.Lookup("ref").Value.String(),
		Cwd:     cwd,
		Fields:  fields,
		Session: fs.Lookup("session").Value.String(),
	})
	if err != nil {
		fatal(err)
	}
	fmt.Printf("%s\nref: %s\nstatus: %s\n", res.Receipt, res.Ref, res.Status)
}

func cmdConnectAsk(args []string) {
	fs, pos := parseArgs("ask", args, func(fs *flag.FlagSet) {
		fs.String("use", "snapshot", "snapshot | current")
		fs.String("session", "", "optional session token")
	})
	if len(pos) < 1 {
		fatal(fmt.Errorf("ask <question>"))
	}
	c := NewClient()
	st := mustSetup(c)
	caller, err := ValidateCaller(c, fs.Lookup("session").Value.String(), nil)
	if err != nil {
		fatal(err)
	}
	res, err := ConnectAsk(c, st, caller, AskArgs{
		Question: strings.Join(pos, " "),
		Use:      fs.Lookup("use").Value.String(),
		Session:  fs.Lookup("session").Value.String(),
	})
	if err != nil {
		fatal(err)
	}
	fmt.Println(res.Answer)
}

type stringSliceFlag []string

func (s *stringSliceFlag) String() string { return strings.Join(*s, ",") }
func (s *stringSliceFlag) Set(v string) error {
	for _, part := range strings.Split(v, ",") {
		if t := strings.TrimSpace(part); t != "" {
			*s = append(*s, t)
		}
	}
	return nil
}

func cmdConnectBind(args []string) {
	var aliases stringSliceFlag
	fs, pos := parseArgs("bind", args, func(fs *flag.FlagSet) {
		spaceFlag(fs)
		fs.String("project", "", "project scope key (default: canonical repo display name)")
		fs.Var(&aliases, "alias", "additional canonical repo ID or URL alias (repeatable or comma-separated)")
		fs.Bool("confirm-local", true, "also store personal routing confirmation in /v1/local on this device")
	})
	spaceVal := strings.TrimSpace(fs.Lookup("space").Value.String())
	if spaceVal == "" {
		fatal(fmt.Errorf("usage: any-connect bind --space <project-space> [--project <key>] [--alias <repo>...]"))
	}
	c := NewClient()
	st := mustSetup(c)
	sp, err := st.pick(spaceVal)
	if err != nil {
		fatal(err)
	}
	dir := projectDirArg(pos)
	confirmLocal := fs.Lookup("confirm-local").Value.String() == "true"
	route, err := BindProjectRepoWithKey(c, st, sp, dir, fs.Lookup("project").Value.String(), aliases, confirmLocal)
	if err != nil {
		fatal(err)
	}
	fmt.Printf("bound %s -> %s (%s/%s, term %s, rev %s)\n",
		route.CanonicalRepoID, route.Space.Name, route.Space.Id, route.ProjectID, route.OwnerTerm, route.BindingRevision)
}

func cmdConnectSeat(args []string) {
	var repoModes stringSliceFlag
	fs, _ := parseArgs("seat", args, func(fs *flag.FlagSet) {
		fs.String("reach", "", "seat reach: equal | wider | narrowed_pending_isolation | unknown")
		fs.String("transcript", "", "global transcript mode: full | metadata-only")
		fs.String("seat-id", "", "explicit seat identifier")
		fs.Var(&repoModes, "repo-transcript", "per-repo transcript override as <repo>=<full|metadata-only>")
		fs.Bool("show", false, "print effective seat config")
	})
	cfg := loadConnectConfig()
	changed := false
	if r := strings.TrimSpace(fs.Lookup("reach").Value.String()); r != "" {
		switch r {
		case seatReachEqual, seatReachWider, seatReachNarrowedPending, seatReachUnknown:
			cfg.SeatReach = r
			changed = true
		default:
			fatal(fmt.Errorf("invalid --reach %q (want equal|wider|narrowed_pending_isolation|unknown)", r))
		}
	}
	if tm := strings.TrimSpace(fs.Lookup("transcript").Value.String()); tm != "" {
		switch tm {
		case transcriptModeFull, transcriptModeMeta:
			cfg.TranscriptMode = tm
			changed = true
		default:
			fatal(fmt.Errorf("invalid --transcript %q (want full|metadata-only)", tm))
		}
	}
	if sid := strings.TrimSpace(fs.Lookup("seat-id").Value.String()); sid != "" {
		cfg.SeatID = sid
		changed = true
	}
	for _, entry := range repoModes {
		repoRaw, mode, ok := strings.Cut(entry, "=")
		if !ok || strings.TrimSpace(repoRaw) == "" || (mode != transcriptModeFull && mode != transcriptModeMeta) {
			fatal(fmt.Errorf("invalid --repo-transcript %q (want <repo>=full|metadata-only)", entry))
		}
		cfg.RepoTranscriptModes[normalizeRepoIDInput(repoRaw)] = mode
		changed = true
	}
	if changed {
		if err := saveConnectConfig(cfg); err != nil {
			fatal(err)
		}
	}
	b, _ := json.MarshalIndent(cfg, "", "  ")
	fmt.Println(string(b))
}
