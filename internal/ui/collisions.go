package ui

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/FoamScience/beads-tui/internal/bd"
	"github.com/charmbracelet/x/ansi"
)

// collisionHub is how many in-progress beads on one file make it a hub: one count line instead of every pair.
const collisionHub = 4

type repoPath struct{ repo, path string }

var collisionTiers = []string{"explicit", "corroborated", "observed"}

// touched records the files an in-progress bead touches: its branch's diff against its base plus what
// its worktree holds uncommitted, and the files or directories (with a trailing /) of its code refs.
// A branch whose files cannot be read leaves the bead not checked, with no files at all.
func (p *pass) touched(h mergeHint, repo string, out mergesMsg) {
	ps := map[repoPath]bool{}
	switch {
	case h.branch == "":
	case repo == "":
		out.touchErr[h.id] = "no repo holds branch " + h.branch
		return
	default:
		files, err := p.branchFiles(repo, h.branch)
		if err != nil {
			out.touchErr[h.id] = err.Error()
			return
		}
		for _, f := range files {
			ps[repoPath{repo, f}] = true
		}
	}
	for _, r := range h.refs {
		if k, ok := p.refPath(h, repo, r); ok && !ps[k] {
			ps[k] = false
		}
	}
	if len(ps) > 0 {
		out.touches[h.id] = ps
	}
}

// refPath maps a code ref to its repo and a path relative to it. An absolute path may lie under the
// ref's repo dir, the bead's worktree or the main checkout, any of them through symlinks; one under
// none is dropped. A directory gets a trailing / so it matches the files under it.
func (p *pass) refPath(h mergeHint, repo string, r bd.Ref) (repoPath, bool) {
	root := repo
	if r.Repo != "" {
		root = p.rootOf(r.Repo)
	}
	if root == "" {
		return repoPath{}, false
	}
	f := filepath.Clean(expandHome(r.File))
	if filepath.IsAbs(f) {
		abs, rel := realPath(f), ""
		for _, base := range []string{r.Repo, h.worktree, root} {
			if base == "" {
				continue
			}
			if x, err := filepath.Rel(realPath(expandHome(base)), abs); err == nil && x != ".." && !strings.HasPrefix(x, "../") {
				rel = x
				break
			}
		}
		if rel == "" {
			return repoPath{}, false
		}
		f = rel
	}
	if f == "." || f == ".." || strings.HasPrefix(f, "../") {
		return repoPath{}, false
	}
	if fi, err := os.Stat(filepath.Join(root, f)); strings.HasSuffix(r.File, "/") || err == nil && fi.IsDir() {
		f += "/"
	}
	return repoPath{root, f}, true
}

// realPath resolves symlinks in p, or in its dir when p does not exist.
func realPath(p string) string {
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r
	}
	if r, err := filepath.EvalSymlinks(filepath.Dir(p)); err == nil {
		return filepath.Join(r, filepath.Base(p))
	}
	return p
}

// branchFiles lists the files the branch changed since it left its base (cached per tip and base) and,
// where a worktree has it checked out, the files modified or untracked there. The base is the branch
// beneath it in its gitbutler stack, else the repo's target, so a stacked branch carries only its own
// commits. Any failure is returned with no files.
func (p *pass) branchFiles(repo, branch string) ([]string, error) {
	refs := p.refsOf(repo)
	if refs.err != nil {
		return nil, refs.err
	}
	tip := refs.tip(branch)
	if tip == "" {
		return nil, errors.New("no tip: neither " + branch + " nor origin/" + branch)
	}
	t := p.targetOf(repo)
	if t.err != nil {
		return nil, t.err
	}
	base := t.tip
	if b := t.st.base[branch]; b != "" {
		if base = refs.tip(b); base == "" {
			return nil, errors.New("no tip of " + b + ", the base of " + branch)
		}
	}
	k := [3]string{repo, tip, base}
	files, ok := p.diffs[k]
	if !ok {
		out, err := gitOut(repo, "diff", "--name-only", "--no-renames", "-z", base+"..."+tip)
		if err != nil {
			return nil, err
		}
		files = splitZ(out)
		p.diffs[k] = files
	}
	files = append([]string(nil), files...)
	if wt := refs.checkout["refs/heads/"+branch]; wt != "" {
		for _, args := range [][]string{{"diff", "--name-only", "--no-renames", "-z", "HEAD"}, {"ls-files", "--others", "--exclude-standard", "-z"}} {
			out, err := gitOut(wt, args...)
			if err != nil {
				return nil, err
			}
			files = append(files, splitZ(out)...)
		}
	}
	return files, nil
}

func splitZ(s string) []string {
	var out []string
	for _, f := range strings.Split(s, "\x00") {
		if f != "" {
			out = append(out, f)
		}
	}
	return out
}

// collision is a pair of in-progress beads sharing files in one repo, or a hub file shared by many.
type collision struct {
	repo  string
	tier  int // index in collisionTiers
	paths []string
	beads []*bd.Issue
	n     int // beads on a hub file
}

