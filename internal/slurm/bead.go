package slurm

import (
	"cmp"
	"slices"
	"strings"
	"time"
)

// BeadHistory lists, with one sacct call, every finished run since a time that may belong to a bead:
// those linked to it and those without a link whose directory or command names it, which Guess settles.
// A job that was requeued has one entry per run.
func BeadHistory(id string, since time.Time) ([]*Job, error) {
	if since.Year() < 2000 {
		since = time.Date(2000, 1, 1, 0, 0, 0, 0, time.Local) // sacct reads only today for a start at the epoch
	}
	jobs, err := sacct("-D", "-S", since.Local().Format("2006-01-02T15:04:05"))
	if err != nil {
		return nil, err
	}
	ReadRecords(FilesDir(), jobs)
	var out []*Job
	for _, j := range jobs {
		if j.Link.Bead == id || j.Link == (Link{}) && (strings.Contains(j.WorkDir, id) || strings.Contains(j.CommandLine(), id)) {
			out = append(out, &j)
		}
	}
	return out, nil
}

// Finished tells whether the run is over and accounting named its result.
func (j *Job) Finished() bool { return !j.End.IsZero() && j.State != Ended }

// Merge adds to the recorded runs of a bead the listed jobs they lack. A listed job still shown as live
// is dropped when its result is already recorded.
func Merge(recorded, listed []*Job) []*Job {
	out := slices.Clone(recorded)
	for _, j := range listed {
		if !slices.ContainsFunc(recorded, func(r *Job) bool {
			if r.ID != j.ID {
				return false
			}
			if j.Finished() {
				return r.End.Equal(j.End)
			}
			return r.State != Requeued && !r.End.Before(j.Submit)
		}) {
			out = append(out, j)
		}
	}
	return out
}

// Work sums up the jobs of one bead. Times cover every run, failed, cancelled and requeued ones included.
type Work struct {
	Live                             []*Node
	Done                             []*Job // newest first
	Jobs, Failed, Cancelled, Guessed int
	CoreTime                         time.Duration // run time times allocated cores
	GPUTime                          time.Duration // run time holding a GPU share or the card
}

func Sum(jobs []*Job, now time.Time) Work {
	var w Work
	var live []*Job
	for _, j := range jobs {
		ran := j.RunTime(now)
		w.CoreTime += ran * time.Duration(j.Cores)
		if j.GPU != "" {
			w.GPUTime += ran
		}
		switch {
		case !j.Finished():
			live = append(live, j)
		case j.State == Requeued:
			continue // the job's last run stands for it
		default:
			w.Done = append(w.Done, j)
		}
		w.Jobs++
		switch j.State {
		case Failed:
			w.Failed++
		case Cancelled:
			w.Cancelled++
		}
		if j.Link.Source == Guessed {
			w.Guessed++
		}
	}
	w.Live = nest(live)
	slices.SortStableFunc(w.Done, func(a, b *Job) int { return cmp.Or(b.End.Compare(a.End), compareIDs(b.ID, a.ID)) })
	return w
}
