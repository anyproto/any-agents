package main

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/anyproto/any-agents/internal/pureengine"
)

// ErrNoVerifiedProject is returned whenever automatic project routing has no
// single confirmed match among spaces readable by this seat.
// Callers must never disclose hidden candidates or silently fall back to private.
var ErrNoVerifiedProject = errors.New("No verified project")

const (
	localCollRoutingConfirmations = "connect_routing_confirmations"
	localCollNonGitBindings       = "connect_nongit_bindings"
	gitRepoIDConfigKey            = "anyconnect.repoid"
)

var scpRemoteRe = regexp.MustCompile(`^(?:[^@/\s]+@)?([^:/\s]+):(.+)$`)

// NormalizeNetworkOrigin canonicalizes a network git origin URL per 01-core-design.md D4:
//   - lowercase host
//   - preserve non-default port; drop only the transport's default port before dropping scheme
//   - preserve case-sensitive path
//   - strip credentials, query, fragment, and trailing ".git" (and trailing "/")
//
// Returns ("", false) for local filesystem paths or file:// URLs.
func NormalizeNetworkOrigin(raw string) (string, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", false
	}
	// Reject local filesystem paths and file:// URLs.
	if strings.HasPrefix(s, "/") || strings.HasPrefix(s, "./") || strings.HasPrefix(s, "../") || strings.HasPrefix(s, "~") {
		return "", false
	}
	lower := strings.ToLower(s)
	if strings.HasPrefix(lower, "file:") {
		return "", false
	}

	var scheme, host, port, path string

	if strings.Contains(s, "://") {
		u, err := url.Parse(s)
		if err != nil || u.Host == "" {
			return "", false
		}
		scheme = strings.ToLower(u.Scheme)
		if scheme == "file" {
			return "", false
		}
		host = strings.ToLower(u.Hostname())
		port = u.Port()
		path = u.Path
	} else if m := scpRemoteRe.FindStringSubmatch(s); m != nil {
		// SCP-like syntax: [user@]host:path (default transport is SSH port 22).
		// Reject Windows drive letters like C:\...
		if len(m[1]) == 1 {
			return "", false
		}
		scheme = "ssh"
		host = strings.ToLower(m[1])
		path = m[2]
		// Strip query/fragment if present in SCP path.
		if idx := strings.IndexAny(path, "?#"); idx >= 0 {
			path = path[:idx]
		}
	} else {
		return "", false
	}

	if host == "" {
		return "", false
	}

	// Drop transport default port ONLY; keep all non-default ports!
	defaultPort := map[string]string{
		"https":   "443",
		"http":    "80",
		"ssh":     "22",
		"git+ssh": "22",
		"ssh+git": "22",
		"git":     "9418",
	}[scheme]
	if port != "" && port == defaultPort {
		port = ""
	}

	// Normalize path: trim leading/trailing slashes and trailing ".git", preserving case!
	path = strings.TrimLeft(path, "/")
	path = strings.TrimRight(path, "/")
	path = strings.TrimSuffix(path, ".git")
	path = strings.TrimRight(path, "/")
	if path == "" {
		return "", false
	}

	hostPort := host
	if strings.Contains(host, ":") && !strings.HasPrefix(host, "[") {
		hostPort = "[" + host + "]"
	}
	if port != "" {
		hostPort += ":" + port
	}
	return hostPort + "/" + path, true
}

// RepoIdentity describes the D4 canonical identity of a checkout directory.
type RepoIdentity struct {
	CanonicalID string // empty for unbound non-Git folders or uninitialized local repos when createLocalID=false
	DisplayName string // last segment of network ID or parent dir of shared .git (never ".git")
	IsGit       bool
	IsLocalRepo bool
	CommonDir   string // absolute path to shared .git dir (kept device-local, never synced!)
	SharedCfg   string // path to shared git config (--git-path config, never config.worktree!)
}

var (
	repoIdentityCacheMu sync.Mutex
	repoIdentityCache   = map[string]RepoIdentity{}
)

