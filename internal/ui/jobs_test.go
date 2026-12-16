package ui

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/FoamScience/beads-tui/internal/bd"
	"github.com/charmbracelet/x/ansi"
)

// fakeSlurm puts a squeue, sacct and nvidia-smi on PATH that print the given output and log their
// names; it returns a func counting a command's calls.
func fakeSlurm(t *testing.T, queue, history string) func(string) int {
	dir := t.TempDir()
	log := filepath.Join(dir, "calls")
	for name, out := range map[string]string{"squeue": queue, "sacct": history, "nvidia-smi": "37, 2048, 8192\n"} {
		data := filepath.Join(dir, name+".out")
		if err := os.WriteFile(data, []byte(out), 0o644); err != nil {
			t.Fatal(err)
		}
		script := "#!/bin/sh\necho " + name + " >> " + log + "\nwhile IFS= read -r l; do printf '%s\\n' \"$l\"; done < " + data + "\n"
		if err := os.WriteFile(filepath.Join(dir, name), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir)
	t.Setenv("XDG_STATE_HOME", dir)
	return func(name string) int {
		b, _ := os.ReadFile(log)
		return strings.Count(string(b), name+"\n")
	}
}

const jobsQueue = `{"jobs": [
 {"job_id": 11, "name": "solve", "account": "alpha", "current_working_directory": "/scratch/t-a.1/run", "job_state": ["RUNNING"],
  "cpus": {"set": true, "number": 4}, "tres_req_str": "cpu=4,gres/shard=1", "submit_time": {"set": true, "number": 1797400000},
  "eligible_time": {"set": true, "number": 1797400000}, "start_time": {"set": true, "number": 1797400060}},
 {"job_id": 12, "name": "post", "account": "alpha", "current_working_directory": "/scratch/t-a.1/run", "job_state": ["PENDING"],
  "state_reason": "Dependency", "dependency": "afterok:11(unfulfilled)", "cpus": {"set": true, "number": 1}},
 {"job_id": 13, "name": "publish", "account": "beta", "current_working_directory": "/elsewhere", "job_state": ["PENDING"],
  "state_reason": "Dependency", "dependency": "afterok:12(unfulfilled)", "cpus": {"set": true, "number": 1}}
]}
`

func TestJobsTabShowsTheQueue(t *testing.T) {
	calls := fakeSlurm(t, jobsQueue, "")
	a := New(bd.Client{Dir: t.TempDir()})
	a.state, a.host = defaultState(), "u-host"
	a.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	a.Update(snapshotMsg{Load: bd.Load{Issues: fixture(), Full: true}})
	drive(a, tea.KeyPressMsg{Code: '!', Text: "!"})
	if got := a.views[a.active].Name(); got != "Jobs" {
		t.Fatalf("! opened %s, want Jobs", got)
	}
	out := ansi.Strip(a.render())
	for _, want := range []string{"alpha", "beta", "Active child", "unlinked", "solve", "└", "waits for 12 (post)", "37%", "2.0/8.0 GiB"} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in\n%s", want, out)
		}
	}
	for _, name := range []string{"squeue", "sacct"} {
		if n := calls(name); n != 1 {
			t.Errorf("%s ran %d times for 3 jobs, want 1", name, n)
		}
	}
}

// finished is one line of sacct output for a job that ended ago before now.
func finished(id, lane, state, name string, ago time.Duration) string {
	end := time.Now().Add(-ago).Unix()
	at := func(d int64) string { return fmt.Sprint(end - d) }
	return strings.Join([]string{id, lane, state, at(90), at(80), at(60), at(0), "2", "2", "cpu=2", "1:0", "0", "/elsewhere", name}, "\x1f") + "\n"
}

func jobsApp(t *testing.T, w, h int) *App {
	a := New(bd.Client{Dir: t.TempDir()})
	a.state, a.host = defaultState(), "u-host"
	a.Update(tea.WindowSizeMsg{Width: w, Height: h})
	a.Update(snapshotMsg{Load: bd.Load{Issues: fixture(), Full: true}})
	return a
}

func pressKeys(a *App, keys ...rune) {
	for _, k := range keys {
		if k == '\r' {
			drive(a, tea.KeyPressMsg{Code: tea.KeyEnter})
			continue
		}
		drive(a, tea.KeyPressMsg{Code: k, Text: string(k)})
	}
}

func TestJobsTabFoldsAndJumps(t *testing.T) {
	fakeSlurm(t, jobsQueue, finished("5", "alpha", "FAILED", "t-a.1 gate", time.Hour)+finished("6", "alpha", "COMPLETED", "t-a.1 build", 2*time.Hour))
	for _, size := range [][2]int{{60, 15}, {80, 24}, {200, 50}} {
		a := jobsApp(t, size[0], size[1])
		pressKeys(a, '!')
		v := a.views[a.active].(*jobsView)
		if r := v.current(); r.strip != 1 || r.job.ID != "5" {
			t.Fatalf("%v: cursor starts on %+v, want the failed strip", size, r)
		}
		pressKeys(a, '\r') // finds it in the tree, behind its bead's fold
		if r := v.current(); r.strip != 0 || r.job == nil || r.job.ID != "5" {
			t.Errorf("%v: enter on a failed job selected %+v", size, r)
		}
		out := a.render()
		if plain := ansi.Strip(out); !strings.Contains(plain, "1 done, 1 failed") {
			t.Errorf("%v: no fold line in\n%s", size, plain)
		}
		if lines := strings.Split(out, "\n"); len(lines) != size[1] {
			t.Errorf("%v: %d lines", size, len(lines))
		}
		for _, l := range strings.Split(out, "\n") {
			if w := lipgloss.Width(l); w > size[0] {
				t.Errorf("%v: %d wide: %q", size, w, l)
			}
		}
		pressKeys(a, 'G', 'w')
		if r := v.current(); r.job == nil || r.job.ID != "12" {
			t.Errorf("%v: w on job 13 selected %+v, want job 12", size, r)
		}
		pressKeys(a, 'w')
		if r := v.current(); r.job == nil || r.job.ID != "11" {
			t.Errorf("%v: w on job 12 selected %+v, want job 11", size, r)
		}
	}
}

