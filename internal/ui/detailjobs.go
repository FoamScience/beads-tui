package ui

import (
	"fmt"
	"slices"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/FoamScience/beads-tui/internal/bd"
	"github.com/FoamScience/beads-tui/internal/slurm"
	"github.com/charmbracelet/x/ansi"
)

const (
	doneShown    = 5                // finished jobs a bead's detail lists
	jobLink      = "job "           // leads the job ids among the links of the detail pane
	beadRetryGap = 30 * time.Second // between reads of a bead's accounting while they fail
)

// beadRuns is what accounting holds for one bead.
type beadRuns struct {
	jobs []*slurm.Job
	err  error
}

type beadJobsMsg struct {
	id string
	beadRuns
}

// shownBead is the bead the detail pane shows, if it is on screen.
func (a *App) shownBead() *bd.Issue {
	if a.split() || a.detailOpen || a.override != nil {
		return a.selected()
	}
	return nil
}

// showsLiveJob tells whether the bead on screen has a job that has not finished.
func (a *App) showsLiveJob() bool {
	is := a.shownBead()
	return is != nil && slices.ContainsFunc(a.jobs.all, func(j *slurm.Job) bool { return j.Link.Bead == is.ID && !j.Finished() })
}

// beadJobsCmd reads the accounting of the bead on screen the first time it is shown, and again after a
// failed read. Reads run one at a time, so while j is held only the bead the cursor stops on follows.
func (a *App) beadJobsCmd() tea.Cmd {
	s, is := a.jobs, a.shownBead()
	// the cached snapshot may lack the beads that guessed links need
	if s == nil || s.beadBusy || a.cached || is == nil {
		return nil
	}
	now := time.Now()
	last, asked := s.beadAsked[is.ID]
	if asked && (s.beads[is.ID].err == nil || now.Sub(last) < beadRetryGap) {
		return nil
	}
	if s.beadAsked == nil {
		s.beadAsked = map[string]time.Time{}
	}
	s.beadAsked[is.ID], s.beadBusy = now, true
	if !asked {
		s.queueAsked = time.Time{} // the hidden tab's listing can be minutes old
	}
	id, since := is.ID, is.CreatedAt // no job can name a bead before it exists
	return func() tea.Msg {
		jobs, err := slurm.BeadHistory(id, since)
		return beadJobsMsg{id, beadRuns{jobs, err}}
	}
}

func (a *App) beadJobsRead(m beadJobsMsg) {
	s := a.jobs
	s.beadBusy = false
	s.ver++
	if s.beads == nil {
		s.beads = map[string]beadRuns{}
	}
	if m.err != nil {
		m.jobs = s.beads[m.id].jobs
	} else {
		slurm.Guess(m.jobs, a.prefix, func(id string) bool { return a.snap.Find(id) != nil })
		m.jobs = ofBead(m.jobs, m.id)
	}
	s.beads[m.id] = m.beadRuns
}

func ofBead(jobs []*slurm.Job, id string) []*slurm.Job {
	var out []*slurm.Job
	for _, j := range jobs {
		if j.Link.Bead == id {
			out = append(out, j)
		}
	}
	return out
}

// keepFinished adds the jobs that finished since a bead was read to its runs, before they leave the tab's window.
func (s *jobStore) keepFinished() {
	for _, j := range s.all {
		if b, ok := s.beads[j.Link.Bead]; ok && j.Finished() {
			b.jobs = slurm.Merge(b.jobs, []*slurm.Job{j})
			s.beads[j.Link.Bead] = b
		}
	}
}

// redrawKey changes when the jobs do, and every minute for the times of running ones.
func (s *jobStore) redrawKey(now time.Time) string {
	if s == nil {
		return ""
	}
	return fmt.Sprintf("%d.%d", s.ver, now.Unix()/60)
}

