package ui

import (
	"fmt"
	"sort"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/FoamScience/beads-tui/internal/bd"
)

// milestonesView lists bd milestone beads with the beads they collect, grouped by epic. Targets of
// blocking edges must close before the milestone can (they keep it out of bd ready); targets of
// tracks edges and children are only followed. A checkpoint can so gather beads from several epics
// without moving them.
type milestonesView struct {
	listView
	closed bool // also list closed milestones and closed members
}

func newMilestones() *milestonesView {
	return &milestonesView{listView: listView{empty: "no milestones for this filter: bd create -t milestone, then bd dep add <milestone> <bead> [-t tracks]"}}
}

func (v *milestonesView) Name() string { return "Milestones" }

// milestoneMembers splits the beads a milestone collects into those that must close first
// (blocking edges) and those it only tracks (tracks edges, children); gates are left out.
func milestoneMembers(s *bd.Snapshot, m *bd.Issue) (gate, tracked []*bd.Issue) {
	seen := map[string]bool{}
	add := func(to *[]*bd.Issue, is *bd.Issue) {
		if is != nil && is.IssueType != "gate" && !seen[is.ID] {
			seen[is.ID] = true
			*to = append(*to, is)
		}
	}
	for _, d := range m.Dependencies {
		if bd.Blocking(d.Type) {
			add(&gate, s.Find(d.DependsOnID))
		}
	}
	for _, d := range m.Dependencies {
		if d.Type == "tracks" {
			add(&tracked, s.Find(d.DependsOnID))
		}
	}
	for _, c := range s.Children[m.ID] {
		add(&tracked, c)
	}
	return gate, tracked
}

func closedCount(is []*bd.Issue) int {
	n := 0
	for _, x := range is {
		if x.Closed() {
			n++
		}
	}
	return n
}

func (v *milestonesView) milestones(a *App) []*bd.Issue {
	var ms []*bd.Issue
	for _, is := range a.snap.Issues {
		if is.IssueType == "milestone" && (v.closed || !is.Closed()) && a.machineMatch(is) {
			ms = append(ms, is)
		}
	}
	sort.SliceStable(ms, func(i, j int) bool {
		if ci, cj := ms[i].Closed(), ms[j].Closed(); ci != cj {
			return cj
		}
		if di, dj := ms[i].DueAt, ms[j].DueAt; (di == nil) != (dj == nil) {
			return dj == nil
		} else if di != nil && !di.Equal(*dj) {
			return di.Before(*dj)
		}
		if ms[i].Priority != ms[j].Priority {
			return ms[i].Priority < ms[j].Priority
		}
		return bd.IDLess(ms[i].ID, ms[j].ID)
	})
	return ms
}

func (v *milestonesView) Rebuild(a *App) {
	var rows []row
	for i, m := range v.milestones(a) {
		if i > 0 {
			rows = append(rows, row{spacer: true})
		}
		gate, tracked := milestoneMembers(a.snap, m)
		gdone, tdone := closedCount(gate), closedCount(tracked)
		var flags []string
		if len(gate) > 0 {
			active, blocked := 0, 0
			for _, is := range gate {
				switch {
				case is.Closed():
				case is.Status == "in_progress":
					active++
				case is.Status == "blocked" || len(a.snap.BlockChain(is)) > 0:
					blocked++
				}
			}
			if active > 0 {
				flags = append(flags, sAccent.Render(fmt.Sprintf("%d active", active)))
			}
			if blocked > 0 {
				flags = append(flags, sErr.Render(fmt.Sprintf("%d blocked", blocked)))
			}
		}
		if d := dueChip(m, time.Now()); d != "" {
			flags = append(flags, d)
		}
		var right []string
		if len(flags) > 0 {
			right = append(right, strings.Join(flags, " "))
		}
		if len(gate) > 0 {
			label := sWarn.Render("gate")
			if gdone == len(gate) {
				label = sOK.Render("gate")
			}
			right = append(right, label+" "+progressBar(gdone, len(gate), 5)+sDim.Render(fmt.Sprintf(" %d/%d", gdone, len(gate))))
		}
		all := len(gate) + len(tracked)
		right = append(right, sDim.Render("all")+" "+progressBar(gdone+tdone, all, 5)+sDim.Render(fmt.Sprintf(" %d/%d", gdone+tdone, all)))
		rows = append(rows, row{issue: m, header: epicBadge(a, m), right: strings.Join(right, "  ")})
		rows = append(rows, v.section(a, sWarn.Render("must close"), gate)...)
		rows = append(rows, v.section(a, sDim.Render("tracking"), tracked)...)
	}
	v.SetRows(rows)
}

