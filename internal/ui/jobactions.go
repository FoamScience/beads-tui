package ui

import (
	"fmt"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/FoamScience/beads-tui/internal/bd"
	"github.com/FoamScience/beads-tui/internal/slurm"
	"github.com/charmbracelet/x/ansi"
)

// jobAction handles the keys that act on the selected job: its bead, its agent and cancelling it.
func (a *App) jobAction(j *slurm.Job, k string) (bool, tea.Cmd) {
	if j == nil {
		return false, nil
	}
	var is *bd.Issue
	if j.Link.Bead != "" {
		is = a.snap.Find(j.Link.Bead)
	}
	switch k {
	case "B":
		switch {
		case is != nil:
			a.override, a.history, a.focusDetail = is, nil, true
			return true, nil
		case j.Link.Bead != "":
			return true, flash("bead " + j.Link.Bead + " of job " + j.ID + " is not in the DB")
		}
		return true, flash("no bead is known for job " + j.ID)
	case "R":
		if j.Link.Session == "" && is == nil {
			return true, flash("no agent session is known for job " + j.ID)
		}
		link := j.Link
		return true, func() tea.Msg { return jobAgentMsg{link, pollHerdr()().(herdrMsg)} }
	case "X":
		if !j.Queued() {
			return true, flash("job " + j.ID + " has ended, there is nothing to cancel")
		}
		a.modal = a.cancelDialog(*j)
		return true, nil
	}
	return false, nil
}

// jobAgentMsg carries the panes herdr runs at the moment the agent of a job is asked for.
type jobAgentMsg struct {
	link  slurm.Link
	herdr herdrMsg
}

// jobAgent focuses the session that queued the job, else a live agent of its bead, and resumes a session
// only when neither runs: a second one on the same bead would work against the first.
func (a *App) jobAgent(m jobAgentMsg) tea.Cmd {
	if m.herdr.err != nil {
		return flashErr(fmt.Errorf("herdr does not answer, so nothing was focused or resumed: %w", m.herdr.err))
	}
	a.herdr = m.herdr.panes
	if p, ok := a.herdr[m.link.Session]; ok {
		return focusPane(p)
	}
	is := a.snap.Find(m.link.Bead)
	if is != nil {
		if p, ok := a.agentOf(is); ok {
			return focusPane(p)
		}
	}
	if m.link.Session != "" {
		return resumeClaude(session{id: m.link.Session})
	}
	if is == nil {
		return flash("bead " + m.link.Bead + " is no longer in the DB")
	}
	return a.resume(is)
}

type jobCancelMsg struct {
	job        slurm.Job
	dependents []string
	states     map[string]string // of the dependents, after the cancel
	err        error
}

// cancelDialog names the job, whom it runs for and every job waiting on it, and cancels it on yes.
func (a *App) cancelDialog(j slurm.Job) *modal {
	dropped, starting, waiting := slurm.Dependents(a.jobs.all, j.ID)
	ids := make([]string, len(dropped))
	for i, d := range dropped {
		ids[i] = d.ID
	}
	m := newConfirm("Cancel job "+j.ID+"?", func() tea.Cmd {
		a.flash, a.flashErr, a.flashAt = "cancelling job "+j.ID+"…", false, time.Now()
		return func() tea.Msg {
			states, err := slurm.Cancel(j, ids)
			return jobCancelMsg{j, ids, states, err}
		}
	})
	m.list = []string{
		sDim.Render("job     ") + jobStyle(j.State).Render(j.Word) + " " + jobName(&j),
		sDim.Render("bead    ") + a.jobBead(&j),
		sDim.Render("session ") + a.jobSession(&j),
	}
	if len(dropped) == 0 {
		m.list = append(m.list, sDim.Render("no other job is cancelled with it"))
	}
	for _, g := range []struct {
		title string
		jobs  []*slurm.Job
	}{
		{sWarn.Render(fmt.Sprintf("Slurm cancels %d more with it:", len(dropped))), dropped},
		{sWarn.Render("will start:"), starting},
		{sDim.Render("keep waiting for others:"), waiting},
	} {
		if len(g.jobs) > 0 {
			m.list = append(m.list, g.title)
		}
		for _, d := range g.jobs {
			m.list = append(m.list, "  "+d.ID+" "+sDim.Render(d.Lane)+" "+jobName(d))
		}
	}
	return m
}

func (a *App) jobBead(j *slurm.Job) string {
	if j.Link.Bead == "" {
		return sWarn.Render("not known")
	}
	out := a.shortID(j.Link.Bead)
	if is := a.snap.Find(j.Link.Bead); is != nil {
		out += " " + is.Title
	}
	if j.Link.Source == slurm.Guessed {
		out = sDim.Render("guessed ") + out
	}
	return out
}

func (a *App) jobSession(j *slurm.Job) string {
	if j.Link.Session == "" {
		return sWarn.Render("not known")
	}
	glyph, label, st := a.sessionBadge(j.Link.Session)
	return cellStyles[st](glyph + " " + label)
}

// jobCancelled reports how a cancel went and reads the queue and accounting again.
func (a *App) jobCancelled(m jobCancelMsg) tea.Cmd {
	a.flash = ""
	a.jobs.queueAsked, a.jobs.historyAsked = time.Time{}, time.Time{}
	if m.err != nil {
		a.notice = sErr.Render(m.err.Error())
		return a.jobsPoll()
	}
	var gone, left []string
	for _, id := range m.dependents {
		if st := m.states[id]; st == "cancelled" {
			gone = append(gone, id)
		} else {
			left = append(left, id+" ("+st+")")
		}
	}
	text := "✓ cancelled job " + m.job.ID + " (" + ansi.Truncate(jobName(&m.job), 30, "…") + ")"
	if len(gone) > 0 {
		text += " and " + strings.Join(gone, " ") + " with it"
	}
	if len(left) > 0 {
		a.notice = sWarn.Render(text + ", not gone yet: " + strings.Join(left, " "))
	} else {
		a.flash, a.flashErr, a.flashAt = text, false, time.Now()
	}
	return a.jobsPoll()
}
