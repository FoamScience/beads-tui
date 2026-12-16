package ui

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

// ran is one line of sacct output for a run that took run and ended ago before now; a zero run never started.
func ran(id, state, dir, tres string, cores int, run, ago time.Duration) string {
	end := time.Now().Add(-ago)
	start, alloc := fmt.Sprint(end.Add(-run).Unix()), cores
	if run == 0 {
		start, alloc = "None", 0
	}
	submit := fmt.Sprint(end.Add(-run - time.Minute).Unix())
	return strings.Join([]string{id, "alpha", state, submit, submit, start, fmt.Sprint(end.Unix()), fmt.Sprint(cores), fmt.Sprint(alloc),
		tres, "0:0", "0", dir, "name" + id}, "\x1f") + "\n"
}

// fakeAccounting makes sacct answer the tab's read with recent and a bead's read (-D) with all; it
// returns the number of bead reads so far.
func fakeAccounting(t *testing.T, recent, all string) func() int {
	dir := os.Getenv("PATH")
	for name, s := range map[string]string{"recent": recent, "all": all} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	script := `#!/bin/sh
f=recent
case " $* " in *" -D "*) f=all; echo bead >> ` + dir + `/beadcalls ;; esac
while IFS= read -r l; do printf '%s\n' "$l"; done < ` + dir + `/$f
`
	if err := os.WriteFile(filepath.Join(dir, "sacct"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return func() int {
		b, _ := os.ReadFile(filepath.Join(dir, "beadcalls"))
		return strings.Count(string(b), "\n")
	}
}

func TestBeadDetailJobs(t *testing.T) {
	now := time.Now().Unix()
	fakeSlurm(t, fmt.Sprintf(`{"jobs": [
 {"job_id": 21, "name": "solve", "account": "alpha", "current_working_directory": "/s/t-a.1/run", "job_state": ["RUNNING"],
  "cpus": {"set": true, "number": 4}, "tres_req_str": "cpu=4,gres/shard=1", "submit_time": {"set": true, "number": %d}, "start_time": {"set": true, "number": %d}},
 {"job_id": 22, "name": "post", "account": "alpha", "current_working_directory": "/s/t-a.1/run", "job_state": ["PENDING"],
  "dependency": "afterok:21(unfulfilled)", "cpus": {"set": true, "number": 1}, "submit_time": {"set": true, "number": %d}}]}
`, now-1800, now-1800, now-1800), "")
	const dir = "/s/t-a.1/run"
	recent := ran("6", "COMPLETED", dir, "cpu=2,gres/gpu=1", 2, time.Hour, 2*time.Hour) + ran("7", "COMPLETED", dir, "cpu=1", 1, time.Hour, time.Hour)
	reads := fakeAccounting(t, recent, ran("1", "COMPLETED", dir, "cpu=2", 2, time.Hour, 80*time.Hour)+
		ran("2", "FAILED", dir, "cpu=4,gres/shard=1", 4, 30*time.Minute, 79*time.Hour)+
		ran("3", "CANCELLED by 1000", dir, "cpu=1", 1, time.Hour, 78*time.Hour)+
		ran("4", "CANCELLED by 1000", dir, "cpu=6", 6, 0, 77*time.Hour)+
		ran("5", "PREEMPTED", dir, "cpu=6", 6, 10*time.Minute, 76*time.Hour)+
		ran("5", "COMPLETED", dir, "cpu=6", 6, 10*time.Minute, 75*time.Hour)+recent+
		ran("8", "COMPLETED", "/s/t-a.2", "cpu=9", 9, time.Hour, 70*time.Hour)+
		ran("9", "COMPLETED", "/s/t-a.10", "cpu=9", 9, time.Hour, 70*time.Hour))

	a := jobsApp(t, 110, 60)
	run(a, a.jobsPoll())
	open := func(id string) tea.Cmd {
		a.override, a.focusDetail = a.snap.Find(id), true
		_, cmd := a.Update(tea.WindowSizeMsg{Width: 110, Height: 60})
		return cmd
	}
	show := func() string { return ansi.Strip(a.render()) }

	cmd := open("t-a.1")
	if out := show(); !strings.Contains(out, "solve") || !strings.Contains(out, "reading accounting") {
		t.Fatalf("before accounting answers the live jobs should show:\n%s", out)
	}
	run(a, cmd)
	out := show()
	last := 0
	for _, name := range []string{"▾ Jobs", "solve", "post", "name7", "name6", "name5", "name4", "name3", "9 jobs", "1 failed", "2 cancelled", "12.0 core-h", "2.0 GPU-h", "guessed"} {
		at := strings.Index(out, name)
		if at < last {
			t.Fatalf("%q missing or out of order in\n%s", name, out)
		}
		last = at
	}
	for _, name := range []string{"name1", "name2", "name8", "name9"} {
		if strings.Contains(out, name) {
			t.Errorf("%s is not among the bead's last 5 finished jobs:\n%s", name, out)
		}
	}
	if strings.Count(out, "name5") != 1 {
		t.Errorf("a requeued job should show once:\n%s", out)
	}

	run(a, open("t-a.3"))
	if out := show(); strings.Contains(out, "▾ Jobs") {
		t.Errorf("a bead without jobs shows the section:\n%s", out)
	}
	run(a, open("t-a.1"))
	a.jobs.queueAsked, a.jobs.historyAsked = time.Time{}, time.Time{}
	run(a, a.jobsPoll())
	if n := reads(); n != 2 {
		t.Errorf("%d accounting reads for 2 beads, want 2", n)
	}

	for _, id := range []string{"21", "3"} { // 3 ended before the window of the tab
		run(a, open("t-a.1"))
		show()
		for i := 0; i < 20 && a.detail.selectedLink() != "job "+id; i++ {
			drive(a, tea.KeyPressMsg{Code: tea.KeyTab})
			show()
		}
		pressKeys(a, '\r')
		v, ok := a.views[a.active].(*jobsView)
		if !ok || a.override != nil {
			t.Fatalf("enter on job %s did not open the Jobs tab", id)
		}
		if r := v.current(); r.job == nil || r.job.ID != id {
			t.Errorf("enter on job %s selected %+v", id, r)
		}
	}
}
