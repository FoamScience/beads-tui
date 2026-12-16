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
	"github.com/FoamScience/beads-tui/internal/slurm"
	"github.com/charmbracelet/x/ansi"
)

// runningJob fakes GPU job 21 of lane alpha, 10 min into its run with 1.4 of its 6 cores busy, and
// finished job 5, which waited for a core most of its minute. It returns the directory of the job files.
func runningJob(t *testing.T) string {
	start := time.Now().Add(-10 * time.Minute).Unix()
	fakeSlurm(t, fmt.Sprintf(`{"jobs": [{"job_id": 21, "name": "solve", "account": "alpha", "batch_host": "node",
	 "current_working_directory": "/scratch/t-a.1/run", "job_state": ["RUNNING"], "cpus": {"set": true, "number": 6},
	 "tres_req_str": "cpu=6,gres/shard=1", "submit_time": {"set": true, "number": %d}, "start_time": {"set": true, "number": %d}}]}
`, start, start),
		finished("5", "alpha", "COMPLETED", "t-a.1 build", time.Minute))
	old := slurm.CgroupRoot
	t.Cleanup(func() { slurm.CgroupRoot = old })
	slurm.CgroupRoot = t.TempDir()
	cg := filepath.Join(slurm.CgroupRoot, "system.slice", "node_slurmstepd.scope", "job_21")
	dir := slurm.FilesDir()
	for _, d := range []string{cg, dir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for p, s := range map[string]string{
		filepath.Join(cg, "cpu.stat"):       "usage_usec 840000000\n",
		filepath.Join(cg, "cpu.pressure"):   "some avg10=0.00 avg60=0.00 avg300=0.00 total=6000000\n",
		filepath.Join(cg, "memory.current"): "104857600\n",
		filepath.Join(cg, "memory.peak"):    "2147483648\n",
		filepath.Join(dir, "21.gpu"):        "1 10 1024\n6 50 3072\n",
		filepath.Join(dir, "21.out"):        "step one\n 10%\r\x1b[2J 99%\nstep two " + strings.Repeat("long ", 20) + "\n",
		filepath.Join(dir, "5.cpu"):         "120000000\n",
		filepath.Join(dir, "5.psi"):         "50000000\n",
	} {
		if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func checkSize(t *testing.T, out string, w, h int) {
	t.Helper()
	lines := strings.Split(out, "\n")
	if len(lines) != h {
		t.Errorf("%dx%d: %d lines", w, h, len(lines))
	}
	for _, l := range lines {
		if n := lipgloss.Width(l); n > w {
			t.Errorf("%dx%d: %d wide: %q", w, h, n, l)
		}
	}
}

func TestJobPane(t *testing.T) {
	runningJob(t)
	a := jobsApp(t, 200, 50)
	pressKeys(a, '!', 'j')
	out := a.render()
	checkSize(t, out, 200, 50)
	plain := ansi.Strip(out)
	for _, want := range []string{"1.4/6c↓", "1.4/6c busy", "2 cores would do", "1% of the time", "100 MiB", "peak 2.0 GiB",
		"30% on average", "peak 3.0 GiB", "█", "step one", " 99%", "step two"} {
		if !strings.Contains(plain, want) {
			t.Errorf("no %q in\n%s", want, plain)
		}
	}
	if strings.Contains(plain, "10%\r") || strings.Contains(out, "\x1b[2J") {
		t.Error("control sequences of the output reach the screen")
	}
	pressKeys(a, 'j', '\r', 'j')
	if plain = ansi.Strip(a.render()); !strings.Contains(plain, "2.0/2c↑") || !strings.Contains(plain, "83% of the time") {
		t.Errorf("finished job not marked as short of cores\n%s", plain)
	}

	u := &a.jobs.byID["21"].Usage
	u.Now, u.HasNow = 0.5, true
	if got := ansi.Strip(a.jobs.laneCores("alpha")); got != "0.5/6c busy" {
		t.Errorf("lane shows %q, not the load right now", got)
	}
}

func TestJobPaneKeepsOutputWhenShort(t *testing.T) {
	for i, h := range []int{15, 24, 15, 24} {
		runningJob(t)
		if i > 1 {
			jobFile(t, "21.cmd", strings.Repeat("a long command ", 100))
		}
		a := jobsApp(t, 140, h)
		pressKeys(a, '!', 'j')
		out := a.render()
		checkSize(t, out, 140, h)
		plain := ansi.Strip(out)
		for _, want := range []string{"Job 21", "step one", " 99%", "step two"} {
			if !strings.Contains(plain, want) {
				t.Errorf("140x%d: no %q in\n%s", h, want, plain)
			}
		}
		if h == 24 && !strings.Contains(plain, "2 cores would do") {
			t.Errorf("140x24: facts dropped before graphs\n%s", plain)
		}
	}
}

func TestJobFileReads(t *testing.T) {
	runningJob(t)
	a := jobsApp(t, 200, 50)
	pressKeys(a, '!', 'j')
	v := a.views[a.active].(*jobsView)
	if v.files.id != "21" || v.loadFiles(a) != nil {
		t.Errorf("job %q was just read, and is read again", v.files.id)
	}
	v.Msg(a, jobFiles{id: "21", limit: paneTail, at: v.files.at.Add(-time.Second), tail: slurm.Tail{Text: "old"}})
	if v.files.tail.Text == "old" {
		t.Error("a late reply put older output back")
	}
	v.files.at = v.files.at.Add(-2 * readGap)
	if v.loadFiles(a) == nil {
		t.Error("no read once the last one is old")
	}
	if v.loadFiles(a) != nil {
		t.Error("a second read while one is on its way")
	}
}

func TestJobOutputPager(t *testing.T) {
	for _, size := range [][2]int{{60, 15}, {80, 24}, {200, 50}} {
		dir := runningJob(t)
		add := func(s string) {
			f, err := os.OpenFile(filepath.Join(dir, "21.out"), os.O_APPEND|os.O_WRONLY, 0)
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()
			if _, err := f.WriteString(s); err != nil {
				t.Fatal(err)
			}
		}
		a := jobsApp(t, size[0], size[1])
		shows := func(s string) bool {
			v := a.views[a.active].(*jobsView)
			a.jobs.queueAsked, v.files.at = time.Time{}, v.files.at.Add(-2*readGap)
			run(a, a.jobsPoll())
			out := a.render()
			checkSize(t, out, size[0], size[1])
			return strings.Contains(ansi.Strip(out), s)
		}
		pressKeys(a, '!', 'j', '\r')
		if !shows("step two") || !shows("1.4 of 6") || !shows("2 cores would do") || !shows("30% on average") {
			t.Errorf("%v: enter does not open the output\n%s", size, ansi.Strip(a.render()))
		}
		add("followed\n")
		if !shows("followed") {
			t.Errorf("%v: the pager does not follow new output", size)
		}
		pressKeys(a, 'k')
		add(strings.Repeat("\n", 60) + "later\n")
		if shows("later") {
			t.Errorf("%v: new output moves the text while reading further up", size)
		}
		pressKeys(a, 'G')
		if !strings.Contains(ansi.Strip(a.render()), "later") {
			t.Errorf("%v: G does not show what arrived meanwhile", size)
		}
		add("followed again\n")
		if !shows("followed again") {
			t.Errorf("%v: G does not follow again", size)
		}
		drive(a, tea.KeyPressMsg{Code: tea.KeyEscape})
		pressKeys(a, '\r')
		if out := ansi.Strip(a.render()); !strings.Contains(out, "followed again") {
			t.Errorf("%v: output missing after closing and opening it again\n%s", size, out)
		}
		drive(a, tea.KeyPressMsg{Code: tea.KeyEscape})
		if !shows("solve") || !shows("1 running") {
			t.Errorf("%v: esc does not return to the list", size)
		}
	}
}
