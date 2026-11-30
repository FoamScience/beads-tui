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
	s.Issue("issues", "t-3", "three", map[string]any{"priority": 0})
	s.Issue("wisps", "t-w0", "old wisp", map[string]any{"ephemeral": true})
	s.Commit("seed")
	if _, err := s.DB.Exec("SELECT COUNT(*) FROM wisps AS OF 'HEAD'"); err == nil {
		t.Fatal("wisps must stay out of commits, as bd's dolt_ignore keeps them")
	}
	c := Client{Dir: s.Dir}
	l, err := c.Load("", "")
	if err != nil || !l.Full || len(l.Issues) != 4 {
		t.Fatalf("full load: %d issues, full %v, err %v", len(l.Issues), l.Full, err)
	}

	s.Exec("INSERT INTO dependencies (id, issue_id, depends_on_issue_id, type, created_by) VALUES ('d1', 't-2', 't-3', 'blocks', 'test')")
	s.Exec("DELETE FROM issues WHERE id = 't-1'")
	s.Commit("change")
	s.Issue("wisps", "t-w", "wisp", map[string]any{"ephemeral": true})
	s.Issue("issues", "t-0", "zero", map[string]any{"priority": 0})
	s.Commit("more")
	d, err := c.Load(l.Head, l.Stamp)
	if err != nil || d.Full {
		t.Fatalf("delta: full %v, err %v", d.Full, err)
	}
	var ids []string
	for _, is := range d.Issues {
		ids = append(ids, is.ID)
	}
	slices.Sort(ids)
	if !slices.Equal(ids, []string{"t-0", "t-2", "t-3", "t-w", "t-w0"}) || !slices.Equal(d.Gone, []string{"t-1"}) {
		t.Fatalf("delta read %v and dropped %v; want the new rows, the edge's both ends and every wisp, and t-1 gone", ids, d.Gone)
	}
	full, err := c.Load("", "")
	if err != nil {
		t.Fatal(err)
	}
	if got, want := order(Merge(l.Issues, d.Issues, d.Gone)), order(full.Issues); !slices.Equal(got, want) {
		t.Fatalf("merged order %v, full load order %v", got, want)
	}
	if b, err := c.Load("0123456789abcdefghijklmnopqrstuv", ""); err != nil || !b.Full {
		t.Fatalf("a since the server cannot resolve must read in full: full %v, err %v", b.Full, err)
	}

	if n, err := c.Load(d.Head, d.Stamp); err != nil || n.Full || len(n.Issues)+len(n.Gone) > 0 {
		t.Fatalf("an unchanged working set must read nothing: %+v, %v", n, err)
	}
}

func order(is []Issue) []string {
	ids := make([]string, len(is))
	for i, x := range is {
		ids[i] = x.ID
	}
	return ids
}
