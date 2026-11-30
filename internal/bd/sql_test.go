package bd

import (
	"slices"
	"testing"

	"github.com/FoamScience/beads-tui/internal/bd/bdtest"
)

func TestLoadDelta(t *testing.T) {
	s := bdtest.Start(t)
	s.Issue("issues", "t-1", "one", nil)
	s.Issue("issues", "t-2", "two", nil)
	s.Issue("issues", "t-3", "three", nil)
	s.Commit("seed")
	c := Client{Dir: s.Dir}
	l, err := c.Load("", "")
	if err != nil || !l.Full || len(l.Issues) != 3 {
		t.Fatalf("full load: %d issues, full %v, err %v", len(l.Issues), l.Full, err)
	}

	s.Exec("INSERT INTO dependencies (id, issue_id, depends_on_issue_id, type, created_by) VALUES ('d1', 't-2', 't-3', 'blocks', 'test')")
	s.Exec("DELETE FROM issues WHERE id = 't-1'")
	s.Commit("change")
	s.Issue("wisps", "t-w", "wisp", map[string]any{"ephemeral": true}) // uncommitted
	d, err := c.Load(l.Head, l.Stamp)
	if err != nil || d.Full {
		t.Fatalf("delta: full %v, err %v", d.Full, err)
	}
	var ids []string
	for _, is := range d.Issues {
		ids = append(ids, is.ID)
	}
	slices.Sort(ids)
	if !slices.Equal(ids, []string{"t-2", "t-3", "t-w"}) || !slices.Equal(d.Gone, []string{"t-1"}) {
		t.Fatalf("delta read %v and dropped %v; want the edge's both ends and the new wisp, and t-1 gone", ids, d.Gone)
	}

	if n, err := c.Load(d.Head, d.Stamp); err != nil || n.Full || len(n.Issues)+len(n.Gone) > 0 {
		t.Fatalf("an unchanged working set must read nothing: %+v, %v", n, err)
	}
}
