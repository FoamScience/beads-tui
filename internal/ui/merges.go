package ui

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/FoamScience/beads-tui/internal/bd"
	"github.com/charmbracelet/x/ansi"
)

// mergeEvery spaces the background ready-to-merge scans; entering Activity and r rescan at once, since
// but cliIds change after every merge.
const mergeEvery = time.Minute

const icBranch = "" // git branch

type branchKey struct{ repo, branch string }

// mergeHint is what a bead says about its branch and where its repo is, copied off the snapshot so
// the scan never touches live issues.
type mergeHint struct {
	id, branch, worktree, refRepo, repoLabel, lane string
	sessions                                       []string
	live                                           bool     // in progress: its files count for collisions
	refs                                           []bd.Ref // code refs naming a file
}

// mergeInfo is an unmerged branch's but cliId ("" when not applied) and when but was asked, or why
// its state is unknown.
type mergeInfo struct {
	cli, err string
	read     time.Time
}

// butCmd is the but binary; tests swap in a fake.
var butCmd = "but"

type mergesMsg struct {
	of       map[string]branchKey         // bead id -> its branch, for beads whose repo resolved
	unmerged map[branchKey]mergeInfo      // branches whose work is not on their repo's target, or could not be checked
	errs     map[string]string            // repo -> why none of its branches could be checked
	touches  map[string]map[repoPath]bool // in-progress bead id -> files it touches -> in its branch's diff (else refs only)
	touchErr map[string]string            // in-progress bead id -> why its branch's diff could not be read
	merged   map[branchKey]time.Time      // branches on their repo's target that no workspace or worktree holds -> their tip's committer time
	where    map[string][3]string         // bead id -> the branch, worktree and first code ref repo the scan resolved it from
}

// mergeState is the last ready-to-merge scan and what the scans keep between runs.
type mergeState struct {
	mergesMsg
	running bool
	again   bool      // a rescan is pending until a scan starts
	at      time.Time // when the running or last scan started
	done    time.Time // when the last scan finished
	sc      *mergeScanner
}

// mergeScanner caches what does not change between scans; only the running scan touches it.
type mergeScanner struct {
	cwd    map[string]string      // session id -> the cwd its transcript records
	root   map[string]string      // dir -> its repo's main checkout
	merged map[[3]string]bool     // repo, branch tip, target tip -> the tip's work is on the target
	diffs  map[[3]string][]string // repo, branch tip, target tip -> files the branch changed
}

// mergeScan starts a scan for branches of closed beads not yet on their repo's target, at most every mergeEvery.
func (a *App) mergeScan() tea.Cmd {
	m := &a.merge
	if m.running || a.loading || len(a.snap.Issues) == 0 || !m.again && time.Since(m.at) < mergeEvery {
		return nil
	}
	m.running, m.at, m.again = true, time.Now(), false
	if m.sc == nil {
		m.sc = &mergeScanner{cwd: map[string]string{}, root: map[string]string{}, merged: map[[3]string]bool{}, diffs: map[[3]string][]string{}}
	}
	lanes := map[string]string{}
	if a.lanes != nil {
		for name, l := range a.lanes.Lanes {
			lanes[name] = l.Cwd
		}
	}
	p := &pass{mergeScanner: m.sc, lanes: lanes, refs: map[string]*repoRefs{}, targets: map[string]repoTarget{}}
	hints := mergeHints(a.snap.Issues)
	return func() tea.Msg { return p.scan(hints) }
}

// rescanMerges scans now, or as soon as the running scan ends and no load is in flight (so after r the
// scan sees the reloaded snapshot); the tick starts a pending one.
func (a *App) rescanMerges() tea.Cmd {
	a.merge.again = true
	cmd := a.mergeScan()
	a.views[a.viewIndex("Activity")].Rebuild(a)
	return cmd
}

func (a *App) mergesDone(msg mergesMsg) tea.Cmd {
	m := &a.merge
	m.mergesMsg, m.running, m.done = msg, false, time.Now()
	cmd := a.mergeScan()
	a.views[a.viewIndex("Activity")].Rebuild(a)
	a.views[a.viewIndex("Triage")].Rebuild(a)
	return cmd
}

// Activate rescans the ready-to-merge branches, so the cliIds shown on entering Activity are current.
func (v *activityView) Activate(a *App) tea.Cmd { return a.rescanMerges() }

type branchMeta struct {
	Branch   string   `json:"branch"`
	Worktree string   `json:"worktree"`
	Lane     string   `json:"lane"`
	Refs     []bd.Ref `json:"refs"`
}

