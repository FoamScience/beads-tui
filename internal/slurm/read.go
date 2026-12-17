package slurm

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

// HistoryWindow is how far back History reads.
const HistoryWindow = 24 * time.Hour

const (
	queueTimeout   = 3 * time.Second
	historyTimeout = 10 * time.Second
	gpuTimeout     = 3 * time.Second
)

// Available tells whether this machine has a Slurm queue to read.
func Available() bool {
	_, err := exec.LookPath("squeue")
	return err == nil
}

func output(timeout time.Duration, env []string, name string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	c := exec.CommandContext(ctx, name, args...)
	c.Env = append(os.Environ(), env...)
	out, err := c.Output()
	if err == nil {
		return out, nil
	}
	if ctx.Err() != nil {
		return nil, fmt.Errorf("%s: no answer in %s", name, timeout)
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) && len(ee.Stderr) > 0 {
		line, _, _ := strings.Cut(strings.TrimSpace(string(ee.Stderr)), "\n")
		return nil, errors.New(line)
	}
	return nil, fmt.Errorf("%s: %w", name, err)
}

// Queue lists every job squeue shows, with one squeue call.
func Queue() ([]Job, error) {
	out, err := output(queueTimeout, nil, "squeue", "--json")
	if err != nil {
		return nil, err
	}
	return parseQueue(out)
}

// num is how Slurm's JSON writes a number that may be unset.
type num struct {
	Set    bool  `json:"set"`
	Number int64 `json:"number"`
}

func (n num) time() time.Time {
	if !n.Set || n.Number == 0 {
		return time.Time{}
	}
	return time.Unix(n.Number, 0)
}

func parseQueue(b []byte) ([]Job, error) {
	var doc struct {
		Jobs []struct {
			ID         int64    `json:"job_id"`
			ArrayID    num      `json:"array_job_id"`
			ArrayTask  num      `json:"array_task_id"`
			ArrayTasks string   `json:"array_task_string"`
			Name       string   `json:"name"`
			Account    string   `json:"account"`
			WorkDir    string   `json:"current_working_directory"`
			Node       string   `json:"batch_host"`
			State      []string `json:"job_state"`
			Reason     string   `json:"state_reason"`
			Priority   num      `json:"priority"`
			CPUs       num      `json:"cpus"`
			TRES       string   `json:"tres_req_str"`
			Submit     num      `json:"submit_time"`
			Eligible   num      `json:"eligible_time"`
			Start      num      `json:"start_time"`
			Restarts   int      `json:"restart_cnt"`
			Dependency string   `json:"dependency"`
		} `json:"jobs"`
	}
	if err := json.Unmarshal(b, &doc); err != nil {
		return nil, fmt.Errorf("squeue --json: %w", err)
	}
	jobs := make([]Job, 0, len(doc.Jobs))
	for _, r := range doc.Jobs {
		j := Job{ID: strconv.FormatInt(r.ID, 10), Name: r.Name, Lane: r.Account, WorkDir: r.WorkDir, Node: r.Node, Reason: r.Reason,
			Priority: r.Priority.Number, Cores: int(r.CPUs.Number), GPU: gpuOf(r.TRES), Submit: r.Submit.time(),
			Eligible: r.Eligible.time(), Restarts: r.Restarts, Deps: parseDeps(r.Dependency), NeedsOK: parseNeedsOK(r.Dependency)}
		switch {
		case r.ArrayTasks != "":
			j.ID = fmt.Sprintf("%d_[%s]", r.ArrayID.Number, r.ArrayTasks)
		case r.ArrayID.Number != 0 && r.ArrayTask.Set:
			j.ID = fmt.Sprintf("%d_%d", r.ArrayID.Number, r.ArrayTask.Number)
		}
		// a job may carry flags next to its state, such as COMPLETED with COMPLETING
		state := "RUNNING"
		if len(r.State) > 0 {
			state = r.State[0]
		}
		if slices.Contains(r.State, "COMPLETING") {
			state = "COMPLETING"
		}
		j.State, j.Word = parseState(state)
		switch {
		case j.State != Pending:
			j.Start = r.Start.time() // for a pending job this is only Slurm's estimate
		case len(j.Deps) > 0 || strings.HasPrefix(r.Reason, "Dependency"):
			j.State, j.Word, j.Eligible = Waiting, "waiting", time.Time{}
		case r.Restarts > 0:
			j.State, j.Word = Requeued, "requeued"
		}
		switch r.Reason {
		case "JobHeldUser", "JobHeldAdmin":
			j.Word, j.Eligible = "held", time.Time{}
		case "DependencyNeverSatisfied":
			j.Word = "never runs"
		}
		jobs = append(jobs, j)
	}
	return jobs, nil
}