// fastInspectGitDir resolves topLevel, commonDir, sharedCfg, originURL, and localRepoID
// without spawning git subprocesses for standard repositories and linked worktrees.
// Returns ok=false when the config contains include directives or insteadOf rewrites so
// git CLI handles them faithfully.
func fastInspectGitDir(dir string) (topLevel, commonDir, sharedCfg, originURL, localRepoID string, ok bool) {
	cur := canonicalPath(dir)
	var gitDir string
	for {
		dotGit := filepath.Join(cur, ".git")
		fi, err := os.Stat(dotGit)
		if err == nil {
			topLevel = cur
			if fi.IsDir() {
				if _, herr := os.Stat(filepath.Join(dotGit, "HEAD")); herr != nil {
					return "", "", "", "", "", false
				}
				gitDir = dotGit
				commonDir = canonicalPath(dotGit)
			} else if fi.Size() < 4096 {
				raw, rerr := os.ReadFile(dotGit)
				if rerr != nil {
					return "", "", "", "", "", false
				}
				line := strings.TrimSpace(string(raw))
				if !strings.HasPrefix(line, "gitdir:") {
					return "", "", "", "", "", false
				}
				gd := strings.TrimSpace(strings.TrimPrefix(line, "gitdir:"))
				if !filepath.IsAbs(gd) {
					gd = filepath.Join(cur, gd)
				}
				gitDir = canonicalPath(gd)
				commonDir = gitDir
				if cfi, cerr := os.Stat(filepath.Join(gitDir, "commondir")); cerr == nil && cfi.Size() < 4096 {
					if craw, crerr := os.ReadFile(filepath.Join(gitDir, "commondir")); crerr == nil {
						cd := strings.TrimSpace(string(craw))
						if cd != "" {
							if !filepath.IsAbs(cd) {
								cd = filepath.Join(gitDir, cd)
							}
							commonDir = canonicalPath(cd)
						}
					}
				}
			} else {
				return "", "", "", "", "", false
			}
			break
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return "", "", "", "", "", false
		}
		cur = parent
	}

	sharedCfg = filepath.Join(commonDir, "config")
	fi, err := os.Stat(sharedCfg)
	if err != nil {
		// Valid repo without a config file yet.
		return topLevel, commonDir, sharedCfg, "", "", true
	}
	if fi.Size() >= 256*1024 {
		return "", "", "", "", "", false
	}
	raw, err := os.ReadFile(sharedCfg)
	if err != nil {
		return "", "", "", "", "", false
	}
	text := string(raw)
	lowerText := strings.ToLower(text)
	if strings.Contains(lowerText, "[include") || strings.Contains(lowerText, "insteadof") {
		return "", "", "", "", "", false
	}

	section := ""
	for _, rawLine := range strings.Split(text, "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
			continue
		}
		if strings.HasPrefix(line, "[") {
			if end := strings.IndexByte(line, ']'); end > 0 {
				section = strings.ToLower(strings.TrimSpace(line[1:end]))
			}
			continue
		}
		k, v, hasEq := strings.Cut(line, "=")
		if !hasEq {
			continue
		}
		key := strings.ToLower(strings.TrimSpace(k))
		val := stripGitConfigValue(v)
		switch {
		case isGitConfigSection(section, "remote", "origin") && key == "url":
			originURL = val
		case section == "anyconnect" && key == "repoid":
			localRepoID = val
		}
	}
	return topLevel, commonDir, sharedCfg, originURL, localRepoID, true
}

func isGitConfigSection(section, kind, sub string) bool {
	if !strings.HasPrefix(section, kind) {
		return false
	}
	rest := strings.TrimSpace(strings.TrimPrefix(section, kind))
	if len(rest) < 2 || rest[0] != '"' || rest[len(rest)-1] != '"' {
		return false
	}
	return rest[1:len(rest)-1] == sub
}

func stripGitConfigValue(v string) string {
	s := strings.TrimSpace(v)
	inQuote := false
	escaped := false
	var out strings.Builder
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if escaped {
			out.WriteByte(ch)
			escaped = false
			continue
		}
		if ch == '\\' && inQuote {
			escaped = true
			continue
		}
		if ch == '"' {
			inQuote = !inQuote
			continue
		}
		if !inQuote && (ch == '#' || ch == ';') {
			break
		}
		out.WriteByte(ch)
	}
	return strings.TrimSpace(out.String())
}

