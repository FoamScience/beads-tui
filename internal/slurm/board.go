package slurm

import "time"

// endedFor is how long a job that left the queue is kept without accounting ever naming it.
const endedFor = 10 * time.Minute

// Board joins the latest queue listing with the latest accounting read, so a job that ends between
// the two stays listed.
type Board struct {
	QueueAt time.Time // when the squeue call behind the queue started; zero before the first
	queue   []Job
	history []Job
	ended   []Job
}

// SetQueue takes a listing read at the given time; jobs it no longer names have ended.
func (b *Board) SetQueue(jobs []Job, at time.Time) {
	listed, done := newest(jobs), newest(b.history)
	var ended []Job
	for _, j := range append(b.ended, b.queue...) {
		if covers(listed, j) || covers(done, j) || (!j.End.IsZero() && at.Sub(j.End) > endedFor) {
			continue
		}
		if j.State != Ended {
			j.State, j.Word, j.End = Ended, "ended", at
			j.Deps = nil
		}
		ended = append(ended, j)
	}
	b.queue, b.ended, b.QueueAt = jobs, ended, at
}

// SetHistory takes the finished jobs accounting lists.
func (b *Board) SetHistory(jobs []Job) {
	b.history = jobs
	done := newest(jobs)
	var ended []Job
	for _, j := range b.ended {
		if !covers(done, j) {
			ended = append(ended, j)
		}
	}
	b.ended = ended
}

// newest maps each job id to the latest submit time it has: ids can restart.
func newest(jobs []Job) map[string]time.Time {
	m := make(map[string]time.Time, len(jobs))
	for _, j := range jobs {
		if at, ok := m[j.ID]; !ok || j.Submit.After(at) {
			m[j.ID] = j.Submit
		}
	}
	return m
}

// covers tells whether the records name this job, or a later one with its id.
func covers(records map[string]time.Time, j Job) bool {
	at, ok := records[j.ID]
	return ok && !at.Before(j.Submit)
}

// Queued holds the ids the last queue listing names.
func (b *Board) Queued() map[string]bool {
	m := make(map[string]bool, len(b.queue))
	for _, j := range b.queue {
		m[j.ID] = true
	}
	return m
}

// Jobs lists every known job id once, with the record submitted last; of the same submission, the
// queue's record counts before accounting's.
func (b *Board) Jobs() []*Job {
	at := map[string]int{}
	var out []*Job
	for _, set := range [][]Job{b.queue, b.ended, b.history} {
		for _, j := range set {
			i, ok := at[j.ID]
			switch {
			case !ok:
				at[j.ID] = len(out)
				out = append(out, &j)
			case j.Submit.After(out[i].Submit):
				out[i] = &j
			}
		}
	}
	return out
}