// hintMetaOf reads the metadata of a bead with a branch, or of an in-progress one with code refs.
func hintMetaOf(is *bd.Issue) (branchMeta, bool) {
	var m branchMeta
	live := is.Status == "in_progress"
	if !bytes.Contains(is.Metadata, []byte(`"branch"`)) && !(live && bytes.Contains(is.Metadata, []byte(`"refs"`))) || json.Unmarshal(is.Metadata, &m) != nil {
		return m, false
	}
	return m, m.Branch != "" || live && len(m.Refs) > 0
}

func branchMetaOf(is *bd.Issue) (branchMeta, bool) {
	var m branchMeta
	if !bytes.Contains(is.Metadata, []byte(`"branch"`)) || json.Unmarshal(is.Metadata, &m) != nil || m.Branch == "" {
		return m, false
	}
	return m, true
}

func mergeHints(issues []*bd.Issue) []mergeHint {
	var out []mergeHint
	for _, is := range issues {
		m, ok := hintMetaOf(is)
		if !ok {
			continue
		}
		h := mergeHint{id: is.ID, branch: m.Branch, worktree: m.Worktree, repoLabel: is.LabelWithPrefix("repo:"), lane: m.Lane, live: is.Status == "in_progress"}
		if len(m.Refs) > 0 {
			h.refRepo = m.Refs[0].Repo
		}
		if h.live {
			for _, r := range m.Refs {
				if r.File != "" {
					h.refs = append(h.refs, r)
				}
			}
		}
		if h.lane == "" {
			h.lane = is.LabelWithPrefix("lane:")
		}
		for _, s := range sessions(is) {
			h.sessions = append(h.sessions, s.id)
		}
		out = append(out, h)
	}
	return out
}

// pass is one scan: the scanner's caches plus what is read once per scan.
type pass struct {
	*mergeScanner
	lanes       map[string]string
	transcripts map[string]string
	refs        map[string]*repoRefs
	targets     map[string]repoTarget
}

// repoTarget is what a repo's branches are checked against this scan.
type repoTarget struct {
	st  butState
	tip string
	err error
}

// repoRefs are a repo's branch tips as of this scan.
type repoRefs struct {
	sha       map[string]string    // refname -> sha
	worktrees map[string]string    // worktree dir name -> its branch ref, as but names worktrees by dir
	checkout  map[string]string    // branch ref -> the worktree it is checked out in
	when      map[string]time.Time // sha of a branch tip -> its committer time
	err       error
}

// tip is the branch's local ref (or the worktree's of that name), else origin/<branch>; "" when neither exists.
func (r *repoRefs) tip(b string) string {
	ref := "refs/heads/" + b
	if wt, ok := r.worktrees[b]; ok && r.sha[ref] == "" {
		ref = wt
	}
	if t := r.sha[ref]; t != "" {
		return t
	}
	return r.sha["refs/remotes/origin/"+b]
}

func (p *pass) refsOf(repo string) *repoRefs {
	if r, ok := p.refs[repo]; ok {
		return r
	}
	r := &repoRefs{sha: map[string]string{}, worktrees: map[string]string{}, checkout: map[string]string{}, when: map[string]time.Time{}}
	p.refs[repo] = r
	list, err := gitOut(repo, "for-each-ref", "--format=%(refname) %(objectname) %(committerdate:unix)", "refs/heads", "refs/remotes/origin")
	if err != nil {
		r.err = err
		return r
	}
	for _, l := range strings.Split(list, "\n") {
		if f := strings.Fields(l); len(f) == 3 {
			r.sha[f[0]] = f[1]
			if s, err := strconv.ParseInt(f[2], 10, 64); err == nil {
				r.when[f[1]] = time.Unix(s, 0)
			}
		}
	}
	wl, err := gitOut(repo, "worktree", "list", "--porcelain")
	if err != nil {
		r.err = err
		return r
	}
	dir := ""
	for _, l := range strings.Split(wl, "\n") {
		if d, ok := strings.CutPrefix(l, "worktree "); ok {
			dir = d
		} else if ref, ok := strings.CutPrefix(l, "branch "); ok {
			r.worktrees[filepath.Base(dir)] = ref
			r.checkout[ref] = dir
		}
	}
	return r
}