func TestJobsTabLabelAndRates(t *testing.T) {
	calls := fakeSlurm(t, jobsQueue, finished("5", "alpha", "FAILED", "gate", time.Hour))
	a := jobsApp(t, 120, 40)
	check := func(what string, queue, history int) {
		t.Helper()
		run(a, a.jobsPoll())
		if q, h := calls("squeue"), calls("sacct"); q != queue || h != history {
			t.Errorf("%s: %d squeue and %d sacct calls, want %d and %d", what, q, h, queue, history)
		}
	}
	ago := func(d time.Duration) { a.jobs.queueAsked, a.jobs.historyAsked = time.Now().Add(-d), time.Now().Add(-d) }
	check("start", 1, 1)
	if head := ansi.Strip(a.header()); !strings.Contains(head, tabIcons["Jobs"]+"!") || strings.Contains(head, icWorking+"1") || strings.Contains(head, "✗") {
		t.Errorf("the Jobs tab is not just its icon and key: %q", head)
	}
	ago(time.Minute)
	check("hidden, 1 min", 1, 1)
	a.pulses = map[string]pulse{"s": {jobs: map[string]time.Time{"cpu:11": time.Now()}}}
	check("hidden, a session waits on a job", 2, 1)
	a.pulses = nil
	ago(4 * time.Minute)
	check("hidden, 4 min", 3, 2)
	ago(0)
	pressKeys(a, '!')
	ago(4 * time.Second)
	check("open, 4 s", 4, 2)
	ago(31 * time.Second)
	check("open, 31 s", 5, 3)
	a.switchTo(0)
	ago(4 * time.Minute)
	check("hidden again", 6, 4)
}

func TestJobsTabWithoutSlurmAnswers(t *testing.T) {
	fakeSlurm(t, jobsQueue, "")
	screen := func(a *App, want, not []string) {
		t.Helper()
		out := ansi.Strip(a.render())
		for _, s := range want {
			if !strings.Contains(out, s) {
				t.Errorf("no %q in\n%s", s, out)
			}
		}
		for _, s := range not {
			if strings.Contains(out, s) {
				t.Errorf("%q in\n%s", s, out)
			}
		}
	}
	loaded := jobsApp(t, 80, 24)
	pressKeys(loaded, '!')
	for _, name := range []string{"squeue", "sacct"} {
		script := "#!/bin/sh\necho " + name + " cannot reach its daemon >&2\nexit 1\n"
		if err := os.WriteFile(filepath.Join(os.Getenv("PATH"), name), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	a := jobsApp(t, 80, 24)
	pressKeys(a, '!')
	screen(a, []string{"queue unavailable: squeue cannot", "finished jobs unavailable: sacct cannot", "the queue is unavailable"},
		[]string{"0 running", "no jobs in the last"})

	loaded.jobs.queueAsked, loaded.jobs.historyAsked = time.Time{}, time.Time{}
	run(loaded, loaded.jobsPoll())
	since := " not updated since " + loaded.jobs.board.QueueAt.Format(time.TimeOnly)
	screen(loaded, []string{"queue" + since, "finished jobs not updated since", "solve"}, []string{"unavailable"})
}

func TestJobsFailedStrip(t *testing.T) {
	history := finished("1", "beta", "FAILED", "trec run --tier branch --label fail-first -- make check", time.Minute)
	fakeSlurm(t, `{"jobs": []}`, history)
	quiet := jobsApp(t, 100, 40)
	run(quiet, quiet.jobsPoll())
	if n := len(quiet.jobs.failures); n != 0 {
		t.Errorf("a check meant to fail is listed among %d failures", n)
	}

	for i := range 7 {
		history += finished(fmt.Sprint(10+i), "beta", "FAILED", fmt.Sprintf("./step%d.sh", i), time.Duration(i+2)*time.Minute)
	}
	fakeSlurm(t, `{"jobs": []}`, history)
	a := jobsApp(t, 100, 40)
	pressKeys(a, '!')
	v := a.views[a.active].(*jobsView)
	strip := func() (ids []string) {
		for _, r := range v.rows {
			if r.strip > 0 {
				ids = append(ids, r.job.ID)
			}
		}
		return ids
	}
	if got := strings.Join(strip(), " "); got != "10 11 12 13 14" {
		t.Errorf("strip shows %s, want the 5 newest", got)
	}
	out := ansi.Strip(a.render())
	for _, want := range []string{"+2 more", "0 done, 7 failed, 1 failed as expected"} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in\n%s", want, out)
		}
	}
	for range failuresShown {
		pressKeys(a, 'j')
	}
	pressKeys(a, '\r')
	if n := len(strip()); n != 7 {
		t.Errorf("unfolded strip shows %d failures, want 7", n)
	}
	v.reveal(a, "1")
	if out := ansi.Strip(a.render()); !strings.Contains(out, "expected 1m") {
		t.Errorf("the check meant to fail is not marked in the tree\n%s", out)
	}
}
