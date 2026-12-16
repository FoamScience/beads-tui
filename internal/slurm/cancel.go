package slurm

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
)

var (
	cancelTimeout = 10 * time.Second
	dropWait      = 2 * time.Second // how long Cancel waits for Slurm to drop the dependents
)

// parseNeedsOK lists the jobs of a squeue dependency that must succeed, not just end, for the job to run.
func parseNeedsOK(s string) []string {
	var out []string
	for dep := range strings.SplitSeq(s, ",") {
		if strings.HasPrefix(dep, "afterok:") || strings.HasPrefix(dep, "aftercorr:") {
			out = append(out, parseDeps(dep)...)
		}
	}
	return out
}

// Queued tells whether the job is still in the queue, waiting or running.
func (j *Job) Queued() bool { return j.State.Live() && j.End.IsZero() }

// Dependents lists the queued jobs that wait on a job, directly or through others, by what cancelling it
// does to them: Slurm drops those that need a success, those that wait for nothing else then start, and
// the rest keep waiting.
func Dependents(jobs []*Job, id string) (dropped, starting, waiting []*Job) {
	closure := func(deps func(*Job) []string) map[string]bool {
		hit := map[string]bool{id: true}
		for n := 0; n < len(hit); {
			n = len(hit)
			for _, j := range jobs {
				if j.Queued() && slices.ContainsFunc(deps(j), func(d string) bool { return hit[d] }) {
					hit[j.ID] = true
				}
			}
		}
		return hit
	}
	gone := closure(func(j *Job) []string { return j.NeedsOK })
	behind := closure(func(j *Job) []string { return j.Deps })
	for _, j := range jobs {
		switch {
		case j.ID == id:
		case gone[j.ID]:
			dropped = append(dropped, j)
		case !behind[j.ID]:
		case slices.ContainsFunc(j.Deps, func(d string) bool { return !gone[d] }):
			waiting = append(waiting, j)
		default:
			starting = append(starting, j)
		}
	}
	for _, l := range [][]*Job{dropped, starting, waiting} {
		slices.SortFunc(l, func(a, b *Job) int { return compareIDs(a.ID, b.ID) })
	}
	return dropped, starting, waiting
}

// Cancel cancels one job and returns an error unless Slurm then lists it as cancelled, else the state of
// each dependent it should drop. It first reads the queue again and cancels nothing when the id no longer
// names the same submission, or when jobs other than the given dependents would now go with it.
func Cancel(j Job, dependents []string) (map[string]string, error) {
	queue, err := Queue()
	if err != nil {
		return nil, fmt.Errorf("nothing cancelled, the queue cannot be checked: %w", err)
	}
	jobs := make([]*Job, len(queue))
	for i := range queue {
		jobs[i] = &queue[i]
	}
	at := slices.IndexFunc(jobs, func(q *Job) bool { return q.ID == j.ID })
	if at < 0 {
		return nil, fmt.Errorf("nothing cancelled: job %s has left the queue", j.ID)
	}
	if j.Submit.IsZero() || !jobs[at].Submit.Equal(j.Submit) {
		return nil, fmt.Errorf("nothing cancelled: job %s is not the job you confirmed (requeued, or its id reused)", j.ID)
	}
	if !jobs[at].Queued() {
		return nil, fmt.Errorf("nothing cancelled: job %s has already ended", j.ID)
	}
	dropped, _, _ := Dependents(jobs, j.ID)
	for _, d := range dropped {
		if !slices.Contains(dependents, d.ID) {
			return nil, fmt.Errorf("nothing cancelled: job %s would now also take job %s with it", j.ID, d.ID)
		}
	}

	// neither a failure nor exit code 0 of scancel proves what became of the job
	_, cancelErr := output(cancelTimeout, nil, "scancel", j.ID)
	ids := append([]string{j.ID}, dependents...)
	after, err := states(ids)
	st, word := parseState(after[j.ID])
	switch {
	case after[j.ID] == "":
		return nil, fmt.Errorf("unknown whether job %s was cancelled: %w", j.ID, firstErr(cancelErr, err, errors.New("squeue does not list it")))
	case st == Cancelled:
	case !st.Live():
		return nil, fmt.Errorf("job %s was not cancelled, it had already ended: %s", j.ID, word)
	case cancelErr != nil:
		return nil, fmt.Errorf("job %s is still %s, its cancel is not confirmed: %w", j.ID, word, cancelErr)
	default:
		return nil, fmt.Errorf("job %s is still %s, although scancel reported no error", j.ID, word)
	}

	pending := func(id string) bool { return after[id] != "CANCELLED" }
	for end := time.Now().Add(dropWait); slices.ContainsFunc(dependents, pending) && time.Now().Before(end); {
		time.Sleep(200 * time.Millisecond)
		if now, err := states(ids); err == nil {
			after = now
		}
	}
	left := map[string]string{}
	for _, id := range dependents {
		left[id] = "state unknown"
		if after[id] != "" {
			_, left[id] = parseState(after[id])
		}
	}
	return left, nil
}

func firstErr(errs ...error) error {
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}

// states reads the Slurm state of the given jobs, also of those that ended.
func states(ids []string) (map[string]string, error) {
	out, err := output(queueTimeout, nil, "squeue", "--json", "-t", "all", "-j", strings.Join(ids, ","))
	if err != nil {
		return nil, err
	}
	var doc struct {
		Jobs []struct {
			ID    int64    `json:"job_id"`
			State []string `json:"job_state"`
		} `json:"jobs"`
	}
	if err := json.Unmarshal(out, &doc); err != nil {
		return nil, fmt.Errorf("squeue --json: %w", err)
	}
	m := map[string]string{}
	for _, j := range doc.Jobs {
		if len(j.State) > 0 {
			st := j.State[0]
			if slices.Contains(j.State, "CANCELLED") { // next to a flag such as COMPLETING
				st = "CANCELLED"
			}
			m[strconv.FormatInt(j.ID, 10)] = st
		}
	}
	return m, nil
}
