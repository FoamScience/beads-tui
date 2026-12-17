package ui

import (
	"fmt"
	"slices"
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/FoamScience/beads-tui/internal/bd"
)

const (
	relatedShow = 8  // alike beads given the reverse check and shown
	relatedRev  = 10 // a shown bead must rank the open bead within this many of its own alike beads
	dupHints    = 3
)

type relatedHit struct {
	issue  *bd.Issue
	linked bool
}

// indexMsg brings a search index built off the UI goroutine; relatedMsg one bead's related ids.
type indexMsg struct {
	gen int
	x   *searchIndex
}

type relatedMsg struct {
	gen int
	id  string
	ids []string
}

// indexBuild copies what the index reads, so it can be built off the UI goroutine while
// optimistic writes edit the snapshot's issues in place.
func (a *App) indexBuild() func() *searchIndex {
	docs := make([]*bd.Issue, len(a.snap.Issues))
	heads := make([]string, len(a.snap.Issues))
	for i, is := range a.snap.Issues {
		docs[i] = &bd.Issue{ID: is.ID, Title: is.Title, Description: is.Description, Notes: is.Notes}
		heads[i] = fmt.Sprintf("%s %s  %s  %s %s", statusGlyph[is.Status], a.shortID(is.ID), is.Title, strings.Join(is.Labels, " "), is.ID)
	}
	return func() *searchIndex { return newSearchIndex(docs, heads) }
}

// indexedText is what the index reads from a bead; an edit that changes it drops the index.
func indexedText(is *bd.Issue) string {
	return strings.Join(append([]string{is.Title, is.Description, is.Notes}, is.Labels...), "\x00")
}

// dropIndex forgets the index and the related lookups built from it; the next background
// pass builds them again for the snapshot as it is now.
func (a *App) dropIndex() {
	a.snapGen++
	a.search, a.relatedOf = nil, map[string][]string{}
}

// indexCmd builds the index in the background, one build at a time: a build that lands
// stale is dropped and the next background pass starts one for the latest snapshot.
func (a *App) indexCmd() tea.Cmd {
	if a.search != nil || a.indexBusy {
		return nil
	}
	a.indexBusy = true
	build, gen := a.indexBuild(), a.snapGen
	return func() tea.Msg { return indexMsg{gen, build()} }
}

// backgroundCmd keeps the index and the shown bead's related lookup coming while something
// on screen uses them: the / search, the create prompt's hints or the Related section.
func (a *App) backgroundCmd() tea.Cmd {
	want := a.relatedWanted()
	if a.search == nil {
		if want != nil || a.modal != nil && a.modal.wantsIndex || a.topics().toMatch != nil {
			return a.indexCmd()
		}
		return nil
	}
	if want == nil || a.relatedBusy {
		return nil
	}
	a.relatedBusy = true
	x, gen, id := a.search, a.snapGen, want.ID
	return func() tea.Msg { return relatedMsg{gen, id, relatedIDs(x, id)} }
}

func relatedIDs(x *searchIndex, id string) []string {
	out := []string{}
	if doc := slices.Index(x.ids, id); doc >= 0 {
		for _, i := range x.related(doc, relatedShow, relatedRev) {
			out = append(out, x.ids[i])
		}
	}
	return out
}

// relatedWanted is the bead whose Related section is on screen and not looked up yet.
// Lookups run one at a time, so while j is held only the bead the cursor stops on follows.
func (a *App) relatedWanted() *bd.Issue {
	is := a.selected()
	shown := a.split() || a.detailOpen || a.override != nil
	if !shown || is == nil || a.snap.ByID[is.ID] != is || a.detail.collapsed["related"] {
		return nil
	}
	if _, ok := a.relatedOf[is.ID]; ok {
		return nil
	}
	return is
}

