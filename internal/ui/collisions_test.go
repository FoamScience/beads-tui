package ui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/FoamScience/beads-tui/internal/bd"
)

func refsIn(repo string, files ...string) []byte {
	var rs []string
	for _, f := range files {
		rs = append(rs, `{"repo":"`+repo+`","file":"`+f+`"}`)
	}
	return []byte(`{"refs":[` + strings.Join(rs, ",") + `]}`)
}

func TestCollisionsTiersPairsAndCollapsesHubs(t *testing.T) {
	repo, git := mergeRepo(t, "a", "b")
	write := func(dir, file string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, file), []byte(dir), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	git("checkout", "-q", "a")
	write(repo, "shared.go")
	git("add", "shared.go")
	git("commit", "-q", "-m", "shared")
	git("checkout", "-q", "main")
	wt := filepath.Join(t.TempDir(), "b")
	git("worktree", "add", "-q", wt, "b")
	write(wt, "shared.go") // uncommitted, only in b's worktree

	name := filepath.Base(repo)
	got := scanActivity(t, []bd.Issue{
		{ID: "t-1", Title: "branch a", Status: "in_progress", Metadata: branchIn(repo, "a")},
		{ID: "t-2", Title: "branch b", Status: "in_progress", Metadata: branchIn(repo, "b")},
		{ID: "t-3", Title: "refs a", Status: "in_progress", Metadata: refsIn(repo, "a")},
		{ID: "t-4", Title: "refs doc", Status: "in_progress", Metadata: refsIn(repo, "doc.md")},
		{ID: "t-5", Title: "refs doc too", Status: "in_progress", Metadata: refsIn(repo, "doc.md")},
		{ID: "t-6", Title: "hub", Status: "in_progress", Metadata: refsIn(repo, "hub.go")},
		{ID: "t-7", Title: "hub", Status: "in_progress", Metadata: refsIn(repo, "hub.go")},
		{ID: "t-8", Title: "hub", Status: "in_progress", Metadata: refsIn(repo, "hub.go")},
		{ID: "t-9", Title: "hub", Status: "in_progress", Metadata: refsIn(repo, "hub.go")},
		{ID: "t-10", Title: "closed", Status: "closed", Metadata: refsIn(repo, "shared.go", "doc.md")},
	})
	for _, want := range []string{
		"Collisions",
		name + " shared.go observed|t-1|t-2",
		name + " a corroborated|t-1|t-3",
		name + " doc.md explicit|t-4|t-5",
		name + " hub.go hub · 4 beads|",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("want %q in %q", want, got)
		}
	}
	for _, no := range []string{"t-6", "t-7", "t-8", "t-9", "t-10"} {
		if strings.Contains(got+"|", "|"+no+"|") {
			t.Errorf("%s listed: %q", no, got)
		}
	}
}
