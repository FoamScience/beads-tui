// Package slurm reads the jobs of the local Slurm queue, ties each to the bead it runs for and
// arranges them by lane, bead and dependency. Only Cancel changes a job.
package slurm

import (
	"cmp"
	"regexp"
	"strings"
	"time"
)

type State int

const (
	Running State = iota
	Pending
	Waiting // pending on another job
	Requeued
	Ended // left the queue, result not in accounting yet
	Completed
	Failed // failed, timed out, out of memory or lost its node
	Cancelled
)

// Live tells whether squeue still lists the job, or did until accounting catches up.
func (s State) Live() bool { return s <= Ended }

// words names the Slurm states whose own name is not what a reader wants to see.
var words = map[string]string{
	"OUT_OF_MEMORY": "out of mem",
	"NODE_FAIL":     "node fail",
	"BOOT_FAIL":     "boot fail",
}

// parseState reads a Slurm state name, such as squeue's RUNNING or sacct's "CANCELLED by 1000".
func parseState(s string) (State, string) {
	s, _, _ = strings.Cut(s, " ")
	word := words[s]
	if word == "" {
		word = strings.ToLower(strings.ReplaceAll(s, "_", " "))
	}
	switch s {
	case "PENDING":
		return Pending, word
	case "COMPLETED":
		return Completed, word
	case "CANCELLED":
		return Cancelled, word
	case "REQUEUED", "REQUEUE_HOLD", "REQUEUE_FED", "SPECIAL_EXIT", "PREEMPTED":
		return Requeued, word
	case "FAILED", "TIMEOUT", "OUT_OF_MEMORY", "NODE_FAIL", "BOOT_FAIL", "DEADLINE":
		return Failed, word
	}
	return Running, word // running, completing, configuring, suspended, stopped, …
}

// Job is one Slurm job, from the queue or from accounting.
type Job struct {
	ID       string
	Name     string // a short name, or the command line on jobs without a recorded command
	Command  string // the full command on one line; "" when tspn recorded none
	Program  string // what past runs of the command are matched by; "" when tspn recorded none
	Lane     string // Slurm account
	WorkDir  string
	Node     string // where it runs; "" while pending and from accounting
	State    State
	Word     string // the state in words, e.g. "timeout"
	Reason   string // why it is pending
	Priority int64
	Cores    int
	GPU      string // "", "shard" or "card"
	Submit   time.Time
	Eligible time.Time // when it could first have started; zero while it waits on another job
	Start    time.Time
	End      time.Time
	Restarts int
	ExitCode string
	Deps     []string // ids of the jobs it still waits on
	NeedsOK  []string // those of them that must succeed
	Link     Link
	Usage    Usage
}

// CommandLine is the recorded command, else the job name, which held it before tspn recorded commands.
func (j *Job) CommandLine() string { return cmp.Or(j.Command, j.Name) }

// RunTime is how long the job has run, or ran; zero when it never started.
func (j *Job) RunTime(now time.Time) time.Duration {
	if j.Start.IsZero() {
		return 0
	}
	if !j.End.IsZero() {
		now = j.End
	}
	return max(now.Sub(j.Start), 0)
}

// QueueTime is how long the job waited for resources, counted from when it could have started.
func (j *Job) QueueTime(now time.Time) time.Duration {
	if j.Eligible.IsZero() {
		return 0
	}
	if !j.Start.IsZero() {
		now = j.Start
	} else if !j.End.IsZero() {
		now = j.End
	}
	return max(now.Sub(j.Eligible), 0)
}

var reDep = regexp.MustCompile(`(\d+(?:_\d+)?)(?:_\*)?(?:\+\d+)?\((\w+)\)`)

// parseDeps lists the jobs a squeue dependency such as "afterok:12(unfulfilled),afterany:13(failed)" names.
func parseDeps(s string) []string {
	var out []string
	for _, m := range reDep.FindAllStringSubmatch(s, -1) {
		if m[2] != "fulfilled" {
			out = append(out, m[1])
		}
	}
	return out
}

// gpuOf reads the GPU share from a TRES string such as "cpu=2,gres/shard=1".
func gpuOf(tres string) string {
	switch {
	case strings.Contains(tres, "gres/gpu"):
		return "card"
	case strings.Contains(tres, "gres/shard"):
		return "shard"
	}
	return ""
}