func (p *pass) scan(hints []mergeHint) mergesMsg {
	out := mergesMsg{of: map[string]branchKey{}, unmerged: map[branchKey]mergeInfo{}, errs: map[string]string{},
		touches: map[string]map[repoPath]bool{}, touchErr: map[string]string{}}
	out.merged, out.where = map[branchKey]time.Time{}, map[string][3]string{}
	byRepo := map[string]map[string]bool{}
	for _, h := range hints {
		repo := p.repoOf(h)
		if h.live {
			p.touched(h, repo, out)
		}
		if repo == "" || h.branch == "" {
			continue
		}
		out.of[h.id] = branchKey{repo, h.branch}
		out.where[h.id] = [3]string{h.branch, h.worktree, h.refRepo}
		if byRepo[repo] == nil {
			byRepo[repo] = map[string]bool{}
		}
		byRepo[repo][h.branch] = true
	}
	for repo, branches := range byRepo {
		p.checkRepo(repo, branches, out)
	}
	return out
}

// repoOf maps a bead to the main checkout of its repo: of its worktree, its code refs, the cwd of its
// sessions' transcripts, its repo: label, its lane (lanes.toml cwd, else ~/repo/<lane>), the first
// that holds the bead's branch, else the first that is a repo at all.
func (p *pass) repoOf(h mergeHint) string {
	dirs := []string{h.worktree, h.refRepo}
	for _, s := range h.sessions {
		cwd, ok := p.cwd[s]
		if !ok {
			if p.transcripts == nil {
				p.transcripts = transcriptIndex()
			}
			if t := p.transcripts[s]; t != "" {
				cwd = cwdIn(t)
				p.cwd[s] = cwd
			}
		}
		dirs = append(dirs, cwd)
	}
	if h.repoLabel != "" {
		dirs = append(dirs, "~/repo/"+h.repoLabel)
	}
	if h.lane != "" {
		if cwd := p.lanes[h.lane]; cwd != "" {
			dirs = append(dirs, cwd)
		} else {
			dirs = append(dirs, "~/repo/"+h.lane)
		}
	}
	first := ""
	for _, d := range dirs {
		r := p.rootOf(d)
		if r == "" {
			continue
		}
		if p.refsOf(r).tip(h.branch) != "" {
			return r
		}
		if first == "" {
			first = r
		}
	}
	return first
}

// transcriptIndex maps every session id with a transcript on this machine to its file.
func transcriptIndex() map[string]string {
	home, _ := os.UserHomeDir()
	paths, _ := filepath.Glob(filepath.Join(home, ".claude", "projects", "*", "*.jsonl"))
	out := make(map[string]string, len(paths))
	for _, p := range paths {
		out[strings.TrimSuffix(filepath.Base(p), ".jsonl")] = p
	}
	return out
}

// rootOf resolves a dir, or a gitbutler worktree of a repo, to the repo's main checkout; only hits
// are cached, so a dir that becomes a repo later is found.
func (sc *mergeScanner) rootOf(dir string) string {
	if dir == "" {
		return ""
	}
	dir = expandHome(dir)
	if r, ok := sc.root[dir]; ok {
		return r
	}
	if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
		return ""
	}
	common, err := gitOut(dir, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil || filepath.Base(common) != ".git" {
		return ""
	}
	sc.root[dir] = filepath.Dir(common)
	return sc.root[dir]
}

// checkRepo adds the branches whose tip is not on the repo's target: gitbutler's target where it
// manages the repo (what bmerge merges into), else origin/HEAD, else origin/main. A branch with no
// tip is left out, since nothing says what it held. bmerge rebase-merges, so a tip counts as merged
// when git cherry finds every patch upstream.
func (p *pass) checkRepo(repo string, branches map[string]bool, out mergesMsg) {
	t := p.targetOf(repo)
	if t.err != nil {
		out.errs[repo] = t.err.Error()
		return
	}
	st, target := t.st, t.tip
	refs := p.refsOf(repo)
	if refs.err != nil {
		out.errs[repo] = refs.err.Error()
		return
	}
	var wtIDs map[string]string
	var wtErr error
	for b := range branches {
		tip := refs.tip(b)
		if tip == "" {
			continue
		}
		k := branchKey{repo, b}
		merged, err := p.isMerged(repo, tip, target)
		if err != nil {
			out.unmerged[k] = mergeInfo{err: err.Error()}
			continue
		}
		if merged {
			_, held := st.ids[b]
			if _, ok := refs.checkout["refs/heads/"+b]; ok {
				held = true
			}
			if _, ok := refs.worktrees[b]; ok {
				held = true
			}
			if !held && st.managed {
				if wtIDs == nil && wtErr == nil {
					wtIDs, wtErr = readButWorktrees(repo)
				}
				_, inWt := wtIDs[b]
				held = inWt || wtErr != nil
			}
			if !held {
				out.merged[k] = refs.when[tip]
			}
			continue
		}
		id, ok := st.ids[b]
		if !ok && st.managed {
			if wtIDs == nil && wtErr == nil {
				wtIDs, wtErr = readButWorktrees(repo)
			}
			if wtErr != nil {
				out.unmerged[k] = mergeInfo{err: wtErr.Error()}
				continue
			}
			id = wtIDs[b]
		}
		out.unmerged[k] = mergeInfo{cli: id, read: st.read}
	}
}