// section is one kind of member under its own subheader, grouped by epic; counts cover every
// member, the rows only those the machine filter keeps. An empty section is left out.
func (v *milestonesView) section(a *App, title string, members []*bd.Issue) []row {
	body := v.memberRows(a, members)
	if len(body) == 0 {
		return nil
	}
	h := row{header: "  " + title, right: sDim.Render(fmt.Sprintf("%d/%d", closedCount(members), len(members)))}
	return append([]row{h}, body...)
}

func (v *milestonesView) memberRows(a *App, members []*bd.Issue) []row {
	groups := map[string][]*bd.Issue{}
	for _, is := range members {
		key := ""
		if e := a.snap.Epic(is); e != nil {
			key = e.ID
		}
		groups[key] = append(groups[key], is)
	}
	keys := make([]string, 0, len(groups))
	for k := range groups {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if (keys[i] == "") != (keys[j] == "") {
			return keys[j] == ""
		}
		return bd.IDLess(keys[i], keys[j])
	})
	var rows []row
	for _, k := range keys {
		g := groups[k]
		sort.SliceStable(g, func(i, j int) bool {
			if ci, cj := g[i].Closed(), g[j].Closed(); ci != cj {
				return cj
			}
			if g[i].Priority != g[j].Priority {
				return g[i].Priority < g[j].Priority
			}
			return bd.IDLess(g[i].ID, g[j].ID)
		})
		var shown []row
		for _, is := range g {
			if (v.closed || !is.Closed()) && a.machineMatch(is) {
				shown = append(shown, row{issue: is, indent: 3})
			}
		}
		if len(shown) == 0 {
			continue
		}
		h := row{header: "    " + sDim.Render("(no epic)")}
		if e := a.snap.ByID[k]; e != nil {
			h = row{issue: e, header: "    " + epicBadge(a, e)}
		}
		h.right = sDim.Render(fmt.Sprintf("%d/%d", closedCount(g), len(g)))
		rows = append(rows, h)
		rows = append(rows, shown...)
	}
	return rows
}

// dueChip reads a due date as time left, yellow inside three days, red once past; a closed
// milestone shows none.
func dueChip(is *bd.Issue, now time.Time) string {
	if is.DueAt == nil || is.Closed() {
		return ""
	}
	d := is.DueAt.Sub(now)
	switch {
	case d < 0:
		return sErr.Render("overdue " + span(-d))
	case d < 72*time.Hour:
		return sWarn.Render("due " + span(d))
	}
	return sDim.Render("due " + span(d))
}

func span(d time.Duration) string {
	if d < 48*time.Hour {
		return fmt.Sprintf("%dh", int(d.Hours()))
	}
	return fmt.Sprintf("%dd", int(d.Hours()/24))
}

func (v *milestonesView) Update(a *App, k tea.KeyPressMsg) (bool, tea.Cmd) {
	if k.String() == "H" {
		v.closed = !v.closed
		v.Rebuild(a)
		return true, nil
	}
	return v.HandleKey(k.String()), nil
}

func (v *milestonesView) Render(a *App, w, h int) string {
	chip := sChipOn.Render("open")
	if v.closed {
		chip += " " + sChipOn.Render("closed")
	}
	top := header(a, w, sDim.Render("show ")+chip)
	return strings.Join(top, "\n") + "\n" + v.listView.Render(a, w, h-len(top))
}

func (v *milestonesView) Hints() []string { return []string{"H closed", "M machine", "[/] group"} }