// ResolveCanonicalRepo inspects dir per 01-core-design.md D4.
// When createLocalID is true (explicit bind/record only — NEVER from a hook!), a local-only
// git repo without an origin remote gets a random ID persisted in its shared git config file.
func ResolveCanonicalRepo(dir string, createLocalID bool) (RepoIdentity, error) {
	if dir == "" {
		var err error
		dir, err = os.Getwd()
		if err != nil {
			return RepoIdentity{}, err
		}
	}
	dir = canonicalPath(dir)

	if !createLocalID {
		repoIdentityCacheMu.Lock()
		cached, ok := repoIdentityCache[dir]
		repoIdentityCacheMu.Unlock()
		if ok {
			return cached, nil
		}
		if _, commonDir, sharedCfg, remoteRaw, localID, fastOK := fastInspectGitDir(dir); fastOK {
			localDisplay := filepath.Base(commonDir)
			if localDisplay == ".git" {
				localDisplay = filepath.Base(filepath.Dir(commonDir))
			}
			var ri RepoIdentity
			if remoteRaw != "" {
				if norm, nok := NormalizeNetworkOrigin(remoteRaw); nok {
					disp := norm
					if idx := strings.LastIndexByte(norm, '/'); idx >= 0 && idx+1 < len(norm) {
						disp = norm[idx+1:]
					}
					if disp == ".git" || disp == "" {
						disp = localDisplay
					}
					ri = RepoIdentity{
						CanonicalID: norm,
						DisplayName: disp,
						IsGit:       true,
						IsLocalRepo: false,
						CommonDir:   commonDir,
						SharedCfg:   sharedCfg,
					}
				}
			}
			if ri.CanonicalID == "" {
				ri = RepoIdentity{
					CanonicalID: localID,
					DisplayName: localDisplay,
					IsGit:       true,
					IsLocalRepo: true,
					CommonDir:   commonDir,
					SharedCfg:   sharedCfg,
				}
			}
			if ri.CanonicalID != "" {
				repoIdentityCacheMu.Lock()
				repoIdentityCache[dir] = ri
				repoIdentityCacheMu.Unlock()
			}
			return ri, nil
		}
	}

	// Check if dir is inside a Git repository via --git-common-dir [H8].
	commonOut, err := exec.Command("git", "-C", dir, "rev-parse", "--path-format=absolute", "--git-common-dir").Output()
	if err != nil {
		// Outside Git: no repo ID unless bound in /v1/local.
		base := filepath.Base(dir)
		if base == ".git" {
			base = filepath.Base(filepath.Dir(dir))
		}
		return RepoIdentity{
			CanonicalID: "",
			DisplayName: base,
			IsGit:       false,
		}, nil
	}
	commonDir := canonicalPath(strings.TrimSpace(string(commonOut)))

	// Resolve shared git config path via `git rev-parse --git-path config` [H8].
	cfgOut, err := exec.Command("git", "-C", dir, "rev-parse", "--git-path", "config").Output()
	sharedCfg := filepath.Join(commonDir, "config")
	if err == nil {
		p := strings.TrimSpace(string(cfgOut))
		if !filepath.IsAbs(p) {
			p = filepath.Join(dir, p)
		}
		sharedCfg = canonicalPath(p)
	}

	// Compute safe display name (never ".git"!).
	localDisplay := filepath.Base(commonDir)
	if localDisplay == ".git" {
		localDisplay = filepath.Base(filepath.Dir(commonDir))
	}

	// Check origin remote from the shared git config first so per-worktree
	// config.worktree overrides cannot split a repo's canonical ID (01 D4).
	remoteRaw := ""
	if out, rerr := exec.Command("git", "-C", dir, "config", "--file", sharedCfg, "--get", "remote.origin.url").Output(); rerr == nil {
		remoteRaw = strings.TrimSpace(string(out))
	} else if out, rerr := exec.Command("git", "-C", dir, "remote", "get-url", "origin").Output(); rerr == nil {
		remoteRaw = strings.TrimSpace(string(out))
	}
	if remoteRaw != "" {
		if norm, ok := NormalizeNetworkOrigin(remoteRaw); ok {
			disp := norm
			if idx := strings.LastIndexByte(norm, '/'); idx >= 0 && idx+1 < len(norm) {
				disp = norm[idx+1:]
			}
			if disp == ".git" || disp == "" {
				disp = localDisplay
			}
			return RepoIdentity{
				CanonicalID: norm,
				DisplayName: disp,
				IsGit:       true,
				IsLocalRepo: false,
				CommonDir:   commonDir,
				SharedCfg:   sharedCfg,
			}, nil
		}
	}

	// No network origin (no remote or local/file: remote) -> shared git config file [H8].
	id := ""
	if getOut, gerr := exec.Command("git", "-C", dir, "config", "--file", sharedCfg, "--get", gitRepoIDConfigKey).Output(); gerr == nil {
		id = strings.TrimSpace(string(getOut))
	}
	if id == "" && createLocalID {
		var rnd [16]byte
		if _, rerr := rand.Read(rnd[:]); rerr != nil {
			return RepoIdentity{}, fmt.Errorf("generate local repo id: %w", rerr)
		}
		id = "local:" + hex.EncodeToString(rnd[:])
		if setOut, serr := exec.Command("git", "-C", dir, "config", "--file", sharedCfg, gitRepoIDConfigKey, id).CombinedOutput(); serr != nil {
			return RepoIdentity{}, fmt.Errorf("write shared git config %s: %w (%s)", sharedCfg, serr, strings.TrimSpace(string(setOut)))
		}
		repoIdentityCacheMu.Lock()
		for k, v := range repoIdentityCache {
			if v.CommonDir == commonDir {
				delete(repoIdentityCache, k)
			}
		}
		repoIdentityCacheMu.Unlock()
	}

	ri := RepoIdentity{
		CanonicalID: id,
		DisplayName: localDisplay,
		IsGit:       true,
		IsLocalRepo: true,
		CommonDir:   commonDir,
		SharedCfg:   sharedCfg,
	}
	if ri.CanonicalID != "" {
		repoIdentityCacheMu.Lock()
		repoIdentityCache[dir] = ri
		repoIdentityCacheMu.Unlock()
	}
	return ri, nil
}

