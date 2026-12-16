package ui

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/FoamScience/beads-tui/internal/slurm"
	"github.com/charmbracelet/x/ansi"
)

// queued is one job of a faked squeue listing.
func queued(id int, lane, name, state, deps string, submit int) string {
	return fmt.Sprintf(`{"job_id": %d, "name": %q, "account": %q, "current_working_directory": "/scratch/t-a.1/run", "job_state": [%s],
 "dependency": %q, "cpus": {"set": true, "number": 1}, "submit_time": {"set": true, "number": %d}}`, id, name, lane, state, deps, submit)
}

func listing(jobs ...string) string { return `{"jobs": [` + strings.Join(jobs, ",\n") + "]}\n" }

// chain is job 11 with five jobs behind it: 12 and 13 need its success, 14 and 17 start without it and 15
// waits for 14.
func chain() []string {
	return []string{
		queued(11, "alpha", "solve", `"RUNNING"`, "", 1797400000),
		queued(12, "alpha", "post", `"PENDING"`, "afterok:11(unfulfilled)", 1797400001),
		queued(13, "beta", "publish", `"PENDING"`, "afterany:9(unfulfilled),afterok:12(unfulfilled)", 1797400002),
		queued(14, "alpha", "report", `"PENDING"`, "afterany:12(unfulfilled)", 1797400003),
		queued(15, "alpha", "mail", `"PENDING"`, "afterok:14(unfulfilled)", 1797400004),
		queued(16, "alpha", "other", `"PENDING"`, "", 1797400005),
		queued(17, "alpha", "cleanup", `"PENDING"`, "afternotok:11(unfulfilled)", 1797400006),
	}
}

// stub replaces a command on the test's PATH by one that logs its arguments and then runs the script.
func stub(t *testing.T, name, script string) (calls func() string) {
	t.Helper()
	dir := os.Getenv("PATH")
	log := filepath.Join(dir, name+".args")
	if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\necho \"$@\" >> "+log+"\n"+script+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return func() string {
		b, _ := os.ReadFile(log)
		return strings.TrimSpace(string(b))
	}
}

// requeue changes what squeue lists, and what it answers when asked for one job.
func requeue(t *testing.T, all, one string) {
	t.Helper()
	stub(t, "squeue", "case \"$*\" in\n*\"-j \"*) echo '"+one+"' ;;\n*) echo '"+strings.ReplaceAll(all, "\n", " ")+"' ;;\nesac")
}

func onJob(t *testing.T, w, h int, id string) *App {
	t.Helper()
	a := jobsApp(t, w, h)
	pressKeys(a, '!')
	run(a, a.views[a.active].(*jobsView).reveal(a, id))
	return a
}