// collisions pairs the in-progress beads under the machine filter that touch the same files, best tier
// first: observed when both have the file in their diff, corroborated when one has it in its diff and
// the other in its refs, explicit when both only in refs. A directory ref touches every file under it.
// Beads on one branch never pair: they share its diff. A file touched by collisionHub branches or more
// (a bead on no branch counting as its own) becomes one hub and pairs nobody. Also returns the listed
// beads whose files could not be read.
func (a *App) collisions() (pairs, hubs []collision, failed []*bd.Issue) {
	type side struct {
		is   *bd.Issue
		diff bool
	}
	live := func(id string) *bd.Issue {
		is := a.snap.Find(id)
		if is == nil || is.Status != "in_progress" || !a.machineMatch(is) {
			return nil
		}
		return is
	}
	byPath := map[repoPath][]side{}
	for id, ps := range a.merge.touches {
		is := live(id)
		if is == nil {
			continue
		}
		for p, d := range ps {
			byPath[p] = append(byPath[p], side{is, d})
		}
	}
	var dirs []repoPath
	for p := range byPath {
		if strings.HasSuffix(p.path, "/") {
			dirs = append(dirs, p)
		}
	}
	under := map[repoPath][]side{}
	for p := range byPath {
		for _, d := range dirs {
			if p != d && p.repo == d.repo && strings.HasPrefix(p.path, d.path) {
				under[p] = append(under[p], byPath[d]...)
			}
		}
	}
	for p, extra := range under {
		for _, s := range extra {
			if !slices.ContainsFunc(byPath[p], func(o side) bool { return o.is == s.is }) {
				byPath[p] = append(byPath[p], s)
			}
		}
	}
	owner := func(is *bd.Issue) any {
		if k, ok := a.merge.of[is.ID]; ok {
			return k
		}
		return is.ID
	}
	byPair := map[[3]string]*collision{}
	for p, ss := range byPath {
		owners := map[any]bool{}
		for _, s := range ss {
			owners[owner(s.is)] = true
		}
		switch {
		case len(owners) < 2:
			continue
		case len(owners) >= collisionHub:
			hubs = append(hubs, collision{repo: p.repo, paths: []string{p.path}, n: len(ss)})
			continue
		}
		sort.Slice(ss, func(i, j int) bool { return bd.IDLess(ss[i].is.ID, ss[j].is.ID) })
		for i := range ss {
			for j := i + 1; j < len(ss); j++ {
				if owner(ss[i].is) == owner(ss[j].is) {
					continue
				}
				tier := 0
				if ss[i].diff {
					tier++
				}
				if ss[j].diff {
					tier++
				}
				k := [3]string{p.repo, ss[i].is.ID, ss[j].is.ID}
				c := byPair[k]
				if c == nil {
					c = &collision{repo: p.repo, beads: []*bd.Issue{ss[i].is, ss[j].is}}
					byPair[k] = c
				}
				c.tier = max(c.tier, tier)
				c.paths = append(c.paths, p.path)
			}
		}
	}
	for _, c := range byPair {
		sort.Strings(c.paths)
		pairs = append(pairs, *c)
	}
	sort.Slice(pairs, func(i, j int) bool {
		x, y := pairs[i], pairs[j]
		if x.tier != y.tier {
			return x.tier > y.tier
		}
		if x.repo != y.repo {
			return x.repo < y.repo
		}
		if x.beads[0].ID != y.beads[0].ID {
			return bd.IDLess(x.beads[0].ID, y.beads[0].ID)
		}
		return bd.IDLess(x.beads[1].ID, y.beads[1].ID)
	})
	sort.Slice(hubs, func(i, j int) bool {
		if hubs[i].n != hubs[j].n {
			return hubs[i].n > hubs[j].n
		}
		return hubs[i].repo+hubs[i].paths[0] < hubs[j].repo+hubs[j].paths[0]
	})
	for id := range a.merge.touchErr {
		if is := live(id); is != nil {
			failed = append(failed, is)
		}
	}
	sort.Slice(failed, func(i, j int) bool { return bd.IDLess(failed[i].ID, failed[j].ID) })
	return pairs, hubs, failed
}

// collisionRows renders the Collisions section of Activity: a line per pair with its repo, shared files
// and tier, its two beads under it; then hub files with their bead count; then beads whose diff failed.
func (a *App) collisionRows() []row {
	pairs, hubs, failed := a.collisions()
	if len(pairs)+len(hubs)+len(failed) == 0 {
		return nil
	}
	right := "files as of " + a.merge.done.Local().Format("15:04:05")
	if a.merge.running {
		right += " · rescanning"
	}
	rows := []row{{header: sSection.Render("Collisions"), right: sDim.Render(right)}}
	for _, c := range pairs {
		files := ansi.Truncate(strings.Join(c.paths, ", "), 80, "…")
		tier := sDim.Render(collisionTiers[c.tier])
		if c.tier > 0 {
			tier = sWarn.Render(collisionTiers[c.tier])
		}
		rows = append(rows, row{header: "  " + sDim.Render(filepath.Base(c.repo)) + " " + files, right: tier})
		for _, is := range c.beads {
			rows = append(rows, row{issue: is, indent: 1})
		}
	}
	for _, h := range hubs {
		rows = append(rows, row{header: "  " + sDim.Render(filepath.Base(h.repo)) + " " + h.paths[0], right: sDim.Render("hub · " + strconv.Itoa(h.n) + " beads")})
	}
	for _, is := range failed {
		rows = append(rows, row{header: "  " + is.ID + " " + sWarn.Render(icBlocked+" not checked: "+ansi.Truncate(a.merge.touchErr[is.ID], 80, "…"))})
	}
	return append(rows, row{spacer: true})
}
