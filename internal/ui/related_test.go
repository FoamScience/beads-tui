package ui

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/FoamScience/beads-tui/internal/bd"
)

func TestRelatedRanksLinkedTwinAndDropsHub(t *testing.T) {
	issues := []bd.Issue{
		{ID: "t-s", Title: "Impeller mesh refinement for centrifugal pump", Description: "snappyHexMesh refinement levels around the impeller blades are too coarse",
			Dependencies: []bd.Dependency{{IssueID: "t-s", DependsOnID: "t-twin", Type: "discovered-from"}}},
		{ID: "t-twin", Title: "Refine impeller blade mesh in centrifugal pump", Description: "snappyHexMesh impeller blades refinement levels coarse"},
		{ID: "t-u", Title: "Pump impeller blade count study", Description: "impeller blade count against head"},
		{ID: "t-hub", Title: "Weekly log", Description: "impeller mesh refinement pump"},
	}
	var hub []string
	for i := range 12 {
		w := fmt.Sprintf("topic%c", 'a'+i)
		issues = append(issues, bd.Issue{ID: fmt.Sprintf("t-f%d", i), Title: w + " note"})
		hub = append(hub, w, w, w)
	}
	issues[3].Description += " " + strings.Join(hub, " ")
	for i := range issues {
		issues[i].IssueType, issues[i].Status = "task", "open"
	}
	a := New(bd.Client{Dir: t.TempDir()})
	a.state, a.host = defaultState(), "u-host"
	a.Update(snapshotMsg{Load: bd.Load{Issues: issues, Full: true}, gen: a.gen})

	a.relatedOf["t-s"] = relatedIDs(indexNow(a), "t-s")
	rel, _ := a.relatedHits(a.snap.ByID["t-s"])
	if len(rel) == 0 || rel[0].issue.ID != "t-twin" || !rel[0].linked {
		t.Fatalf("linked twin should lead: %+v", rel)
	}
	var ids []string
	for _, r := range rel {
		ids = append(ids, r.issue.ID)
		if r.issue.ID == "t-hub" {
			t.Fatalf("hub kept: %+v", rel)
		}
		if r.issue.ID == "t-u" && r.linked {
			t.Fatalf("t-u is not linked")
		}
	}
	if !slices.Contains(ids, "t-u") {
		t.Fatalf("unlinked neighbour missing: %v", ids)
	}

	hints := a.duplicateHints("refine the impeller blade mesh, centrifugal pump")
	if len(hints) == 0 || len(hints) > 3 || hints[0].ID != "t-twin" {
		t.Fatalf("duplicate hint: %v", hints)
	}
}
