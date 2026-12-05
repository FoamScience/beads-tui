package ui

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/FoamScience/beads-tui/internal/bd"
	"github.com/charmbracelet/x/ansi"
)

// mergeRepo makes a repo whose origin/main is main, with one commit per branch on top of base.
func mergeRepo(t *testing.T, branches ...string) (string, func(...string)) {
	t.Helper()
	repo := t.TempDir()
	git := func(args ...string) {
		t.Helper()
		c := exec.Command("git", append([]string{"-C", repo, "-c", "user.name=t", "-c", "user.email=t@t"}, args...)...)
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	commit := func(file string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(repo, file), []byte(file), 0o644); err != nil {
			t.Fatal(err)
		}
		git("add", file)
		git("commit", "-q", "-m", file)
	}
	git("init", "-q", "-b", "main")
	commit("base")
	for _, b := range branches {
		git("checkout", "-q", "-b", b, "main")
		commit(b)
	}
	git("checkout", "-q", "main")
	commit("advance")
	git("update-ref", "refs/remotes/origin/main", "main")
	return repo, git
}

func branchIn(repo, branch string) []byte {
	return []byte(`{"branch":"` + branch + `","refs":[{"repo":"` + repo + `"}]}`)
}

// scanActivity loads the issues, runs one ready-to-merge scan and returns Activity's section lines:
// headers with their right column, and bead ids.
func scanActivity(t *testing.T, issues []bd.Issue) string {
	t.Helper()
	a := New(bd.Client{Dir: t.TempDir()})
	a.state, a.host = defaultState(), "u-host"
	a.Update(tea.WindowSizeMsg{Width: 150, Height: 40})
	a.Update(snapshotMsg{Load: bd.Load{Issues: issues, Full: true}, gen: a.gen})
	scan := a.mergeScan()
	if scan == nil {
		t.Fatal("no merge scan started")
	}
	a.Update(scan())
	var got []string
	for _, r := range rowsOf(a.views[a.viewIndex("Activity")]) {
		if r.header != "" {
			got = append(got, ansi.Strip(r.header+" "+r.right))
		}
		if r.issue != nil && r.indent > 0 {
			got = append(got, r.issue.ID)
		}
	}
	return strings.Join(got, "|")
}

func TestMergeReadyListsUnmergedBranchesOfClosedBeads(t *testing.T) {
	repo, git := mergeRepo(t, "landed", "pending", "busy", "elsewhere", "half", "split")
	git("cherry-pick", "landed") // a rebase merge: same patch, new sha
	git("update-ref", "refs/remotes/origin/main", "main")
	if exec.Command("git", "-C", repo, "merge-base", "--is-ancestor", "landed", "main").Run() == nil {
		t.Fatal("landed is an ancestor of main: only git cherry should find it merged")
	}
	other, _ := mergeRepo(t)

	issues := []bd.Issue{
		{ID: "t-1", Title: "landed work", Status: "closed", Metadata: branchIn(repo, "landed")},
		{ID: "t-2", Title: "pending work", Status: "closed", Metadata: branchIn(repo, "pending")},
		{ID: "t-3", Title: "busy done", Status: "closed", Metadata: branchIn(repo, "busy")},
		{ID: "t-4", Title: "busy left", Status: "in_progress", Metadata: branchIn(repo, "busy")},
		{ID: "t-5", Title: "other host", Status: "closed", Metadata: branchIn(repo, "elsewhere"), Labels: []string{"machine:far"}},
		{ID: "t-6", Title: "gone branch", Status: "closed", Metadata: branchIn(repo, "deleted")},
		{ID: "t-7", Title: "half done", Status: "closed", Metadata: branchIn(repo, "half")},
		{ID: "t-8", Title: "half left, repo unknown", Status: "open", Metadata: []byte(`{"branch":"half"}`)},
		{ID: "t-9", Title: "split done", Status: "closed", Metadata: branchIn(repo, "split")},
		{ID: "t-10", Title: "split left in a repo without the branch yet", Status: "open", Metadata: branchIn(other, "split")},
	}
	got := scanActivity(t, issues)
	if !strings.Contains(got, "Ready to merge") || !strings.Contains(got, "pending not applied|t-2") {
		t.Errorf("want a Ready to merge section with pending|t-2, got %q", got)
	}
	for _, no := range []string{"landed", "t-1|", "busy", "t-3", "t-5", "deleted", "half", "t-7", "split", "t-9"} {
		if strings.Contains(got+"|", no) {
			t.Errorf("%s listed: %q", no, got)
		}
	}
}

