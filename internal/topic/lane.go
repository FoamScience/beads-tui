package topic

import (
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/FoamScience/beads-tui/internal/bd"
)

// Recent is how far back a lane topic lists closed work: one day is empty for most lanes, a week
// runs to 60-80 beads for the busy ones (measured on the task DB in December 2026).
const Recent = 72 * time.Hour

// laneField reads the lane a session recorded on the bead, or the lane label.
func laneField(is *bd.Issue) string {
	var m struct {
		Lane string `json:"lane"`
	}
	if len(is.Metadata) > 0 && json.Unmarshal(is.Metadata, &m) == nil && m.Lane != "" {
		return m.Lane
	}
	return is.LabelWithPrefix("lane:")
}

// Lanes are the lanes beads were recorded for.
func Lanes(s *bd.Snapshot) []string {
	var out []string
	for _, is := range s.Issues {
		if l := laneField(is); l != "" {
			out = append(out, l)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// InLane tells whether a bead is lane work: its recorded lane, its lane label, or an assignee that is the lane.
func InLane(is *bd.Issue, lane string) bool {
	return lane != "" && (strings.EqualFold(laneField(is), lane) || strings.EqualFold(is.Assignee, lane))
}

// laneIn finds a lane named next to the word lane in what the user typed, such as "what bugs lane is up to".
func laneIn(typed string, lanes []string) string {
	ws := strings.Fields(strings.ToLower(typed))
	for i, w := range ws {
		if w != "lane" && w != "lanes" {
			continue
		}
		for _, j := range []int{i - 1, i + 1} {
			if j < 0 || j >= len(ws) {
				continue
			}
			for _, l := range lanes {
				if strings.EqualFold(l, strings.Trim(ws[j], "'\":,?")) {
					return l
				}
			}
		}
	}
	return ""
}

// LaneBeads are what the lane works on now, with what was added and dropped by hand.
func (t *Topic) LaneBeads(s *bd.Snapshot) []string {
	out := slices.Clone(t.Added)
	for _, is := range s.Issues {
		if is.Status == "in_progress" && InLane(is, t.Lane) && !slices.Contains(t.Dropped, is.ID) && !slices.Contains(out, is.ID) {
			out = append(out, is.ID)
		}
	}
	slices.SortFunc(out, func(x, y string) int {
		if bd.IDLess(x, y) {
			return -1
		}
		if bd.IDLess(y, x) {
			return 1
		}
		return 0
	})
	return out
}

// ClosedLately tells whether the lane closed the bead within Recent of now.
func ClosedLately(is *bd.Issue, lane string, now time.Time) bool {
	return is.Closed() && is.ClosedAt != nil && now.Sub(*is.ClosedAt) < Recent && InLane(is, lane)
}