// relatedHits marks each related bead linked when a dependency or parent edge joins it to is
// either way; the M machine filter applies as in /, which also keeps closed beads.
func (a *App) relatedHits(is *bd.Issue) ([]relatedHit, bool) {
	ids, ok := a.relatedOf[is.ID]
	wide := a.machineFilter() == allMachines
	var out []relatedHit
	for _, id := range ids {
		if c := a.snap.Find(id); c != nil && (wide || a.machineMatch(c)) {
			out = append(out, relatedHit{c, linked(is, c)})
		}
	}
	return out, ok
}

func linked(x, y *bd.Issue) bool {
	if x.Parent == y.ID || y.Parent == x.ID {
		return true
	}
	for _, d := range x.Dependencies {
		if d.DependsOnID == y.ID {
			return true
		}
	}
	for _, d := range y.Dependencies {
		if d.DependsOnID == x.ID {
			return true
		}
	}
	return false
}

func (d *detail) related(a *App, is *bd.Issue, w int) string {
	if a.snap.ByID[is.ID] != is {
		return ""
	}
	hits, ok := a.relatedHits(is)
	if !ok {
		return sDim.Render("   looking…")
	}
	var b strings.Builder
	for _, r := range hits {
		kind := sDim.Render("unlinked")
		if r.linked {
			kind = sAccent.Render("linked  ")
		}
		l := fmt.Sprintf("%s%s %s %s %s", d.markRelated(r.issue.ID), kind, glyph(a.snap, r.issue), a.shortID(r.issue.ID), r.issue.Title)
		b.WriteString(ansi.Truncate(l, w, "…") + "\n")
	}
	return strings.TrimRight(b.String(), "\n")
}

// linkRelated adds a related edge from the open bead to the Related row under the link cursor.
func (a *App) linkRelated() tea.Cmd {
	is, target := a.selected(), a.snap.Find(a.detail.selectedRelated())
	if is == nil || target == nil {
		return flash("tab to a Related row first")
	}
	if linked(is, target) {
		return flash(a.shortID(target.ID) + " is already linked")
	}
	src, dst := is.ID, target.ID
	mutate := a.mut(src, func(i *bd.Issue) {
		i.Dependencies = append(i.Dependencies, bd.Dependency{IssueID: src, DependsOnID: dst, Type: "related"})
	})
	return a.write(fmt.Sprintf("%s related to %s", a.shortID(src), a.shortID(dst)), mutate, "dep", "add", src, dst, "--type", "related")
}

// duplicateHints are the beads that best match a title being typed for a new bead, among those
// / would show; nil until the index is ready. Only words of 3 or more characters count, as
// finished words: no prefix expansion of the one still being typed.
func (a *App) duplicateHints(title string) []*bd.Issue {
	var words []string
	for _, w := range searchTokens(title) {
		if len([]rune(w)) >= 3 {
			words = append(words, w)
		}
	}
	if len(words) == 0 || a.search == nil {
		return nil
	}
	wide := a.machineFilter() == allMachines
	var out []*bd.Issue
	for _, i := range a.search.rank(strings.Join(words, " ") + " ") {
		if is := a.snap.Issues[i]; wide || a.machineMatch(is) {
			out = append(out, is)
			if len(out) == dupHints {
				break
			}
		}
	}
	return out
}

// duplicateBody draws the hints under the title prompt, ranking again only when the title or the index changes.
func (a *App) duplicateBody(m *modal) func(w, h int) string {
	var lastTitle string
	var lastX *searchIndex
	var hints []*bd.Issue
	return func(w, h int) string {
		if t := m.input.Value(); t != lastTitle || a.search != lastX {
			lastTitle, lastX, hints = t, a.search, a.duplicateHints(t)
		}
		if len(hints) == 0 {
			return sDim.Render("type a title; similar beads show here")
		}
		lines := []string{sDim.Render("similar beads:")}
		for _, is := range hints {
			lines = append(lines, ansi.Truncate(fmt.Sprintf(" %s %s %s", glyph(a.snap, is), a.shortID(is.ID), is.Title), w, "…"))
		}
		return strings.Join(lines, "\n")
	}
}