// fakeBut stands in for but: status answers with the repo's origin/main as target unless
// .git/fail-status exists, worktree list fails when .git/fail-worktrees exists.
func fakeBut(t *testing.T) {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "but")
	script := `#!/bin/sh
case "$1" in
status)
	[ -e .git/fail-status ] && { echo "status boom" >&2; exit 3; }
	echo '{"stacks":[{"branches":[{"cliId":"ap","name":"applied"}]}],"upstreamState":{"latestCommit":{"commitId":"'$(git rev-parse refs/remotes/origin/main)'"}}}' ;;
worktree)
	[ -e .git/fail-worktrees ] && { echo "worktree boom" >&2; exit 4; }
	echo '{"active":[]}' ;;
esac
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	old := butCmd
	butCmd = bin
	t.Cleanup(func() { butCmd = old })
}

func TestMergeReadyShowsFailuresInsteadOfAGuess(t *testing.T) {
	fakeBut(t)
	mark := func(repo string, dirs ...string) {
		for _, d := range append([]string{"gitbutler"}, dirs...) {
			if err := os.MkdirAll(filepath.Join(repo, ".git", d), 0o755); err != nil {
				t.Fatal(err)
			}
		}
	}
	noStatus, _ := mergeRepo(t, "lost")
	mark(noStatus, "fail-status")
	noWorktrees, _ := mergeRepo(t, "applied", "unapplied")
	mark(noWorktrees, "fail-worktrees")

	got := scanActivity(t, []bd.Issue{
		{ID: "t-1", Title: "status fails", Status: "closed", Metadata: branchIn(noStatus, "lost")},
		{ID: "t-2", Title: "applied", Status: "closed", Metadata: branchIn(noWorktrees, "applied")},
		{ID: "t-3", Title: "unapplied", Status: "closed", Metadata: branchIn(noWorktrees, "unapplied")},
	})
	for _, want := range []string{
		filepath.Base(noStatus) + " " + icBlocked + " not checked: ",
		"status boom",
		"applied ap|t-2",
		"unapplied " + icBlocked + " ",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("want %q in %q", want, got)
		}
	}
	if strings.Contains(got, "not applied") || strings.Contains(got, "t-1") {
		t.Errorf("a failure read as a state: %q", got)
	}

	sc := &mergeScanner{merged: map[[3]string]bool{}}
	if _, err := sc.isMerged(noStatus, strings.Repeat("0", 40), "main"); err == nil {
		t.Error("isMerged on a missing tip: no error")
	}
	if len(sc.merged) != 0 {
		t.Errorf("a failed check cached a verdict: %v", sc.merged)
	}
}

func TestTriageListsOpenBeadsWhoseBranchMerged(t *testing.T) {
	repo, git := mergeRepo(t, "landed", "pending", "done")
	git("cherry-pick", "landed", "done")
	git("update-ref", "refs/remotes/origin/main", "main")
	claimed := time.Now().Add(-time.Hour)
	issues := []bd.Issue{
		{ID: "t-1", Title: "open, branch merged", Status: "open", StartedAt: &claimed, Metadata: branchIn(repo, "landed")},
		{ID: "t-2", Title: "in progress, branch not merged", Status: "in_progress", StartedAt: &claimed, Metadata: branchIn(repo, "pending")},
		{ID: "t-3", Title: "closed, branch merged", Status: "closed", StartedAt: &claimed, Metadata: branchIn(repo, "done")},
	}
	a := New(bd.Client{Dir: t.TempDir()})
	a.state, a.host = defaultState(), "u-host"
	a.Update(tea.WindowSizeMsg{Width: 150, Height: 40})
	a.Update(snapshotMsg{Load: bd.Load{Issues: issues, Full: true}, gen: a.gen})
	a.Update(a.mergeScan()())
	var got []string
	in := false
	for _, r := range rowsOf(a.views[a.viewIndex("Triage")]) {
		if r.header != "" {
			in = strings.Contains(ansi.Strip(r.header), "branch already merged")
		}
		if in && r.issue != nil {
			got = append(got, r.issue.ID)
		}
	}
	if strings.Join(got, ",") != "t-1" {
		t.Errorf("want only t-1 under the merged-branch rule, got %v", got)
	}
}
