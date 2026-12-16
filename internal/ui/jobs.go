package ui

import (
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/FoamScience/beads-tui/internal/slurm"
)

const (
	queueEvery    = 3 * time.Second  // squeue, while the Jobs tab is open or a session waits on a job
	historyEvery  = 30 * time.Second // sacct, while the Jobs tab is open
	jobsHiddenGap = 3 * time.Minute  // both, otherwise
)

// jobStore holds the Slurm jobs every view reads; nil on machines without a queue.
type jobStore struct {
	board    slurm.Board
	all      []*slurm.Job
	byID     map[string]*slurm.Job
	failures []slurm.Failure
	cards    []slurm.Card

	queueErr, historyErr     error
	queueAsked, historyAsked time.Time
	historyAt                time.Time // when accounting last answered; zero before the first
	cardsAsked               time.Time

	queueBusy, historyBusy, cardsBusy bool // a read is running

	beads     map[string]beadRuns  // finished runs per bead opened so far, beyond the tab's window
	beadAsked map[string]time.Time // when each bead's accounting was last asked for, since the last r
	beadBusy  bool
	pinned    *slurm.Job // opened from a bead's detail; stays listed in the tab whatever its age
	ver       int        // bumped when a read lands, so the detail pane redraws
}

// jobsMsg is the answer of one read: the queue, the finished jobs or the cards.
type jobsMsg struct {
	at                time.Time // when squeue was asked
	queued, recorded  bool      // which read it answers; neither for the cards
	queue, history    []slurm.Job
	queueErr, histErr error
	cards             []slurm.Card
	withCards         bool
}

// jobsPoll reads the parts of the Slurm state that are due, each in a command of its own so that a
// slow one holds back no other, and none while its last read still runs.
func (a *App) jobsPoll() tea.Cmd {
	s := a.jobs
	if s == nil {
		return nil
	}
	qEvery, hEvery := jobsHiddenGap, jobsHiddenGap
	open := a.views[a.active].Name() == "Jobs"
	if open || a.showsLiveJob() {
		qEvery, hEvery = queueEvery, historyEvery
	} else if a.awaitsJobs() {
		qEvery = queueEvery
	}
	now, dir := time.Now(), slurm.FilesDir()
	before := s.readings()
	var cmds []tea.Cmd
	if !s.historyBusy && now.Sub(s.historyAsked) >= hEvery {
		s.historyBusy, s.historyAsked = true, now
		cmds = append(cmds, func() tea.Msg {
			m := jobsMsg{recorded: true}
			m.history, m.histErr = slurm.History()
			slurm.ReadLinks(dir, m.history)
			slurm.ReadUsage(dir, m.history, nil)
			return m
		})
	}
	if !s.queueBusy && now.Sub(s.queueAsked) >= qEvery {
		s.queueBusy, s.queueAsked = true, now
		cmds = append(cmds, func() tea.Msg {
			m := jobsMsg{queued: true, at: time.Now()}
			m.queue, m.queueErr = slurm.Queue()
			slurm.ReadLinks(dir, m.queue)
			if open {
				slurm.ReadUsage(dir, m.queue, before)
			}
			return m
		})
	}
	if open && !s.cardsBusy && now.Sub(s.cardsAsked) >= queueEvery {
		s.cardsBusy, s.cardsAsked = true, now
		cmds = append(cmds, func() tea.Msg { return jobsMsg{withCards: true, cards: slurm.Cards()} })
	}
	if len(cmds) > 0 {
		cmds = append(cmds, a.jobFiles())
	}
	return tea.Batch(cmds...)
}

// awaitsJobs tells whether a live session waits on a Slurm job it queued.
func (a *App) awaitsJobs() bool {
	for _, p := range a.pulses {
		if len(p.jobs) > 0 {
			return true
		}
	}
	return false
}

func (a *App) jobsRead(m jobsMsg) tea.Cmd {
	s := a.jobs
	s.ver++
	if m.recorded {
		s.keepFinished()
	}
	if m.queued {
		s.queueBusy = false
		if s.queueErr = m.queueErr; m.queueErr == nil {
			s.board.SetQueue(m.queue, m.at)
		}
	}
	if m.recorded {
		s.historyBusy = false
		if s.historyErr = m.histErr; m.histErr == nil {
			s.board.SetHistory(m.history)
			s.historyAt = time.Now()
		}
	}
	if m.withCards {
		s.cardsBusy, s.cards = false, m.cards
		return nil
	}
	a.views[a.viewIndex("Jobs")].Rebuild(a)
	return nil
}

// link refreshes the job list and ties jobs without a recorded link to the beads of the snapshot.
func (s *jobStore) link(a *App) {
	s.all = s.board.Jobs()
	slurm.Guess(s.all, a.prefix, func(id string) bool { return a.snap.Find(id) != nil })
	s.byID = make(map[string]*slurm.Job, len(s.all))
	for _, j := range s.all {
		s.byID[j.ID] = j
	}
	s.failures = slurm.Failures(s.all)
	if p := s.pinned; p != nil && s.byID[p.ID] == nil {
		s.all = append(s.all, p)
		s.byID[p.ID] = p
	}
}

// newFailure tells whether a job failed since the Jobs tab last showed its failures.
func (a *App) newFailure() bool {
	fs := a.jobs.failures
	return len(fs) > 0 && fs[0].Job.End.After(a.state.JobsSeen)
}

func (a *App) seeFailures() tea.Cmd {
	if !a.newFailure() {
		return nil
	}
	a.state.JobsSeen = a.jobs.failures[0].Job.End
	return saveState(a)
}