// targetOf reads the repo's target once per scan: gitbutler's where it manages the repo, else
// origin/HEAD, else origin/main.
func (p *pass) targetOf(repo string) repoTarget {
	if t, ok := p.targets[repo]; ok {
		return t
	}
	var t repoTarget
	t.st, t.err = readBut(repo)
	if t.err == nil {
		t.tip = t.st.target
		if !t.st.managed {
			for _, r := range []string{"refs/remotes/origin/HEAD", "refs/remotes/origin/main"} {
				if t.tip, _ = gitOut(repo, "rev-parse", "-q", "--verify", r+"^{commit}"); t.tip != "" {
					break
				}
			}
		}
		if t.tip == "" {
			t.err = errors.New("no target: neither origin/HEAD nor origin/main")
		}
	}
	p.targets[repo] = t
	return t
}

// isMerged caches only verdicts: a failed git call is returned, never read as merged or kept.
func (sc *mergeScanner) isMerged(repo, tip, target string) (bool, error) {
	k := [3]string{repo, tip, target}
	if m, ok := sc.merged[k]; ok {
		return m, nil
	}
	_, err := gitOut(repo, "merge-base", "--is-ancestor", tip, target)
	var ee *exec.ExitError
	if err != nil && !(errors.As(err, &ee) && ee.ExitCode() == 1) {
		return false, err
	}
	m := err == nil
	if !m {
		out, err := gitOut(repo, "cherry", target, tip)
		if err != nil {
			return false, err
		}
		m = !strings.HasPrefix(out, "+") && !strings.Contains(out, "\n+")
	}
	sc.merged[k] = m
	return m, nil
}

// butState is what but status says about a repo, read on every scan: cliIds change after every
// merge, and a stale one makes bmerge silently do nothing.
type butState struct {
	managed bool
	read    time.Time         // when but was asked: the ids are no newer
	target  string            // tip of the target branch
	ids     map[string]string // applied branch name -> cliId
	base    map[string]string // applied branch name -> the branch beneath it in its stack
}

// readBut asks but only in repos gitbutler manages, so but never sets one up. The target is the
// upstream tip but reports, else the workspace's merge base; a failed or targetless status is an
// error, never a fallback to origin/HEAD.
func readBut(repo string) (butState, error) {
	st := butState{ids: map[string]string{}, base: map[string]string{}}
	if _, err := os.Stat(filepath.Join(repo, ".git", "gitbutler")); err != nil {
		return st, nil
	}
	st.managed = true
	type commit struct {
		CommitID string `json:"commitId"`
	}
	var s struct {
		Stacks []struct {
			Branches []struct {
				CliID string `json:"cliId"`
				Name  string `json:"name"`
			} `json:"branches"`
		} `json:"stacks"`
		MergeBase     commit `json:"mergeBase"`
		UpstreamState struct {
			LatestCommit commit `json:"latestCommit"`
		} `json:"upstreamState"`
	}
	st.read = time.Now()
	out, err := runIn(repo, butCmd, "status", "--json")
	if err != nil {
		return st, err
	}
	if err := json.Unmarshal([]byte(out), &s); err != nil {
		return st, fmt.Errorf("but status --json: %w", err)
	}
	if st.target = s.UpstreamState.LatestCommit.CommitID; st.target == "" {
		st.target = s.MergeBase.CommitID
	}
	if st.target == "" {
		return st, errors.New("but status --json: no target commit")
	}
	for _, k := range s.Stacks {
		for i, b := range k.Branches {
			st.ids[b.Name] = b.CliID
			if i+1 < len(k.Branches) { // listed top of the stack first
				st.base[b.Name] = k.Branches[i+1].Name
			}
		}
	}
	return st, nil
}

// readButWorktrees maps each active gitbutler worktree, by name and by branch, to the id bmerge takes.
func readButWorktrees(repo string) (map[string]string, error) {
	var wl struct {
		Active []struct {
			ID      string `json:"id"`
			Name    string `json:"name"`
			RefName string `json:"refName"`
		} `json:"active"`
	}
	out, err := runIn(repo, butCmd, "worktree", "list", "--json")
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal([]byte(out), &wl); err != nil {
		return nil, fmt.Errorf("but worktree list --json: %w", err)
	}
	ids := map[string]string{}
	for _, w := range wl.Active {
		ids[w.Name] = w.ID
		if b, ok := strings.CutPrefix(w.RefName, "refs/heads/"); ok {
			ids[b] = w.ID
		}
	}
	return ids, nil
}