// RepoDisplayLabel returns the human-facing short label for a canonical repo ID,
// falling back to the full ID when visibleLabels contains a collision (01 D4).
func RepoDisplayLabel(canonicalID string, visibleLabels []string) string {
	if canonicalID == "" {
		return ""
	}
	short := canonicalID
	if idx := strings.LastIndexByte(canonicalID, '/'); idx >= 0 && idx+1 < len(canonicalID) {
		short = canonicalID[idx+1:]
	}
	if short == ".git" {
		short = canonicalID
	}
	count := 0
	for _, other := range visibleLabels {
		os := other
		if idx := strings.LastIndexByte(other, '/'); idx >= 0 && idx+1 < len(other) {
			os = other[idx+1:]
		}
		if os == short {
			count++
		}
	}
	if count > 1 {
		return canonicalID
	}
	return short
}

// --- Personal device-local confirmations & non-Git folder bindings in /v1/local ---

func loadLocalRoutingConfirmations(c *Client) (map[string]pureengine.LocalBindingConfirmation, bool, error) {
	rows, err := c.LocalQueryAll("account", "", localCollRoutingConfirmations, nil)
	if err != nil {
		if isLocalDisabled(err) {
			return nil, true, nil
		}
		return nil, false, err
	}
	out := make(map[string]pureengine.LocalBindingConfirmation, len(rows))
	for _, r := range rows {
		spID, _ := r["spaceId"].(string)
		projID, _ := r["projectId"].(string)
		if spID == "" || projID == "" {
			continue
		}
		conf, _ := r["confirmed"].(bool)
		canon, _ := r["canonicalRepoId"].(string)
		alias, _ := r["matchedAlias"].(string)
		term, _ := r["ownerTerm"].(string)
		rev, _ := r["bindingRevision"].(string)
		out[spID+"/"+projID] = pureengine.LocalBindingConfirmation{
			SpaceID:         spID,
			ProjectID:       projID,
			CanonicalRepoID: canon,
			MatchedAlias:    alias,
			OwnerTerm:       term,
			BindingRevision: rev,
			Confirmed:       conf,
		}
	}
	return out, false, nil
}

func saveLocalRoutingConfirmation(c *Client, conf pureengine.LocalBindingConfirmation) error {
	if err := c.LocalEnsureCollection("account", "", localCollRoutingConfirmations, nil); err != nil {
		return err
	}
	doc := map[string]any{
		"id":              conf.SpaceID + "/" + conf.ProjectID,
		"spaceId":         conf.SpaceID,
		"projectId":       conf.ProjectID,
		"canonicalRepoId": conf.CanonicalRepoID,
		"matchedAlias":    conf.MatchedAlias,
		"ownerTerm":       conf.OwnerTerm,
		"bindingRevision": conf.BindingRevision,
		"confirmed":       conf.Confirmed,
	}
	return c.LocalUpsert("account", "", localCollRoutingConfirmations, []map[string]any{doc})
}

func loadNonGitFolderBinding(c *Client, dir string) (spaceID, projectID, repoID string, localDisabled bool, err error) {
	if err := c.LocalEnsureCollection("account", "", localCollNonGitBindings, nil); err != nil {
		if isLocalDisabled(err) {
			return "", "", "", true, nil
		}
		return "", "", "", false, err
	}
	key := canonicalPath(dir)
	doc, ok, err := c.LocalGet("account", "", localCollNonGitBindings, key)
	if err != nil {
		if isLocalDisabled(err) {
			return "", "", "", true, nil
		}
		return "", "", "", false, err
	}
	if !ok || doc == nil {
		return "", "", "", false, nil
	}
	spaceID, _ = doc["spaceId"].(string)
	projectID, _ = doc["projectId"].(string)
	repoID, _ = doc["repoId"].(string)
	return spaceID, projectID, repoID, false, nil
}

