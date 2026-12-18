package ui

import (
	"fmt"
	"slices"
	"time"

	"github.com/FoamScience/beads-tui/internal/bd"
	"github.com/FoamScience/beads-tui/internal/topic"
)

// bigParent is the most children a parent of lane work lists in full; a larger one, such as a release
// epic, lists only what the lane works on and closed lately.
const (
	bigParent    = 20
	recentShown  = 5
	parentIndent = "  "
)

// buildLane shows what a lane works on now, each bead under its parent with the parent's progress and
// what the lane closed there lately.
func (v *topicsView) buildLane(a *App, t *topic.Topic) {
	now := time.Now()
	var active []*bd.Issue
	for _, is := range a.topicBeads(t.Beads) {
		if !is.Closed() {
			active = append(active, is)
		}
		v.rows = append(v.rows, a.topicNow(t, is)...)
	}
	if len(v.rows) > 0 {
		v.rows = append([]topicRow{{title: true, text: sSection.Render("NOW")}}, v.rows...)
	}
	var parents []string
	add := func(is *bd.Issue) {
		if !slices.Contains(parents, is.Parent) {
			parents = append(parents, is.Parent)
		}
	}
	for _, is := range active {
		add(is)
	}
	for _, is := range a.snap.Issues {
		if topic.ClosedLately(is, t.Lane, now) {
			add(is)
		}
	}
	if len(parents) > 0 {
		v.section("LARGER WORK")
	}
	for _, pid := range parents {
		v.laneGroup(a, t, pid, active, now)
	}
	v.watch(a, t)
}

func (v *topicsView) laneGroup(a *App, t *topic.Topic, pid string, active []*bd.Issue, now time.Time) {
	p, kids := a.snap.ByID[pid], a.snap.Children[pid]
	if p == nil {
		v.rows = append(v.rows, topicRow{text: sDim.Render("no parent")})
		for _, is := range a.snap.Issues {
			if is.Parent == "" || a.snap.ByID[is.Parent] == nil {
				kids = append(kids, is)
			}
		}
	} else {
		closed := 0
		for _, k := range kids {
			if k.Closed() {
				closed++
			}
		}
		right := fmt.Sprintf("%s %d/%d closed", progressBar(closed, len(kids), topicBarW), closed, len(kids))
		v.rows = append(v.rows, topicRow{key: "group " + pid, issue: p, right: right,
			text: glyph(a.snap, p) + " " + sBold.Render(a.shortID(p.ID)) + " " + p.Title})
	}
	big := p == nil || len(kids) > bigParent
	var before, open, recent []*bd.Issue
	for _, k := range kids {
		switch {
		case slices.Contains(active, k):
		case topic.ClosedLately(k, t.Lane, now):
			recent = append(recent, k)
		case k.Closed():
			before = append(before, k)
		case !big:
			open = append(open, k)
		}
	}
	if !big && len(before) > 0 {
		v.rows = append(v.rows, topicRow{text: parentIndent + sOK.Render("✓") + sDim.Render(fmt.Sprintf(" %d closed before", len(before)))})
	}
	slices.SortFunc(recent, func(x, y *bd.Issue) int { return y.ClosedAt.Compare(*x.ClosedAt) })
	for i, k := range recent {
		if i == recentShown {
			v.rows = append(v.rows, topicRow{text: parentIndent + sDim.Render(fmt.Sprintf("+%d more closed in %s", len(recent)-i, age(now.Add(-topic.Recent))))})
			break
		}
		v.rows = append(v.rows, topicRow{key: "closed " + k.ID, issue: k, right: sDim.Render(age(*k.ClosedAt)),
			text: parentIndent + glyph(a.snap, k) + " " + sDim.Render(a.shortID(k.ID)) + " " + k.Title})
	}
	for _, is := range active {
		if is.Parent == pid || p == nil && slices.Contains(kids, is) {
			v.beadRows(a, t, is, parentIndent)
		}
	}
	for _, k := range open {
		v.rows = append(v.rows, topicRow{key: "open " + k.ID, issue: k,
			text: parentIndent + glyph(a.snap, k) + " " + sDim.Render(a.shortID(k.ID)+" "+k.Title)})
	}
}