func TestJobCancelDialog(t *testing.T) {
	for _, size := range [][2]int{{60, 15}, {80, 24}, {200, 50}} {
		fakeSlurm(t, listing(chain()...), "")
		scancel := stub(t, "scancel", "")
		if err := os.MkdirAll(slurm.FilesDir(), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(slurm.FilesDir(), "11.bead"), []byte("session=aaaa-bbbb\nbead=t-a.1\nsource=explicit\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		a := jobsApp(t, size[0], size[1])
		a.Update(herdrMsg{panes: map[string]agentPane{"aaaa-bbbb": {Pane: "w1:p1", Status: "working", Title: "tm-tests"}}})
		pressKeys(a, '!')
		run(a, a.views[a.active].(*jobsView).reveal(a, "11"))
		pressKeys(a, 'X')
		if a.modal == nil {
			t.Fatalf("%v: X opens no dialog", size)
		}
		var shown []string // every line in the order it came into view
		for range 20 {
			out := a.render()
			checkSize(t, out, size[0], size[1])
			plain := ansi.Strip(out)
			if !strings.Contains(plain, "n no") {
				t.Fatalf("%v: the answers are out of view\n%s", size, plain)
			}
			for _, l := range strings.Split(plain, "\n") {
				if !slices.Contains(shown, l) {
					shown = append(shown, l)
				}
			}
			if strings.Contains(plain, "y yes") {
				break
			}
			pressKeys(a, 'y', '\r')
			if a.modal == nil || scancel() != "" {
				t.Fatalf("%v: yes was taken before every job was shown", size)
			}
			pressKeys(a, 'j')
		}
		plain := strings.Join(shown, "\n")
		for _, want := range []string{"Cancel job 11?", "solve", "a.1 Active child", "tm-tests", "y yes"} {
			if !strings.Contains(plain, want) {
				t.Errorf("%v: no %q in\n%s", size, want, plain)
			}
		}
		at := -1
		for _, want := range []string{"Slurm cancels 2 more", "12 alpha", "13 beta", "will start", "14 alpha", "17 alpha", "keep waiting", "15 alpha"} {
			i := strings.Index(plain, want)
			if i <= at {
				t.Errorf("%v: %q missing or out of order in\n%s", size, want, plain)
			}
			at = i
		}
		if strings.Contains(plain, "16 alpha") {
			t.Errorf("%v: a job that waits on nothing is listed\n%s", size, plain)
		}
		pressKeys(a, 'n')
		if a.modal != nil || scancel() != "" {
			t.Errorf("%v: n left the dialog open or cancelled: %q", size, scancel())
		}
	}
}

func TestJobCancel(t *testing.T) {
	jobs := chain()
	after := func(state, dependents string) string {
		return listing(queued(11, "alpha", "solve", state, "", 1797400000), queued(12, "alpha", "post", dependents, "", 1797400001),
			queued(13, "beta", "publish", `"CANCELLED"`, "", 1797400002))
	}
	const gone, waits = `"CANCELLED"`, `"PENDING"`
	for _, c := range []struct {
		name       string
		now, after string // squeue once the dialog is open, and for the asked jobs after the cancel
		scancel    string
		want, sent string
		fades      bool // the footer message goes by itself
	}{
		{"cancels only the job itself", listing(jobs...), after(`"CANCELLED", "COMPLETING"`, gone), "", "✓ cancelled job 11 (solve) and 12 13 with it", "11", true},
		{"a dependent stays", listing(jobs...), after(gone, waits), "", "cancelled job 11 (solve) and 13 with it, not gone yet: 12 (pending)", "11", false},
		{"the job left the queue meanwhile", listing(jobs[1:]...), "", "", "nothing cancelled: job 11 has left the queue", "", false},
		{"the job ended meanwhile and is still listed",
			listing(append([]string{queued(11, "alpha", "solve", `"COMPLETED"`, "", 1797400000)}, jobs[1:]...)...), "", "",
			"nothing cancelled: job 11 has already ended", "", false},
		{"the id belongs to another job now",
			listing(append([]string{queued(11, "gamma", "theirs", `"RUNNING"`, "", 1797409999)}, jobs[1:]...)...), "", "",
			"nothing cancelled: job 11 is not the job you confirmed", "", false},
		{"a job was queued behind it meanwhile",
			listing(append(jobs, queued(18, "alpha", "late", waits, "afterok:13(unfulfilled)", 1797400009))...), "", "",
			"nothing cancelled: job 11 would now also take job 18 with it", "", false},
		{"scancel fails", listing(jobs...), after(`"RUNNING"`, waits), "echo 'scancel: error: Kill job error on job id 11: Access/permission denied' >&2; exit 1",
			"Access/permission denied", "11", false},
		{"scancel says nothing but the job runs on", listing(jobs...), after(`"RUNNING"`, waits), "", "job 11 is still running", "11", false},
		{"the job finished first", listing(jobs...), after(`"COMPLETED"`, waits), "", "job 11 was not cancelled, it had already ended: completed", "11", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			fakeSlurm(t, listing(jobs...), "")
			sent := stub(t, "scancel", c.scancel)
			a := onJob(t, 200, 50, "11")
			pressKeys(a, 'X')
			if a.modal == nil {
				t.Fatal("X opens no dialog")
			}
			a.render()
			requeue(t, c.now, strings.ReplaceAll(c.after, "\n", " "))
			pressKeys(a, 'y')
			foot := ansi.Strip(a.footer())
			if !strings.Contains(foot, c.want) {
				t.Errorf("reported %q, want %q", foot, c.want)
			}
			if !strings.Contains(c.want, "cancelled job 11 (") && strings.Contains(foot, "✓") {
				t.Errorf("a cancel that did not work reads as done: %q", foot)
			}
			a.flashAt = time.Now().Add(-time.Hour)
			if still := strings.Contains(ansi.Strip(a.footer()), c.want); still == c.fades {
				t.Errorf("an hour later the message shows: %v", still)
			}
			pressKeys(a, 'j')
			if strings.Contains(ansi.Strip(a.footer()), c.want) {
				t.Error("the message outlives a key press")
			}
			if got := sent(); got != c.sent {
				t.Errorf("scancel ran with %q, want %q", got, c.sent)
			}
		})
	}
}

func TestJobCancelOfAnEndedJob(t *testing.T) {
	fakeSlurm(t, listing(queued(11, "alpha", "solve", `"COMPLETED"`, "", 1797400000)), finished("5", "alpha", "COMPLETED", "t-a.1 build", 0))
	for _, id := range []string{"5", "11"} {
		a := onJob(t, 100, 30, id)
		pressKeys(a, 'X')
		if a.modal != nil || !strings.Contains(a.flash, "job "+id+" has ended") {
			t.Errorf("X on ended job %s: modal %v, flash %q", id, a.modal != nil, a.flash)
		}
	}
}

// agentsOfJob fakes job 11 as queued by session aaaa-bbbb for bead t-a.2, on which session cccc-dddd works
// too, and herdr with the given pane list.
func agentsOfJob(t *testing.T, panes string) (*App, func() string) {
	t.Helper()
	fakeSlurm(t, listing(append(chain(), strings.ReplaceAll(queued(20, "beta", "loose", `"RUNNING"`, "", 1797400000), "t-a.1", "x"))...), "")
	if err := os.MkdirAll(slurm.FilesDir(), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(slurm.FilesDir(), "11.bead"), []byte("session=aaaa-bbbb\nbead=t-a.2\nsource=explicit\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	a := onJob(t, 100, 30, "11")
	a.snap.Find("t-a.2").Metadata = []byte(`{"claude_session.aaaa_bbbb": "w1:p3", "claude_session.cccc_dddd": "w2:p9"}`)
	return a, stub(t, "herdr", "case \"$1 $2\" in\n'pane list') "+panes+" ;;\nesac")
}

func paneList(sessions ...string) string {
	at := map[string]string{"aaaa-bbbb": "w1 w1:t1 w1:p3", "cccc-dddd": "w2 w2:t2 w2:p9"}
	var out []string
	for _, s := range sessions {
		f := strings.Fields(at[s])
		out = append(out, fmt.Sprintf(`{"workspace_id": %q, "tab_id": %q, "pane_id": %q, "agent_session": {"value": %q}}`, f[0], f[1], f[2], s))
	}
	return `echo '{"result": {"panes": [` + strings.Join(out, ", ") + `]}}'`
}

func TestJobGoesToItsBead(t *testing.T) {
	a, _ := agentsOfJob(t, paneList())
	pressKeys(a, 'B')
	if a.override == nil || a.override.ID != "t-a.2" || !strings.Contains(ansi.Strip(a.render()), "Blocked child") {
		t.Errorf("B opened %+v, want the job's bead t-a.2", a.override)
	}
	drive(a, tea.KeyPressMsg{Code: tea.KeyEscape})
	if r := a.views[a.active].(*jobsView).current(); r.job == nil || r.job.ID != "11" || a.override != nil {
		t.Errorf("esc does not return to the job: %+v", r)
	}
	run(a, a.views[a.active].(*jobsView).reveal(a, "20"))
	for _, k := range "BR" {
		a.flash = ""
		pressKeys(a, k)
		if a.override != nil || !strings.Contains(a.flash, "job 20") {
			t.Errorf("%c on a job without a link: bead %v, flash %q", k, a.override, a.flash)
		}
	}
}

func TestJobGoesToItsAgent(t *testing.T) {
	const queuer, other = "workspace focus w1\ntab focus w1:t1\nagent focus w1:p3", "workspace focus w2\ntab focus w2:t2\nagent focus w2:p9"
	for _, c := range []struct {
		name, panes string
		focused     string
		resumes     bool
		flash       string
	}{
		{"the session that queued it runs", paneList("cccc-dddd", "aaaa-bbbb"), queuer, false, "focused"},
		{"only another agent of the bead runs", paneList("cccc-dddd"), other, false, "focused"},
		{"no agent of it runs", paneList(), "", true, ""},
		{"herdr does not answer", "exit 1", "", false, "herdr does not answer"},
		{"a focus fails", paneList("aaaa-bbbb") + " ;;\n'agent focus') exit 1", queuer, false, "not focused, herdr agent focus w1:p3"},
	} {
		t.Run(c.name, func(t *testing.T) {
			a, herdr := agentsOfJob(t, c.panes)
			_, ask := a.views[a.active].Update(a, tea.KeyPressMsg{Code: 'R', Text: "R"})
			_, act := a.Update(ask())
			if act == nil {
				t.Fatal("R does nothing")
			}
			msg := act()
			if resumes := strings.Contains(fmt.Sprintf("%T", msg), "exec"); resumes != c.resumes {
				t.Errorf("resumes a session: %v, want %v", resumes, c.resumes)
			}
			a.Update(msg)
			if !strings.HasPrefix(a.flash, c.flash) {
				t.Errorf("flash %q, want %q", a.flash, c.flash)
			}
			var focused []string
			for _, l := range strings.Split(herdr(), "\n") {
				if strings.Contains(l, "focus") {
					focused = append(focused, l)
				}
			}
			if got := strings.Join(focused, "\n"); got != c.focused {
				t.Errorf("focused %q, want %q", got, c.focused)
			}
		})
	}
}