func saveNonGitFolderBinding(c *Client, dir, spaceID, projectID, repoID string) error {
	if err := c.LocalEnsureCollection("account", "", localCollNonGitBindings, nil); err != nil {
		return err
	}
	key := canonicalPath(dir)
	return c.LocalUpsert("account", "", localCollNonGitBindings, []map[string]any{{
		"id":        key,
		"path":      key,
		"spaceId":   spaceID,
		"projectId": projectID,
		"repoId":    repoID,
	}})
}

// ResolvedRoute captures the verified destination for a project-scoped operation.
type ResolvedRoute struct {
	Space           *Space
	ProjectID       string
	CanonicalRepoID string
	OwnerTerm       string
	BindingRevision string
}

// ResolveProjectRoute resolves a project-scoped destination using ONLY readable spaces,
// owner-signed agents-project/v1 bindings, and personal confirmations in /v1/local.
// Returns ErrNoVerifiedProject ("No verified project") on missing, unconfirmed, or ambiguous match
// without revealing hidden candidates or falling back to private.
func ResolveProjectRoute(c *Client, st *State, cwd string, explicitSpace string) (*ResolvedRoute, error) {
	if explicitSpace != "" {
		sp, err := st.pick(explicitSpace)
		if err != nil || !spaceReadableBySeat(st, sp.Id) {
			return nil, ErrNoVerifiedProject
		}
		ri, _ := ResolveCanonicalRepo(cwd, false)
		return &ResolvedRoute{Space: sp, CanonicalRepoID: ri.CanonicalID}, nil
	}
	ri, err := ResolveCanonicalRepo(cwd, false)
	if err != nil {
		return nil, ErrNoVerifiedProject
	}
	route, _, _, err := resolveCheckoutRoute(c, st, cwd, ri, nil, false)
	return route, err
}

// Use the same checkout observation for routing and prompt-time scope checks.
// Unbound directories have no persistent identity and must not be cached.
func resolveCheckoutRoute(
	c *Client,
	st *State,
	cwd string,
	ri RepoIdentity,
	preloadedBindings map[string]pureengine.LocalBindingConfirmation,
	hasPreloaded bool,
) (*ResolvedRoute, map[string]pureengine.LocalBindingConfirmation, bool, error) {
	// Non-Git folder: only matches if explicitly bound in /v1/local.
	if !ri.IsGit {
		spID, projID, repoID, disabled, lerr := loadNonGitFolderBinding(c, cwd)
		if disabled || lerr != nil || spID == "" {
			return nil, preloadedBindings, disabled, ErrNoVerifiedProject
		}
		sp := st.space(spID)
		if sp == nil || !spaceReadableBySeat(st, sp.Id) {
			return nil, preloadedBindings, false, ErrNoVerifiedProject
		}
		return &ResolvedRoute{
			Space:           sp,
			ProjectID:       projID,
			CanonicalRepoID: repoID,
		}, preloadedBindings, false, nil
	}

	if ri.CanonicalID == "" {
		return nil, preloadedBindings, false, ErrNoVerifiedProject
	}

	// Fast check: no readable spaces declare agents-project/v1.
	readable := readableProjectSpaces(st)
	if len(readable) == 0 {
		return nil, preloadedBindings, false, ErrNoVerifiedProject
	}

	// Fast check: auto-routing requires at least one confirmed local binding in /v1/local.
	confirmedBindings := preloadedBindings
	localDisabled := false
	if !hasPreloaded {
		var cerr error
		confirmedBindings, localDisabled, cerr = loadLocalRoutingConfirmations(c)
		if cerr != nil {
			return nil, nil, false, ErrNoVerifiedProject
		}
	}
	if localDisabled || len(confirmedBindings) == 0 {
		return nil, confirmedBindings, localDisabled, ErrNoVerifiedProject
	}
	derived, _, err := projectSpaces(c, st, ProjectOptions{
		Spaces:    readable,
		RepoQuery: ri.CanonicalID,
	}, &projectionPrecheck{bindings: confirmedBindings, routingOnly: true})
	if derived.DefaultDigest.DisabledByLocalStore {
		return nil, confirmedBindings, true, ErrNoVerifiedProject
	}
	if err != nil {
		return nil, confirmedBindings, false, ErrNoVerifiedProject
	}
	if derived.Routing.Status != "confirmed" || derived.Routing.Match == nil {
		return nil, confirmedBindings, false, ErrNoVerifiedProject
	}
	m := derived.Routing.Match
	sp := st.space(m.SpaceID)
	if sp == nil || !spaceReadableBySeat(st, sp.Id) {
		return nil, confirmedBindings, false, ErrNoVerifiedProject
	}
	return &ResolvedRoute{
		Space:           sp,
		ProjectID:       m.ProjectID,
		CanonicalRepoID: m.CanonicalRepoID,
		OwnerTerm:       m.OwnerTerm,
		BindingRevision: m.BindingRevision,
	}, confirmedBindings, false, nil
}

