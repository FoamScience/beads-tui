package ui

import (
	"errors"
	"testing"

	"github.com/FoamScience/beads-tui/internal/bd"
	"github.com/FoamScience/beads-tui/internal/bd/bdtest"
)

func TestDeltaReloadMergesChangedRows(t *testing.T) {
	s := bdtest.Start(t)
	s.Issue("issues", "t-1", "one", nil)
	s.Issue("issues", "t-2", "two", nil)
	s.Issue("issues", "t-4", "four", nil)
	s.Commit("seed")
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	t.Setenv("PATH", t.TempDir())

	a := New(bd.Client{Dir: s.Dir})
	a.Update(a.load()())
	if len(a.snap.Issues) != 3 || a.head == "" {
		t.Fatalf("full load gave %d issues: %v", len(a.snap.Issues), a.loadErr)
	}

	s.Exec("UPDATE issues SET status = 'closed' WHERE id = 't-2'")
	s.Issue("issues", "t-3", "three", nil)
	s.Exec("DELETE FROM issues WHERE id = 't-1'")
	s.Commit("change")
	s.Exec("INSERT INTO labels (issue_id, label) VALUES ('t-4', 'live')") // uncommitted, like a write in flight
	a.Update(a.refresh()())
	if a.loadErr != nil {
		t.Fatal(a.loadErr)
	}
	if len(a.snap.Issues) != 3 || a.snap.ByID["t-1"] != nil || !a.snap.ByID["t-2"].Closed() || a.snap.ByID["t-3"] == nil {
		t.Fatal("the delta must replace changed rows, add new ones and drop deleted ones")
	}
	if !a.snap.ByID["t-4"].HasLabel("live") {
		t.Fatal("the delta must see uncommitted label rows")
	}

	snap := a.snap
	a.Update(a.refresh()())
	if a.snap != snap {
		t.Fatal("a delta with no changes must not rebuild the snapshot")
	}
}

func TestFailedWriteRevertsAfterLaterSuccess(t *testing.T) {
	s := bdtest.Start(t)
	s.Issue("issues", "t-1", "one", nil)
	s.Commit("seed")
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	a := New(bd.Client{Dir: s.Dir})
	a.Update(a.load()())

	a.pending = 2
	a.mut("t-1", func(i *bd.Issue) { i.Status = "closed" })()
	a.Update(writeDoneMsg{"close t-1", errors.New("bd close: refused")})
	_, reload := a.Update(writeDoneMsg{"note t-2", nil})
	a.Update(reload())
	if a.snap.ByID["t-1"].Closed() {
		t.Fatal("a write that failed while another was pending must still be reverted by a full read")
	}
}

func TestStalePollDropped(t *testing.T) {
	a := New(bd.Client{Dir: t.TempDir()})
	a.Update(snapshotMsg{Load: bd.Load{Full: true, Stamp: "s1"}, gen: a.gen})
	gen := a.gen
	a.gen++
	a.Update(snapshotMsg{Load: bd.Load{Full: true, Stamp: "s2"}, gen: a.gen})
	if _, cmd := a.Update(stampMsg{"s1", nil, gen}); cmd != nil {
		t.Fatal("a stamp polled before the last load must not start a reload")
	}
	a.Update(stampMsg{"", errors.New("dial tcp: refused"), gen})
	if a.loadErr != nil {
		t.Fatal("a poll error older than the last load must not mark the DB unreadable")
	}
}
