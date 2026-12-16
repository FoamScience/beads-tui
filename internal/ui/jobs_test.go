package ui

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/FoamScience/beads-tui/internal/bd"
	"github.com/FoamScience/beads-tui/internal/slurm"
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

// jobFile writes one of the files tspn keeps for a job.
func jobFile(t *testing.T, name, text string) {
	t.Helper()
	dir := slurm.FilesDir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

func stripIDs(v *jobsView) string {
	var ids []string
	for _, r := range v.rows {
		if r.strip > 0 {
			ids = append(ids, r.job.ID)
		}
	}
	return strings.Join(ids, " ")
}

func TestJobsWithRecordedCommand(t *testing.T) {
	long := "trec run --repo r --tier branch --bead t-a.1 \\\n  --junit /o/" + strings.Repeat("deep/", 20) + "o.xml -- bash -c 'make build &&\n\x1b[2J  ./gate.sh \a LASTWORD'"
	fakeSlurm(t, `{"jobs": []}`,
		finished("1", "beta", "FAILED", "dig gate", time.Minute)+
			finished("2", "beta", "FAILED", "TSP_BEAD=t-a.3 ./old.sh\n  --second line", 2*time.Minute)+
			finished("3", "beta", "FAILED", "hud layout", 3*time.Minute)+
			finished("4", "beta", "COMPLETED", "nozzle fit again", 4*time.Minute)+
			finished("5", "beta", "FAILED", "nozzle fit", 5*time.Minute)+
			finished("6", "beta", "COMPLETED", "lint is clean", 6*time.Minute)+
			finished("7", "beta", "FAILED", "make -j 4 lint", 7*time.Minute))
	jobFile(t, "1.bead", "program=gate.sh\n")
	jobFile(t, "1.cmd", long)
	jobFile(t, "3.bead", "program=make hud\n")
	jobFile(t, "3.cmd", "trec run --label fail-first -- make hud")
	for _, id := range []string{"4", "5"} {
		jobFile(t, id+".bead", "program=make fit\n")
		jobFile(t, id+".cmd", "timeout 60 make fit TRY="+id)
	}
	jobFile(t, "6.bead", "program=make lint\n")

	a := jobsApp(t, 200, 50)
	pressKeys(a, '!')
	v := a.views[a.active].(*jobsView)
	if got := stripIDs(v); got != "1 2" {
		t.Errorf("strip shows %q, want 1 and 2: 3 was meant to fail, 5 and 7 passed later", got)
	}
	for id, bead := range map[string]string{"1": "t-a.1", "2": "t-a.3"} {
		if got := a.jobs.byID[id].Link; got != (slurm.Link{Bead: bead, Source: slurm.Guessed}) {
			t.Errorf("job %s: %+v, want a guessed %s", id, got, bead)
		}
	}
	split := func() (list, pane string) {
		t.Helper()
		out := a.render()
		checkSize(t, out, 200, 50)
		if strings.Contains(out, "\x1b[2J") || strings.Contains(out, "\a") {
			t.Error("control characters of the command reach the screen")
		}
		for _, l := range strings.Split(ansi.Strip(out), "\n") {
			left, right, _ := strings.Cut(l, "│ ")
			list, pane = list+left+"\n", pane+right+"\n"
		}
		return list, pane
	}
	list, pane := split()
	if !strings.Contains(list, "dig gate") || strings.Contains(list, "trec run") {
		t.Errorf("the list does not show job 1 by its short name\n%s", list)
	}
	for _, want := range []string{"dig gate", "trec run --repo r", "make build &&", "LASTWORD"} {
		if !strings.Contains(pane, want) {
			t.Errorf("no %q in the pane\n%s", want, pane)
		}
	}
	pressKeys(a, 'j')
	list, pane = split()
	for _, out := range []string{list, pane} {
		if !strings.Contains(out, "TSP_BEAD=t-a.3 ./old.sh --second line") {
			t.Errorf("job 2 without a recorded command does not show its name as the command\n%s", out)
		}
	}

	jobFile(t, "1.cmd", strings.Repeat("word ", 20000))
	a = jobsApp(t, 200, 50)
	pressKeys(a, '!')
	if _, pane = split(); strings.Count(pane, "word") > 200 || !strings.Contains(pane, "output") {
		t.Errorf("a very long command fills the pane\n%s", pane)
	}
}

func TestJobsFailedStripWithBeads(t *testing.T) {
	fakeSlurm(t, `{"jobs": []}`,
		finished("1", "beta", "COMPLETED", "hud again", time.Minute)+
			finished("2", "alpha", "FAILED", "hud", 2*time.Minute)+
			finished("3", "alpha", "FAILED", "hud", 3*time.Minute))
	jobFile(t, "1.bead", "program=make hud\nbead=t-a.1\nsource=explicit\n")
	jobFile(t, "2.bead", "program=make hud\nbead=t-a.1\nsource=workdir\n")
	jobFile(t, "3.bead", "program=make hud\nbead=t-a.3\nsource=session\n")
	a := jobsApp(t, 120, 40)
	pressKeys(a, '!')
	if got := stripIDs(a.views[a.active].(*jobsView)); got != "3" {
		t.Errorf("strip shows %q, want only 3: the bead of 2 passed later, from another lane", got)
	}
}

// A sacct that takes its time holds back neither the queue nor its later reads.
func TestJobsTabWithSlowAccounting(t *testing.T) {
	calls := fakeSlurm(t, jobsQueue, "")
	gate := filepath.Join(t.TempDir(), "gate")
	if err := syscall.Mkfifo(gate, 0o600); err != nil {
		t.Skip(err)
	}
	script := "#!/bin/sh\necho sacct >> " + filepath.Join(os.Getenv("PATH"), "calls") + "\nIFS= read -r l < " + gate + "\nprintf '%s\\n' \"$l\"\n"
	if err := os.WriteFile(filepath.Join(os.Getenv("PATH"), "sacct"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	a := jobsApp(t, 100, 30)
	msgs := make(chan tea.Msg, 16)
	var start func(tea.Cmd)
	start = func(c tea.Cmd) {
		if c == nil {
			return
		}
		go func() {
			switch m := c().(type) {
			case tea.BatchMsg:
				for _, c := range m {
					start(c)
				}
			default:
				msgs <- m
			}
		}()
	}
	await := func(what string, want func(jobsMsg) bool) {
		t.Helper()
		for end := time.After(5 * time.Second); ; {
			select {
			case m := <-msgs:
				a.Update(m)
				if j, ok := m.(jobsMsg); ok && want(j) {
					return
				}
			case <-end:
				t.Fatalf("no answer of the %s", what)
			}
		}
	}
	_, cmd := a.Update(tea.KeyPressMsg{Code: '!', Text: "!"})
	start(cmd)
	await("queue", func(m jobsMsg) bool { return m.queued })
	if out := ansi.Strip(a.render()); !strings.Contains(out, "solve") || strings.Contains(out, "unavailable") {
		t.Errorf("the queue does not show while sacct runs\n%s", out)
	}
	a.jobs.queueAsked, a.jobs.historyAsked = time.Time{}, time.Time{}
	start(a.jobsPoll())
	await("queue's second read", func(m jobsMsg) bool { return m.queued })
	if n := calls("sacct"); n != 1 {
		t.Errorf("%d sacct runs at once, want 1", n)
	}
	if err := os.WriteFile(gate, []byte(finished("5", "alpha", "FAILED", "late gate", time.Minute)), 0); err != nil {
		t.Fatal(err)
	}
	await("accounting", func(m jobsMsg) bool { return m.recorded })
	if out := ansi.Strip(a.render()); !strings.Contains(out, "late gate") {
		t.Errorf("no finished job once sacct answered\n%s", out)
	}
}

func TestJobsTabWhenOneReadFails(t *testing.T) {
	fakeSlurm(t, jobsQueue, "")
	a := jobsApp(t, 120, 30)
	pressKeys(a, '!')
	for _, name := range []string{"sacct", "nvidia-smi"} {
		script := "#!/bin/sh\necho " + name + " is down >&2\nexit 9\n"
		if err := os.WriteFile(filepath.Join(os.Getenv("PATH"), name), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	fresh := jobsApp(t, 120, 30)
	pressKeys(fresh, '!')
	a.jobs.historyAsked, a.jobs.cardsAsked = time.Time{}, time.Time{}
	run(a, a.jobsPoll())
	for _, c := range []struct {
		a    *App
		want []string
	}{
		{fresh, []string{"solve", "finished jobs unavailable: sacct is down", "GPU unavailable: nvidia-smi is down"}},
		{a, []string{"solve", "finished jobs not updated since", "GPU not updated since", "37%"}},
	} {
		out := ansi.Strip(c.a.render())
		for _, want := range c.want {
			if !strings.Contains(out, want) {
				t.Errorf("no %q in\n%s", want, out)
			}
		}
	}
	if err := os.Remove(filepath.Join(os.Getenv("PATH"), "nvidia-smi")); err != nil {
		t.Fatal(err)
	}
	none := jobsApp(t, 120, 30)
	pressKeys(none, '!')
	if out := ansi.Strip(none.render()); strings.Contains(out, "GPU") {
		t.Errorf("a machine without nvidia-smi reports on its GPU\n%s", out)
	}
}