// readableProjectSpaces returns ONLY readable collab/project spaces that declare agents-project/v1
// (never private Agents, Owner archive, or mp.*-only spaces without project bindings; 01 D4).
func readableProjectSpaces(st *State) []*Space {
	var out []*Space
	for _, sp := range st.collabs() {
		if sp.ready() && sp.has("project") && sp.Id != st.Private && sp.Id != st.OwnerArchive && spaceReadableBySeat(st, sp.Id) {
			out = append(out, sp)
		}
	}
	return out
}

// isAdoptedSoloMultimemSpace reports whether sp is an adopted, owner-only, single-member
// Multimem space (no agents/v1 app or agents-project/v1 bundle). If a second member is
// ever added, or ownership changes, it returns false so D4 project confirmation is required.
func isAdoptedSoloMultimemSpace(c *Client, sp *Space) bool {
	ok, _, _ := inspectAdoptedSoloMultimemSpace(c, sp)
	return ok
}

func inspectAdoptedSoloMultimemSpace(c *Client, sp *Space) (bool, *SpaceInfo, []Member) {
	if c == nil || sp == nil || !sp.ready() {
		return false, nil, nil
	}
	if sp.has("app") || sp.has("project") {
		return false, nil, nil
	}
	if !sp.has("decision") && !sp.has("learning") {
		return false, nil, nil
	}
	var info *SpaceInfo
	var err error
	var members []Member
	var merr error
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		info, err = c.GetSpace(sp.Id)
	}()
	go func() {
		defer wg.Done()
		members, merr = c.Members(sp.Id)
	}()
	wg.Wait()
	if err != nil || info == nil || info.OwnRole != "owner" || merr != nil {
		return false, info, members
	}
	if _, isOneToOne := resolveSpaceOwner(info, members); isOneToOne {
		return false, info, members
	}
	activeCount := 0
	for _, m := range members {
		if m.Status == "" || m.Status == "active" {
			activeCount++
		}
	}
	return activeCount == 1, info, members
}

// repoMatchesConfirmed checks whether a Decision/Learning's stored repo string matches
// a confirmed canonical D4 repo ID, permitting legacy Multimem 0.3.0 [M7] owner/name
// forms (e.g. "anyproto/any-ui" matching "github.com/anyproto/any-ui") only when unambiguous.
func repoMatchesConfirmed(recordRepo, confirmedRepoID string, ambiguousOwnerNames map[string]bool) bool {
	recordRepo = strings.TrimSpace(recordRepo)
	confirmedRepoID = strings.TrimSpace(confirmedRepoID)
	if confirmedRepoID == "" || recordRepo == "" {
		return true
	}
	normRec := normalizeRepoIDInput(recordRepo)
	normConf := normalizeRepoIDInput(confirmedRepoID)
	if normRec == normConf {
		return true
	}
	if !strings.Contains(recordRepo, "://") && !strings.Contains(recordRepo, "@") && strings.Count(recordRepo, "/") == 1 {
		owner, name, _ := strings.Cut(recordRepo, "/")
		if owner != "" && name != "" && !strings.Contains(owner, ".") && !strings.Contains(owner, ":") && !ambiguousOwnerNames[recordRepo] {
			if strings.Count(normConf, "/") == 2 && strings.HasSuffix(normConf, "/"+recordRepo) {
				return true
			}
		}
	}
	return false
}

func lastRepoSlug(repo string) string {
	s := strings.TrimRight(strings.TrimSpace(repo), "/")
	if idx := strings.LastIndexByte(s, '/'); idx >= 0 && idx+1 < len(s) {
		return s[idx+1:]
	}
	return s
}

