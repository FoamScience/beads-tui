package ui

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/FoamScience/beads-tui/internal/bd"
)

func TestDeltaReloadMergesUpdatedRows(t *testing.T) {
	dir := t.TempDir()
	full, delta := filepath.Join(dir, "full.json"), filepath.Join(dir, "delta.json")
	write := func(p string, is []bd.Issue) {
		b, _ := json.Marshal(is)
		if err := os.WriteFile(p, b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(full, []bd.Issue{{ID: "t-1", Title: "one", Status: "open"}, {ID: "t-2", Title: "two", Status: "open"}})
	lastCall := fakeBD(t, fmt.Sprintf(`case "$*" in *--updated-after*) cat %s;; list*) cat %s;; esac`, delta, full))
	t.Setenv("PATH", os.Getenv("PATH")+string(os.PathListSeparator)+"/usr/bin:/bin")

	a := New(bd.Client{Dir: t.TempDir()})
	a.Update(a.load()())
	if len(a.snap.Issues) != 2 || a.fullAt.IsZero() {
		t.Fatalf("full load gave %d issues: %v", len(a.snap.Issues), a.loadErr)
	}

	write(delta, []bd.Issue{{ID: "t-2", Title: "two", Status: "closed"}, {ID: "t-3", Title: "three", Status: "open"}})
	a.Update(a.refresh()())
	if got := lastCall(); !strings.Contains(got, "--updated-after") {
		t.Fatalf("refresh within the full-reload window ran bd %q", got)
	}
	if len(a.snap.Issues) != 3 || a.snap.ByID["t-1"] == nil || !a.snap.ByID["t-2"].Closed() || a.snap.ByID["t-3"] == nil {
		t.Fatal("the delta must replace updated rows, add new ones and keep the rest")
	}

	write(delta, nil)
	snap := a.snap
	a.Update(a.refresh()())
	if a.snap != snap {
		t.Fatal("an empty delta must not rebuild the snapshot")
	}

	a.fullAt = a.fullAt.Add(-2 * fullReload)
	a.Update(a.refresh()())
	if got := lastCall(); strings.Contains(got, "--updated-after") {
		t.Fatalf("a due full reload ran bd %q", got)
	}
	if len(a.snap.Issues) != 2 {
		t.Fatal("the full reload must drop rows the DB no longer has")
	}
}
