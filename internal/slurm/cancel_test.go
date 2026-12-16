package slurm

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDependents(t *testing.T) {
	waits := func(id, dependency string) *Job {
		return &Job{ID: id, State: Waiting, Deps: parseDeps(dependency), NeedsOK: parseNeedsOK(dependency)}
	}
	for _, c := range []struct {
		name                       string
		jobs                       []*Job
		dropped, starting, waiting string
	}{
		{"none", []*Job{waits("11", "afterok:9(unfulfilled)")}, "", "", ""},
		{"direct and indirect, whatever the listing order",
			[]*Job{waits("13", "afterok:12(unfulfilled)"), waits("12", "afterok:11(unfulfilled)"), waits("11", "afterok:10(unfulfilled)")}, "11 12 13", "", ""},
		{"a job that only needs an end starts, those behind it keep waiting",
			[]*Job{waits("11", "afterany:10(unfulfilled)"), waits("12", "afterok:11(unfulfilled)")}, "", "11", "12"},
		{"one need among several is enough",
			[]*Job{waits("11", "afterany:10(unfulfilled),afterok:10(unfulfilled)"), waits("12", "afterok:8(unfulfilled),afterok:11(unfulfilled)")}, "11 12", "", ""},
		{"a need already met does not count", []*Job{waits("11", "afterok:10(fulfilled),afterok:9(unfulfilled)")}, "", "", ""},
		{"jobs waiting on each other", []*Job{waits("10", "afterok:11(unfulfilled)"), waits("11", "afterok:10(unfulfilled)")}, "11", "", ""},
		{"a failure or a start is met by the cancel, also that of a dropped job",
			[]*Job{waits("11", "afternotok:10(unfulfilled)"), waits("12", "after:10(unfulfilled)"), waits("13", "afterok:10(unfulfilled)"),
				waits("14", "afterany:13(unfulfilled)"), waits("15", "afterany:10(unfulfilled),afterany:9(unfulfilled)")}, "13", "11 12 14", "15"},
		{"a job that ended is no dependent, with or without an end time",
			[]*Job{{ID: "11", State: Ended, End: t0.Add(time.Minute), NeedsOK: []string{"10"}}, {ID: "12", State: Cancelled, NeedsOK: []string{"10"}, Deps: []string{"10"}}}, "", "", ""},
	} {
		list := func(jobs []*Job) string {
			var out []string
			for _, j := range jobs {
				out = append(out, j.ID)
			}
			return strings.Join(out, " ")
		}
		dropped, starting, waiting := Dependents(c.jobs, "10")
		if list(dropped) != c.dropped || list(starting) != c.starting || list(waiting) != c.waiting {
			t.Errorf("%s: dropped %q, starting %q, waiting %q, want %q, %q and %q", c.name, list(dropped), list(starting), list(waiting), c.dropped, c.starting, c.waiting)
		}
	}
}

func TestCancelWithoutAnAnswer(t *testing.T) {
	defer func(d time.Duration) { cancelTimeout = d }(cancelTimeout)
	cancelTimeout = 100 * time.Millisecond
	const listed = `{"jobs": [{"job_id": 11, "job_state": ["%s"], "submit_time": {"set": true, "number": 1797400000}}]}`
	for _, c := range []struct{ name, after, want string }{
		{"it went through", "echo '" + strings.Replace(listed, "%s", "CANCELLED", 1) + "'", ""},
		{"the job runs on", "echo '" + strings.Replace(listed, "%s", "RUNNING", 1) + "'", "job 11 is still running, its cancel is not confirmed: scancel: no answer"},
		{"no state either", "echo down >&2; exit 1", "unknown whether job 11 was cancelled: scancel: no answer"},
	} {
		dir := t.TempDir()
		for name, script := range map[string]string{
			"scancel": "exec /bin/sleep 5",
			"squeue":  "case \"$*\" in\n*\"-j \"*) " + c.after + " ;;\n*) echo '" + strings.Replace(listed, "%s", "RUNNING", 1) + "' ;;\nesac",
		} {
			if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+script+"\n"), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		t.Setenv("PATH", dir)
		_, err := Cancel(Job{ID: "11", Submit: t0}, nil)
		if got := fmt.Sprint(err); c.want == "" && err != nil || !strings.HasPrefix(got, c.want) {
			t.Errorf("%s: %v, want %q", c.name, err, c.want)
		}
	}
}
