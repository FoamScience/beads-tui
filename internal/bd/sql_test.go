package bd

import (
	"errors"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/FoamScience/beads-tui/internal/bd/bdtest"
	"github.com/go-sql-driver/mysql"
)

func TestLoadDelta(t *testing.T) {
	s := bdtest.Start(t)
	s.Issue("issues", "t-1", "one", nil)
	s.Issue("issues", "t-2", "two", nil)
	s.Issue("issues", "t-3", "three", map[string]any{"priority": 0})
	s.Issue("wisps", "t-w0", "old wisp", map[string]any{"ephemeral": true})
	s.Commit("seed")
	var me *mysql.MySQLError
	if _, err := s.DB.Exec("SELECT COUNT(*) FROM wisps AS OF 'HEAD'"); !errors.As(err, &me) || me.Number != 1146 {
		t.Fatalf("wisps must stay out of commits, as bd's dolt_ignore keeps them: %v", err)
	}
	c := Client{Dir: s.Dir}
	l := load(t, c, "", "")
	if !l.Full || len(l.Issues) != 4 {
		t.Fatalf("full load: %d issues, full %v", len(l.Issues), l.Full)
	}

	s.Exec("INSERT INTO dependencies (id, issue_id, depends_on_issue_id, type, created_by) VALUES ('d1', 't-2', 't-3', 'blocks', 'test')")
	s.Exec("DELETE FROM issues WHERE id = 't-1'")
	s.Commit("change")
	s.Issue("wisps", "t-w", "wisp", map[string]any{"ephemeral": true})
	s.Issue("issues", "t-0", "zero", map[string]any{"priority": 0})
	s.Commit("more")
	d := load(t, c, l.Head, l.Stamp)
	ids := order(d.Issues)
	slices.Sort(ids)
	if d.Full || !slices.Equal(ids, []string{"t-0", "t-2", "t-3", "t-w", "t-w0"}) || !slices.Equal(d.Gone, []string{"t-1"}) {
		t.Fatalf("delta (full %v) read %v and dropped %v; want the new rows, the edge's both ends and every wisp, and t-1 gone", d.Full, ids, d.Gone)
	}
	if got, want := order(Merge(l.Issues, d.Issues, d.Gone)), order(load(t, c, "", "").Issues); !slices.Equal(got, want) {
		t.Fatalf("merged order %v, full load order %v", got, want)
	}
	if !load(t, c, "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "").Full {
		t.Fatal("a since the server cannot resolve must read in full")
	}
	if n := load(t, c, d.Head, d.Stamp); n.Full || len(n.Issues)+len(n.Gone) > 0 {
		t.Fatalf("an unchanged working set must read nothing: %+v", n)
	}
}

func TestClosedPortHint(t *testing.T) {
	dir := t.TempDir()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := strconv.Itoa(l.Addr().(*net.TCPAddr).Port)
	l.Close()
	meta := `{"dolt_mode":"server","dolt_database":"beads"}`
	for name, body := range map[string]string{"metadata.json": meta, "dolt-server.port": port} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	c := Client{Dir: dir}
	_, err = c.Load("", "")
	_, serr := c.ChangeStamp()
	for _, e := range []error{err, serr} {
		if e == nil || !strings.Contains(e.Error(), "unreachable at 127.0.0.1:"+port) || !strings.Contains(e.Error(), "bd dolt start") {
			t.Fatalf("a closed port must name the address and how to start the server: %v", e)
		}
	}
}

func load(t *testing.T, c Client, since, stamp string) Load {
	t.Helper()
	l, err := c.Load(since, stamp)
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func order(is []Issue) []string {
	ids := make([]string, len(is))
	for i, x := range is {
		ids[i] = x.ID
	}
	return ids
}