// repoMatchesCheckout checks whether a record's stored repo matches the active checkout
// (either a canonical D4 repo ID or a local folder-named Multimem [M7] repo).
func repoMatchesCheckout(recordRepo, cwdRepoID, cwdDisplay string, ambiguousOwnerNames map[string]bool) bool {
	recordRepo = strings.TrimSpace(recordRepo)
	cwdRepoID = strings.TrimSpace(cwdRepoID)
	cwdDisplay = strings.TrimSpace(cwdDisplay)
	if recordRepo == "" || (cwdRepoID == "" && cwdDisplay == "") {
		return true
	}
	if cwdRepoID != "" && repoMatchesConfirmed(recordRepo, cwdRepoID, ambiguousOwnerNames) {
		return true
	}
	// Local folder-named Multimem [M7] repos (e.g. "any-connect-design", "multimem").
	if !strings.Contains(recordRepo, "/") && !strings.Contains(recordRepo, "://") && !strings.Contains(recordRepo, "@") {
		if cwdDisplay != "" && strings.EqualFold(recordRepo, cwdDisplay) {
			return true
		}
		if cwdRepoID != "" && strings.EqualFold(lastRepoSlug(cwdRepoID), recordRepo) {
			return true
		}
	}
	return false
}

// promptMentionsRepo reports whether the prompt explicitly names the record's repo slug
// (requiring >= 4 chars so "any" never matches the English word "any").
func promptMentionsRepo(prompt, recordRepo string) bool {
	slug := strings.ToLower(strings.TrimSpace(lastRepoSlug(recordRepo)))
	if len(slug) < 4 {
		return false
	}
	return strings.Contains(strings.ToLower(prompt), slug)
}

// isPortableLearning reports whether a Learning represents a cross-repo personal/workflow
// rule (matching memoryTravels semantics) that should travel across checkouts even though
// legacy Multimem 0.3.0 stamped whichever repo was open when it was captured.
func isPortableLearning(lv pureengine.LearningView) bool {
	switch strings.ToLower(strings.TrimSpace(lv.Repo)) {
	case "", "tmp", "codex-scratch":
		return true
	}
	switch strings.ToLower(strings.TrimSpace(lv.Kind)) {
	case "preference", "tool", "user", "feedback":
		return true
	}
	for _, a := range lv.Areas {
		if strings.EqualFold(strings.TrimSpace(a), "process") {
			return true
		}
	}
	return false
}

// isPortableDecision reports whether a Decision is unscoped/process-scoped so it travels across checkouts.
func isPortableDecision(dv pureengine.DecisionView) bool {
	switch strings.ToLower(strings.TrimSpace(dv.Subject.CanonicalRepoID)) {
	case "", "tmp", "codex-scratch":
		return true
	}
	for _, a := range dv.Subject.CanonicalAreas {
		if strings.EqualFold(strings.TrimSpace(a), "process") {
			return true
		}
	}
	return false
}

// isSiblingProductRepo reports whether recordRepo and cwdRepoID are the paired Any client/server repos.
func isSiblingProductRepo(recordRepo, cwdRepoID string) bool {
	norm := func(s string) string {
		n := strings.ToLower(normalizeRepoIDInput(s))
		return strings.TrimPrefix(n, "github.com/")
	}
	r := norm(recordRepo)
	c := norm(cwdRepoID)
	return (r == "anyproto/any" && c == "anyproto/any-ui") ||
		(r == "anyproto/any-ui" && c == "anyproto/any")
}

var canonicalHostPortRe = regexp.MustCompile(`^(?:\[[^\]]+\]|[^:/@\s]+):[0-9]+/.+$`)

// normalizeRepoIDInput canonicalizes any network git URL (scheme:// or SCP user@host:path)
// to its D4 repo ID while preserving already-normalized IDs (including host:port/path,
// [ipv6]/path, and local:<hex> identifiers) idempotently!
func normalizeRepoIDInput(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if strings.HasPrefix(s, "local:") {
		return s
	}
	// Already-canonical host:port/path or [ipv6]/path (no scheme, no user@).
	if !strings.Contains(s, "://") && !strings.Contains(s, "@") {
		if canonicalHostPortRe.MatchString(s) || strings.HasPrefix(s, "[") {
			return strings.TrimSuffix(strings.TrimRight(s, "/"), ".git")
		}
	}
	if norm, ok := NormalizeNetworkOrigin(s); ok {
		return norm
	}
	return s
}

// BindProjectRepo writes ownerTerm + repoIds on agents-project/v1 inside the target project space
// (NEVER in a cross-project map in Agents!) and records the personal local confirmation in /v1/local.
func BindProjectRepo(c *Client, st *State, sp *Space, dir string, aliases []string, confirmLocal bool) (*ResolvedRoute, error) {
	return BindProjectRepoWithKey(c, st, sp, dir, "", aliases, confirmLocal)
}

