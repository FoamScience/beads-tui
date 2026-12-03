package ui

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/FoamScience/beads-tui/internal/bd"
	"github.com/charmbracelet/x/ansi"
)

func TestWorkStepChip(t *testing.T) {
	a := New(bd.Client{Dir: t.TempDir()})
	a.state, a.host = defaultState(), "u-host"
	a.Update(tea.WindowSizeMsg{Width: 140, Height: 30})
	issues := fixture()
	issues[1].Metadata = []byte(`{"step":"impl"}`)
	a.Update(snapshotMsg{Load: bd.Load{Issues: issues, Full: true}, gen: a.gen})
	if out := ansi.Strip(a.render()); !strings.Contains(out, "impl Active child") {
		t.Fatalf("Now row lacks the step chip:\n%s", out)
	}
	a.views[a.viewIndex("Now")].(*nowView).HandleKey("j")
	a.detailOpen = true
	if out := ansi.Strip(a.render()); !strings.Contains(out, "step impl") {
		t.Fatalf("detail meta line lacks the step:\n%s", out)
	}

	issues = fixture()
	a.Update(snapshotMsg{Load: bd.Load{Issues: issues, Full: true}, gen: a.gen})
	if out := ansi.Strip(a.render()); strings.Contains(out, "step ") || strings.Contains(out, "impl Active") {
		t.Fatalf("a bead without step shows one:\n%s", out)
	}
}