func gitOut(dir string, args ...string) (string, error) {
	return runIn(dir, "git", append([]string{"-C", dir}, args...)...)
}

// runIn runs a read-only command with a deadline; WaitDelay stops a child that keeps stdout open past it.
func runIn(dir, name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	c := exec.CommandContext(ctx, name, args...)
	c.Dir, c.WaitDelay = dir, time.Second
	out, err := c.Output()
	if err != nil {
		cmd := args
		if len(cmd) > 2 && cmd[0] == "-C" {
			cmd = cmd[2:]
		}
		err = fmt.Errorf("%s %s: %w", filepath.Base(name), cmd[0], err)
		var ee *exec.ExitError
		if errors.As(err, &ee) && len(ee.Stderr) > 0 {
			msg, _, _ := strings.Cut(strings.TrimSpace(string(ee.Stderr)), "\n")
			err = fmt.Errorf("%w: %s", err, msg)
		}
	}
	return strings.TrimSpace(string(out)), err
}

// mergeGroup is one branch ready to merge and its closed beads under the machine filter.
type mergeGroup struct {
	key   branchKey
	info  mergeInfo
	beads []*bd.Issue
}

// mergeReady lists the unmerged branches whose beads are all closed, and the repos that could not be
// checked. Any bead not closed that names the branch holds it back, whatever repo it mapped to (its
// branch may not exist there yet) or none, or if it appeared since the scan: work may still land on it.
func (a *App) mergeReady() (out []mergeGroup, failed []string) {
	busy := map[string]bool{}
	for _, is := range a.snap.Issues {
		if m, ok := branchMetaOf(is); ok && !is.Closed() {
			busy[m.Branch] = true
		}
	}
	groups := map[branchKey]*mergeGroup{}
	seen := map[string]bool{}
	for id, k := range a.merge.of {
		is := a.snap.Find(id)
		if is == nil || !is.Closed() || !a.machineMatch(is) {
			continue
		}
		seen[k.repo] = true
		info, ok := a.merge.unmerged[k]
		if !ok || busy[k.branch] {
			continue
		}
		if groups[k] == nil {
			groups[k] = &mergeGroup{key: k, info: info}
		}
		groups[k].beads = append(groups[k].beads, is)
	}
	for _, g := range groups {
		sort.Slice(g.beads, func(i, j int) bool { return bd.IDLess(g.beads[i].ID, g.beads[j].ID) })
		out = append(out, *g)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].key.repo != out[j].key.repo {
			return out[i].key.repo < out[j].key.repo
		}
		return out[i].key.branch < out[j].key.branch
	})
	for repo := range a.merge.errs {
		if seen[repo] {
			failed = append(failed, repo)
		}
	}
	sort.Strings(failed)
	return out, failed
}

// mergeRows renders the Ready to merge section of Activity: repos that could not be checked, then a
// line per branch with its but cliId (what bmerge takes) and its closed beads under it. The header
// says when the ids were read.
func (a *App) mergeRows() []row {
	gs, failed := a.mergeReady()
	if len(gs) == 0 && len(failed) == 0 {
		return nil
	}
	m := a.merge
	var oldest time.Time
	for _, g := range gs {
		if r := g.info.read; !r.IsZero() && (oldest.IsZero() || r.Before(oldest)) {
			oldest = r
		}
	}
	right := "bmerge <id>"
	if !oldest.IsZero() {
		right += " · ids as of " + oldest.Local().Format("15:04:05")
	}
	if m.running {
		right += " · rescanning"
	}
	rows := []row{{header: sSection.Render("Ready to merge"), right: sDim.Render(right)}}
	for _, repo := range failed {
		rows = append(rows, row{header: "  " + sDim.Render(filepath.Base(repo)) + " " + sWarn.Render(icBlocked+" not checked: "+ansi.Truncate(m.errs[repo], 80, "…"))})
	}
	for _, g := range gs {
		var id string
		switch {
		case g.info.err != "":
			id = sWarn.Render(icBlocked + " " + ansi.Truncate(g.info.err, 40, "…"))
		case g.info.cli != "":
			id = sWarn.Render(g.info.cli)
		default:
			id = sDim.Render("not applied")
		}
		rows = append(rows, row{header: "  " + sDim.Render(filepath.Base(g.key.repo)) + " " + icBranch + " " + g.key.branch, right: id})
		for _, is := range g.beads {
			rows = append(rows, row{issue: is, indent: 1})
		}
	}
	return append(rows, row{spacer: true})
}