// jobs is the bead's live jobs, its last finished ones and the totals; empty when it has none, unless
// a failed read may hide some.
func (d *detail) jobs(a *App, is *bd.Issue, w int) string {
	s := a.jobs
	if s == nil {
		return ""
	}
	now := time.Now()
	read, ok := s.beads[is.ID]
	sum := slurm.Sum(slurm.Merge(read.jobs, ofBead(s.all, is.ID)), now)
	var b strings.Builder
	if s.queueErr != nil {
		what := "queue: "
		if !s.board.QueueAt.IsZero() {
			what = "queue as of " + age(s.board.QueueAt) + ": "
		}
		b.WriteString(sErr.Render(ansi.Truncate("   "+what+s.queueErr.Error(), w, "…")) + "\n")
	}
	if sum.Jobs == 0 {
		if read.err != nil && s.historyErr == nil { // else accounting is down, which the Jobs tab reports
			b.WriteString(sErr.Render(ansi.Truncate("   accounting: "+read.err.Error(), w, "…")))
		}
		return strings.TrimRight(b.String(), "\n")
	}
	done := sum.Done[:min(len(sum.Done), doneShown)]
	var rows []jobRow
	var add func(ns []*slurm.Node, depth int)
	add = func(ns []*slurm.Node, depth int) {
		for _, n := range ns {
			rows = append(rows, jobRow{job: n.Job, depth: depth, waits: n.Waits})
			add(n.Kids, depth+1)
		}
	}
	add(sum.Live, 0)
	for _, j := range done {
		rows = append(rows, jobRow{job: j})
	}
	v := newJobs()
	for _, r := range rows {
		v.idW = max(v.idW, len(r.job.ID))
	}
	for _, r := range rows {
		b.WriteString(d.mark(jobLink+r.job.ID) + v.renderJob(a, r, false, w-1, now) + "\n")
	}
	b.WriteString(ansi.Truncate("   "+jobTotals(sum, read, ok), w, "…"))
	return b.String()
}

func jobTotals(sum slurm.Work, read beadRuns, ok bool) string {
	if !ok {
		return sDim.Render("total: reading accounting…")
	}
	n := fmt.Sprintf("%d jobs", sum.Jobs)
	if sum.Jobs == 1 {
		n = "1 job"
	}
	var bad []string
	if sum.Failed > 0 {
		bad = append(bad, sErr.Render(fmt.Sprintf("%d failed", sum.Failed)))
	}
	if sum.Cancelled > 0 {
		bad = append(bad, sWarn.Render(fmt.Sprintf("%d cancelled", sum.Cancelled)))
	}
	if len(bad) > 0 {
		n += " (" + strings.Join(bad, ", ") + ")"
	}
	parts := []string{n, hours(sum.CoreTime) + " core-h"}
	if sum.GPUTime > 0 {
		parts = append(parts, hours(sum.GPUTime)+" GPU-h")
	}
	if sum.Guessed > 0 {
		parts = append(parts, sDim.Render(fmt.Sprintf("~%d guessed", sum.Guessed)))
	}
	if read.err != nil {
		parts = append(parts, sErr.Render("last 24 h only: "+read.err.Error()))
	}
	return sDim.Render("total ") + strings.Join(parts, sDim.Render(" · "))
}

func hours(d time.Duration) string {
	if d < time.Hour {
		return fmt.Sprintf("%.2f", d.Hours())
	}
	return fmt.Sprintf("%.1f", d.Hours())
}

// openJob leaves the detail pane for the job's row in the Jobs tab, also for one older than the tab's window.
func (a *App) openJob(id string) tea.Cmd {
	s, is := a.jobs, a.selected()
	if s.byID[id] == nil && is != nil {
		for _, j := range s.beads[is.ID].jobs {
			if j.ID == id && j.State != slurm.Requeued {
				s.pinned = j
			}
		}
	}
	a.focusDetail, a.detailOpen, a.override, a.history = false, false, nil, nil
	i := a.viewIndex("Jobs")
	cmd := a.switchTo(i)
	v := a.views[i].(*jobsView)
	v.Rebuild(a)
	return tea.Batch(cmd, v.reveal(a, id))
}
