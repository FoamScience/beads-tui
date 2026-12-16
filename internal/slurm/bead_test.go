package slurm

import (
	"testing"
	"time"
)

func TestBeadDetailJobsSum(t *testing.T) {
	const h = time.Hour
	run := func(id string, st State, cores int, gpu string, from, to time.Duration) *Job {
		return &Job{ID: id, State: st, Cores: cores, GPU: gpu, Submit: t0, Start: t0.Add(from), End: t0.Add(to)}
	}
	unstarted := &Job{ID: "4", State: Cancelled, Cores: 8, Submit: t0, End: t0.Add(2 * h)}
	running := &Job{ID: "5", State: Running, Cores: 2, GPU: "card", Submit: t0, Start: t0.Add(9 * h)}
	recorded := []*Job{run("1", Completed, 2, "", 0, h), run("2", Failed, 4, "shard", 0, 3*h), unstarted,
		run("5", Requeued, 2, "card", 0, 4*h), run("6", Completed, 1, "", 0, h)}
	listed := []*Job{
		run("1", Completed, 2, "", 0, h), // also recorded
		running,
		{ID: "6", State: Running, Cores: 1, Submit: t0, Start: t0}, // the queue listing is older than its result
		run("7", Cancelled, 1, "", 0, 5*h),
	}
	w := Sum(Merge(recorded, listed), t0.Add(10*h))
	if w.Jobs != 6 || w.Failed != 1 || w.Cancelled != 2 {
		t.Errorf("%d jobs, %d failed, %d cancelled, want 6, 1 and 2", w.Jobs, w.Failed, w.Cancelled)
	}
	if want := (2 + 12 + 0 + 8 + 1 + 2 + 5) * h; w.CoreTime != want {
		t.Errorf("core time %v, want %v", w.CoreTime, want)
	}
	if want := (3 + 4 + 1) * h; w.GPUTime != want {
		t.Errorf("GPU time %v, want %v", w.GPUTime, want)
	}
	if len(w.Live) != 1 || w.Live[0].Job != running {
		t.Errorf("live jobs %+v, want only 5", w.Live)
	}
	var ids string
	for _, j := range w.Done {
		ids += j.ID + " "
	}
	if ids != "7 2 4 6 1 " {
		t.Errorf("finished, newest first: %s, want 7 2 4 6 1", ids)
	}
}
