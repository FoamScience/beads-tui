package bd

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/FoamScience/beads-tui/internal/bd/bdtest"
)

// fakeBD serves is from a test dolt server and puts a bd on PATH whose update --body-file - (stdin)
// writes the description back through the dolt client.
func fakeBD(t *testing.T, is Issue) (Client, func() Issue) {
	t.Helper()
	s := bdtest.Start(t)
	s.Issue("issues", is.ID, is.Title, map[string]any{"status": is.Status, "description": is.Description})
	for _, l := range is.Labels {
		s.Exec("INSERT INTO labels (issue_id, label) VALUES (?, ?)", is.ID, l)
	}
	s.Commit("seed")
	port, err := os.ReadFile(filepath.Join(s.Dir, "dolt-server.port"))
	if err != nil {
		t.Fatal(err)
	}
	dolt, err := exec.LookPath("dolt")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", filepath.Join(dir, "cache"))
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	script := `#!/bin/sh
case "$1" in
update) body=$(sed "s/'/''/g; s/\\\\/\\\\\\\\/g")
  printf "UPDATE issues SET description = '%s' WHERE id = '%s'" "$body" "$2" |
  HOME=` + dir + ` ` + dolt + ` --host 127.0.0.1 --port ` + string(port) + ` --no-tls -u root -p '' --use-db beads sql >/dev/null ;;
esac
`
	if err := os.WriteFile(filepath.Join(dir, "bd"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	c := Client{Dir: s.Dir}
	load := func() Issue {
		is, err := c.Show(is.ID)
		if err != nil {
			t.Fatal(err)
		}
		return is
	}
	return c, load
}

func TestLedgerCommit(t *testing.T) {
	ledger := Issue{ID: "tasks-x.1", Status: "pinned", Labels: []string{"live"}, Description: "v1"}
	c, load := fakeBD(t, ledger)

	a, err := c.LedgerCheckout(ledger.ID)
	if err != nil {
		t.Fatal(err)
	}
	b, err := c.LedgerCheckout(ledger.ID)
	if err != nil {
		t.Fatal(err)
	}
	os.WriteFile(a, []byte("v2 from a"), 0o644)
	os.WriteFile(b, []byte("v2 from b"), 0o644)
	if err := c.LedgerCommit(a); err != nil {
		t.Fatal(err)
	}
	if got := load().Description; got != "v2 from a" {
		t.Fatalf("first commit not written: %q", got)
	}
	if err := c.LedgerCommit(b); !errors.Is(err, ErrLedgerStale) {
		t.Fatalf("second commit on a stale checkout: %v, want ErrLedgerStale", err)
	}
	if got := load().Description; got != "v2 from a" {
		t.Fatalf("stale commit overwrote the ledger: %q", got)
	}
	if got, _ := os.ReadFile(b); string(got) != "v2 from b" {
		t.Fatalf("stale commit lost the edit: %q", got)
	}
	if err := c.LedgerCommit(b); err == nil || errors.Is(err, ErrLedgerStale) {
		t.Fatalf("stale checkout committed again: %v, want not a checkout", err)
	}

	ledger.Status = "open"
	c, _ = fakeBD(t, ledger)
	if _, err := c.LedgerCheckout(ledger.ID); err == nil {
		t.Fatal("checked out a bead that is not a live ledger")
	}
}
