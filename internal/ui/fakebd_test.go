package ui

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/FoamScience/beads-tui/internal/bd"
	"github.com/FoamScience/beads-tui/internal/bd/bdtest"
)

// fakeBD puts a bd on PATH that logs each call's args and then runs the shell snippet body, and
// returns a func reading the last logged call.
func fakeBD(t *testing.T, body string) func() string {
	dir := t.TempDir()
	log := filepath.Join(dir, "args")
	script := "#!/bin/sh\necho \"$*\" >> " + log + "\n" + body + "\n"
	if err := os.WriteFile(filepath.Join(dir, "bd"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	return func() string {
		b, _ := os.ReadFile(log)
		lines := strings.Split(strings.TrimSpace(string(b)), "\n")
		return lines[len(lines)-1]
	}
}

// seed writes issues, their labels and their edges (parent included) into a test server.
func seed(s *bdtest.Server, issues []bd.Issue) {
	for _, is := range issues {
		table, labels, deps := "issues", "labels", "dependencies"
		if is.Ephemeral {
			table, labels, deps = "wisps", "wisp_labels", "wisp_dependencies"
		}
		at := is.UpdatedAt
		if at.IsZero() {
			at = time.Now()
		}
		s.Issue(table, is.ID, is.Title, map[string]any{"status": is.Status, "issue_type": is.IssueType, "priority": is.Priority,
			"await_type": is.AwaitType, "ephemeral": is.Ephemeral, "created_at": at.UTC(), "updated_at": at.UTC()})
		for _, l := range is.Labels {
			s.Exec("INSERT INTO "+labels+" (issue_id, label) VALUES (?, ?)", is.ID, l)
		}
		edges := is.Dependencies
		if is.Parent != "" {
			edges = append(edges, bd.Dependency{DependsOnID: is.Parent, Type: "parent-child"})
		}
		for i, d := range edges {
			s.Exec("INSERT INTO "+deps+" (id, issue_id, depends_on_issue_id, type, created_by) VALUES (?, ?, ?, ?, 'test')",
				fmt.Sprintf("%s-%d", is.ID, i), is.ID, d.DependsOnID, d.Type)
		}
	}
	s.Commit("seed")
}
