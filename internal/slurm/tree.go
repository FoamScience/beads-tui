package slurm

import (
	"cmp"
	"slices"
	"strings"

	"github.com/FoamScience/beads-tui/internal/bd"
)

// Lane holds the jobs of one Slurm account, grouped by the bead they run for.
type Lane struct {
	Name    string
	Running int
	Waiting int // pending for any reason
	Groups  []*Group
}

// Group is the jobs of one lane with the same bead; without one, those of the same session, whose
// bead is unclear, or, with neither, the unlinked ones.
type Group struct {
	Lane    string
	Bead    string
	Session string
	Live    []*Node
	Done    []*Job // newest first
}

// Guessed tells whether every job of the group was tied to its bead by a guess.
func (g *Group) Guessed() bool {
	for _, n := range g.Live {
		if !n.guessed() {
			return false
		}
	}
	return !slices.ContainsFunc(g.Done, func(j *Job) bool { return j.Link.Source != Guessed })
}

// Node is a live job with the jobs of its group that wait on it.
type Node struct {
	Job   *Job
	Kids  []*Node
	Waits []string // jobs it waits on that it is not nested under
}

func (n *Node) guessed() bool {
	return n.Job.Link.Source == Guessed && !slices.ContainsFunc(n.Kids, func(k *Node) bool { return !k.guessed() })
}

// Tree arranges the jobs by lane, bead and dependency: lanes and beads with live jobs first, every
// job exactly once.
func Tree(jobs []*Job) []*Lane {
	lanes := map[string]*Lane{}
	groups := map[[3]string]*Group{}
	members := map[*Group][]*Job{}
	var out []*Lane
	for _, j := range jobs {
		l := lanes[j.Lane]
		if l == nil {
			l = &Lane{Name: j.Lane}
			lanes[j.Lane] = l
			out = append(out, l)
		}
		key := [3]string{j.Lane, j.Link.Bead, ""}
		if j.Link.Bead == "" {
			key[2] = j.Link.Session
		}
		g := groups[key]
		if g == nil {
			g = &Group{Lane: key[0], Bead: key[1], Session: key[2]}
			groups[key] = g
			l.Groups = append(l.Groups, g)
		}
		switch j.State {
		case Running:
			l.Running++
		case Pending, Waiting, Requeued:
			if j.End.IsZero() {
				l.Waiting++
			}
		}
		if j.State.Live() && j.End.IsZero() || j.State == Ended {
			members[g] = append(members[g], j)
		} else {
			g.Done = append(g.Done, j)
		}
	}
	for _, l := range out {
		for _, g := range l.Groups {
			g.Live = nest(members[g])
			slices.SortStableFunc(g.Done, func(a, b *Job) int { return cmp.Or(b.End.Compare(a.End), compareIDs(b.ID, a.ID)) })
		}
		slices.SortStableFunc(l.Groups, func(a, b *Group) int {
			return cmp.Or(liveFirst(len(a.Live), len(b.Live)), cmp.Compare(a.rank(), b.rank()), compareIDs(a.Bead, b.Bead), strings.Compare(a.Session, b.Session))
		})
	}
	slices.SortStableFunc(out, func(a, b *Lane) int {
		return cmp.Or(liveFirst(a.Running+a.Waiting, b.Running+b.Waiting), strings.Compare(a.Name, b.Name))
	})
	return out
}

func liveFirst(a, b int) int { return cmp.Compare(min(b, 1), min(a, 1)) }

// rank puts beads before sessions whose bead is unclear, and unlinked jobs last.
func (g *Group) rank() int {
	switch {
	case g.Bead != "":
		return 0
	case g.Session != "":
		return 1
	}
	return 2
}

// nest hangs each waiting job under the last-queued job of the same group it waits on.
func nest(jobs []*Job) []*Node {
	nodes := map[string]*Node{}
	for _, j := range jobs {
		nodes[j.ID] = &Node{Job: j}
	}
	parent := map[*Node]*Node{}
	under := func(n, p *Node) bool { // whether p already hangs under n
		for ; p != nil; p = parent[p] {
			if p == n {
				return true
			}
		}
		return false
	}
	var roots []*Node
	for _, j := range jobs {
		n := nodes[j.ID]
		var p *Node
		for _, id := range j.Deps {
			if d := nodes[id]; d != nil && !under(n, d) && (p == nil || compareIDs(d.Job.ID, p.Job.ID) > 0) {
				p = d
			}
		}
		for _, id := range j.Deps {
			if p == nil || id != p.Job.ID {
				n.Waits = append(n.Waits, id)
			}
		}
		if p == nil {
			roots = append(roots, n)
			continue
		}
		parent[n] = p
		p.Kids = append(p.Kids, n)
	}
	for _, n := range nodes {
		sortNodes(n.Kids)
	}
	sortNodes(roots)
	return roots
}

// sortNodes puts running jobs first, oldest first, then the others by priority.
func sortNodes(ns []*Node) {
	started := func(n *Node) int {
		if n.Job.Start.IsZero() {
			return 1
		}
		return 0
	}
	slices.SortFunc(ns, func(a, b *Node) int {
		return cmp.Or(cmp.Compare(started(a), started(b)), a.Job.Start.Compare(b.Job.Start),
			cmp.Compare(b.Job.Priority, a.Job.Priority), compareIDs(a.Job.ID, b.Job.ID))
	})
}

func compareIDs(a, b string) int {
	switch {
	case bd.IDLess(a, b):
		return -1
	case bd.IDLess(b, a):
		return 1
	}
	return 0
}