// BindProjectRepoWithKey is BindProjectRepo with an optional explicit project scope key.
func BindProjectRepoWithKey(c *Client, st *State, sp *Space, dir, projectKey string, aliases []string, confirmLocal bool) (*ResolvedRoute, error) {
	if sp == nil || !sp.ready() {
		return nil, fmt.Errorf("space not ready")
	}
	if sp.Id == st.Private || sp.Kind == kindPrivate || sp.Id == st.OwnerArchive || sp.Kind == kindOwnerArchive {
		return nil, fmt.Errorf("cannot bind repository to private/archive space %q; specify a project/collab space (D4)", sp.Name)
	}
	ri, err := ResolveCanonicalRepo(dir, true)
	if err != nil {
		return nil, err
	}
	info, err := c.GetSpace(sp.Id)
	if err != nil {
		return nil, err
	}
	members, _ := c.Members(sp.Id)
	ownerID, isOneToOne := resolveSpaceOwner(info, members)
	if isOneToOne {
		return nil, fmt.Errorf("1-1 space %s is ownerless; use explicit --space instead of owner-confirmed project bindings", sp.Name)
	}
	if ownerID == "" {
		ownerID = st.Identity
	}
	term := spaceOwnerTermID(sp.Id, ownerID)

	scopeKey := strings.TrimSpace(projectKey)
	if scopeKey == "" {
		scopeKey = ri.DisplayName
	}
	if scopeKey == "" || scopeKey == ".git" {
		scopeKey = resolveScope(dir)
	}
	if !sp.has("project") {
		if err := ensureSingleBundle(c, sp, "project"); err != nil {
			return nil, err
		}
	}
	projID, err := ensureProject(c, sp, scopeKey)
	if err != nil {
		return nil, err
	}

	if !ri.IsGit {
		// Non-Git folder binding stays strictly in /v1/local!
		if err := saveNonGitFolderBinding(c, dir, sp.Id, projID, ""); err != nil {
			return nil, err
		}
		return &ResolvedRoute{Space: sp, ProjectID: projID}, nil
	}

	repoIds := []string{ri.CanonicalID}
	for _, a := range aliases {
		a = normalizeRepoIDInput(a)
		if a != "" && !slices.Contains(repoIds, a) {
			repoIds = append(repoIds, a)
		}
	}
	res, err := c.SetPropertiesWithResult(sp.Id, projID, sp.owner("project"), props(sp, "project", map[string]any{
		"ownerTerm": term,
		"repoIds":   repoIds,
	}))
	if err != nil {
		return nil, err
	}
	bindRev := res.ChangeId
	if bindRev == "" {
		// Fallback: query latest history version.
		if hist, herr := c.ObjectHistory(sp.Id, projID, 5); herr == nil && len(hist.Changes) > 0 {
			bindRev = hist.Changes[0].Version
		}
	}
	if confirmLocal {
		if err := saveLocalRoutingConfirmation(c, pureengine.LocalBindingConfirmation{
			SpaceID:         sp.Id,
			ProjectID:       projID,
			CanonicalRepoID: ri.CanonicalID,
			OwnerTerm:       term,
			BindingRevision: bindRev,
			Confirmed:       true,
		}); err != nil {
			return nil, err
		}
	}
	return &ResolvedRoute{
		Space:           sp,
		ProjectID:       projID,
		CanonicalRepoID: ri.CanonicalID,
		OwnerTerm:       term,
		BindingRevision: bindRev,
	}, nil
}

// resolveSpaceOwner implements the 1-1 space ownership rule:
// On type == "any.onetoone", SpaceInfo.author reports the OTHER peer's identity,
// NOT an ACL owner! Check members for permission == "owner" and treat 1-1 spaces as ownerless.
func resolveSpaceOwner(info *SpaceInfo, members []Member) (ownerID string, isOneToOne bool) {
	if info != nil && (info.SpaceType == "any.onetoone" || info.Type == "any.onetoone") {
		return "", true
	}
	for _, m := range members {
		if m.Status != "" && m.Status != "active" {
			continue
		}
		if m.Permission == "owner" {
			return m.Identity, false
		}
	}
	if info != nil && info.Author != "" {
		return info.Author, false
	}
	return "", false
}

// spaceOwnerTermID matches pureengine/extract.go's canonical term identifier.
func spaceOwnerTermID(spaceID, ownerID string) string {
	if ownerID != "" {
		return "space-term:" + spaceID + ":" + ownerID
	}
	return "space-term:" + spaceID
}