const fieldSep = "\x1f"

// the name comes last: it is a command line, which may hold anything
var historyFields = []string{"JobID", "Account", "State", "Submit", "Eligible", "Start", "End", "ReqCPUS", "AllocCPUS", "ReqTRES", "ExitCode", "Restarts", "WorkDir", "JobName"}

var restartsField = slices.Index(historyFields, "Restarts")

// noRestarts is set once sacct turned down the Restarts field, which Slurm 23.11 does not have.
var noRestarts atomic.Bool

// History lists the jobs that ended within HistoryWindow, with one sacct call.
func History() ([]Job, error) {
	return sacct("-S", fmt.Sprintf("now-%dhours", int(HistoryWindow.Hours())))
}

func sacct(args ...string) ([]Job, error) {
	restarts := !noRestarts.Load()
	fields := historyFields
	if !restarts {
		fields = slices.Delete(slices.Clone(fields), restartsField, restartsField+1)
	}
	out, err := output(historyTimeout, []string{"SLURM_TIME_FORMAT=%s"}, "sacct", append([]string{"-a", "-X", "-n", "-P",
		"--delimiter=" + fieldSep, "-o", strings.Join(fields, ",")}, args...)...)
	if err != nil {
		if restarts && strings.Contains(err.Error(), `Invalid field requested: "Restarts"`) {
			noRestarts.Store(true)
			return sacct(args...)
		}
		return nil, err
	}
	return parseHistory(string(out), restarts), nil
}

// parseHistory reads sacct's lines of historyFields, which lack Restarts unless restarts is set.
func parseHistory(s string, restarts bool) []Job {
	fields := len(historyFields)
	if !restarts {
		fields--
	}
	epoch := func(s string) time.Time {
		n, err := strconv.ParseInt(s, 10, 64)
		if err != nil || n == 0 {
			return time.Time{} // None, Unknown
		}
		return time.Unix(n, 0)
	}
	var jobs []Job
	kept := false // whether the last record is in jobs
	for line := range strings.Lines(s) {
		// cloned so that keeping a few jobs does not keep the whole output in memory
		f := strings.SplitN(strings.Clone(strings.TrimRight(line, "\n")), fieldSep, fields)
		if len(f) < fields {
			if kept { // the rest of a job name with a line break
				jobs[len(jobs)-1].Name += "\n" + strings.TrimSuffix(line, "\n")
			}
			continue
		}
		kept = false
		if !restarts {
			f = slices.Insert(f, restartsField, "")
		}
		j := Job{ID: f[0], Lane: f[1], Submit: epoch(f[3]), Eligible: epoch(f[4]), Start: epoch(f[5]), End: epoch(f[6]),
			GPU: gpuOf(f[9]), ExitCode: f[10], WorkDir: f[12], Name: f[13]}
		j.State, j.Word = parseState(f[2])
		if j.State.Live() && j.State != Requeued || j.End.IsZero() {
			continue
		}
		req, _ := strconv.Atoi(f[7])
		alloc, _ := strconv.Atoi(f[8])
		j.Cores = cmp.Or(alloc, req)
		j.Restarts, _ = strconv.Atoi(f[11])
		jobs = append(jobs, j)
		kept = true
	}
	return jobs
}

// Card is the load of one whole GPU; memory in MiB.
type Card struct{ Use, Used, Total int }

// Cards reads every GPU of the machine with one nvidia-smi call; none without nvidia-smi.
func Cards() ([]Card, error) {
	out, err := output(gpuTimeout, nil, "nvidia-smi", "--query-gpu=utilization.gpu,memory.used,memory.total", "--format=csv,noheader,nounits")
	if errors.Is(err, exec.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return parseCards(string(out)), nil
}

func parseCards(s string) []Card {
	var out []Card
	for line := range strings.Lines(s) {
		var c Card
		if n, _ := fmt.Sscanf(line, "%d, %d, %d", &c.Use, &c.Used, &c.Total); n == 3 {
			out = append(out, c)
		}
	}
	return out
}
