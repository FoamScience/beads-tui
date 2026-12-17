package slurm

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

var t0 = time.Unix(1797400000, 0)

func live(id string, st State, bead string, deps ...string) *Job {
	j := &Job{ID: id, Name: "n" + id, Lane: "a", State: st, Submit: t0, Deps: deps, Link: Link{Bead: bead, Source: "session"}}
	if st == Running {
		j.Start = t0
	}
	return j
}

func done(id, lane, name string, st State, end time.Duration) *Job {
	return &Job{ID: id, Name: name, Lane: lane, State: st, Submit: t0, Start: t0, End: t0.Add(end)}
}

// draw writes a tree as "lane/bead[session]: id(kids)>waits … +done ids".
func draw(lanes []*Lane) string {
	var node func(n *Node) string
	list := func(ns []*Node) string {
		var out []string
		for _, n := range ns {
			out = append(out, node(n))
		}
		return strings.Join(out, " ")
	}
	node = func(n *Node) string {
		s := n.Job.ID
		if len(n.Kids) > 0 {
			s += "(" + list(n.Kids) + ")"
		}
		if len(n.Waits) > 0 {
			s += ">" + strings.Join(n.Waits, ",")
		}
		return s
	}
	var out []string
	for _, l := range lanes {
		for _, g := range l.Groups {
			s := fmt.Sprintf("%s/%s[%s]: %s", l.Name, g.Bead, g.Session, list(g.Live))
			for _, j := range g.Done {
				s += " +" + j.ID
			}
			out = append(out, s)
		}
	}
	return strings.Join(out, "\n")
}

func TestTree(t *testing.T) {
	prio := func(j *Job, p int64) *Job { j.Priority = p; return j }
	in := func(j *Job, lane string) *Job { j.Lane = lane; return j }
	session := live("30", Running, "")
	session.Link = Link{Session: "s1"}
	unlinked := live("31", Running, "")
	unlinked.Link = Link{}
	for _, c := range []struct {
		name string
		jobs []*Job
		want string
	}{
		{"chain nests whatever order squeue lists it in",
			[]*Job{live("12", Waiting, "x.1", "11"), live("11", Waiting, "x.1", "10"), live("10", Running, "x.1")},
			"a/x.1[]: 10(11(12))"},
		{"another bead or lane is only named",
			[]*Job{live("10", Running, "x.1"), live("11", Waiting, "x.2", "10"), in(live("12", Waiting, "x.1", "10"), "b")},
			"a/x.1[]: 10\na/x.2[]: 11>10\nb/x.1[]: 12>10"},
		{"several prerequisites: under the newest of the group, the others named",
			[]*Job{live("9", Running, "x.1"), live("10", Running, "x.1"), live("11", Waiting, "x.1", "9", "10", "8")},
			"a/x.1[]: 9 10(11>9,8)"},
		{"a finished prerequisite is named, not nested under",
			[]*Job{done("10", "a", "n", Failed, time.Minute), live("11", Waiting, "", "10")},
			"a/[]: 11>10 +10"},
		{"jobs waiting on each other all stay",
			[]*Job{live("10", Waiting, "x.1", "11"), live("11", Waiting, "x.1", "10")},
			"a/x.1[]: 11(10)>10"},
		{"running first, pending by priority",
			[]*Job{prio(live("10", Pending, "x.1"), 5), prio(live("11", Pending, "x.1"), 9), live("12", Running, "x.1")},
			"a/x.1[]: 12 11 10"},
		{"live lanes and beads first, unclear and unlinked last, finished newest first",
			[]*Job{in(done("1", "", "n", Completed, time.Minute), "0"), done("2", "a", "n", Completed, time.Minute), done("3", "a", "n", Completed, time.Hour),
				unlinked, session, live("32", Running, "x.10"), live("33", Running, "x.9")},
			"a/x.9[]: 33\na/x.10[]: 32\na/[s1]: 30\na/[]: 31 +3 +2\n0/[]:  +1"},
	} {
		lanes := Tree(c.jobs)
		if got := draw(lanes); got != c.want {
			t.Errorf("%s:\n%s\nwant\n%s", c.name, got, c.want)
		}
		seen := map[string]int{}
		var walk func(ns []*Node)
		walk = func(ns []*Node) {
			for _, n := range ns {
				seen[n.Job.ID]++
				walk(n.Kids)
			}
		}
		for _, l := range lanes {
			for _, g := range l.Groups {
				walk(g.Live)
				for _, j := range g.Done {
					seen[j.ID]++
				}
			}
		}
		for _, j := range c.jobs {
			if seen[j.ID] != 1 {
				t.Errorf("%s: job %s appears %d times", c.name, j.ID, seen[j.ID])
			}
		}
	}
}

func TestGuess(t *testing.T) {
	known := func(id string) bool {
		return slices.Contains([]string{"tasks-abc", "tasks-abc.7", "tasks-xyz.1.2", "tasks-e4u.508"}, id)
	}
	for _, c := range []struct{ dir, name, want string }{
		{"/c/orch/tasks-abc.7", "make", "tasks-abc.7"},
		{"/c/orch/tasks-abc.7-gate/repo", "make", "tasks-abc.7"},
		{"/c/tasks-abc/sub/tasks-xyz.1.2/snaps", "run /c/tasks-abc.7/in", "tasks-xyz.1.2"},
		{"/c/tasks-xyz.1.2", "run --bead tasks-abc.7", "tasks-abc.7"}, // explicit beats the directory
		{"/c/tasks-xyz.1.2", "env TSP_BEAD=tasks-abc.7 make", "tasks-abc.7"},
		{"/c/tasks-xyz.1.2", "run --bead tasks-gone.1", "tasks-xyz.1.2"},
		{"/repo", "trec run --junit /c/tasks-abc.7/o.xml --bead tasks-e4u.508 -- env", "tasks-e4u.508"},
		{"/repo", "/c/orch/tasks-xyz.1.2/row20.sh d12", "tasks-xyz.1.2"},
		{"/repo/tasks-gone.1", "make", ""}, // not a bead of the DB
		{"/repo/mytasks-abc", "make", ""},
		{"/repo", "make build", ""},
	} {
		j := &Job{WorkDir: c.dir, Name: c.name}
		Guess([]*Job{j}, "tasks-", known)
		if j.Link.Bead != c.want || (c.want != "") != (j.Link.Source == Guessed) {
			t.Errorf("%s %q: %+v, want %q", c.dir, c.name, j.Link, c.want)
		}
	}
	// the recorded command counts, not the name
	named := &Job{WorkDir: "/repo", Name: "like tasks-abc.7", Command: "run --bead tasks-e4u.508"}
	if Guess([]*Job{named}, "tasks-", known); named.Link.Bead != "tasks-e4u.508" {
		t.Errorf("recorded command: %+v, want tasks-e4u.508", named.Link)
	}
	// a recorded link stands, even one that names only the session
	j := &Job{WorkDir: "/c/tasks-abc.7", Link: Link{Session: "s"}}
	Guess([]*Job{j}, "tasks-", known)
	if j.Link != (Link{Session: "s"}) {
		t.Errorf("recorded link replaced by %+v", j.Link)
	}
}

func TestReadRecords(t *testing.T) {
	dir := t.TempDir()
	write := func(name, text string, at time.Time) {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, at, at); err != nil {
			t.Fatal(err)
		}
	}
	write("1.bead", "program=make a=b\nsession=s1\nbead=x.1\nsource=explicit\n", t0)
	write("1.cmd", "bash -c 'make\n\t\x1b[1ma=b\a'", t0)
	write("2.bead", "session=s1\n", t0.Add(time.Second))
	write("3.bead", "", t0)
	write("3.cmd", "", t0)
	write("4.bead", "program=old\nbead=x.4\nsource=workdir\n", t0.Add(-time.Hour)) // an earlier job 4
	write("4.cmd", "old", t0.Add(-time.Hour))
	write("5.bead", "bead=x.5\nsource=workdir\n", t0.Add(-time.Hour)) // requeued, so submitted anew
	jobs := []Job{{ID: "1"}, {ID: "2"}, {ID: "3"}, {ID: "4"}, {ID: "5", Restarts: 1}, {ID: "6"}}
	for i := range jobs {
		jobs[i].Submit = t0
	}
	ReadRecords(dir, jobs)
	want := []Link{{"s1", "x.1", "explicit"}, {Session: "s1"}, {}, {}, {"", "x.5", "workdir"}, {}}
	for i, j := range jobs {
		if j.Link != want[i] {
			t.Errorf("job %s: link %+v, want %+v", j.ID, j.Link, want[i])
		}
		program, command := "", ""
		if j.ID == "1" {
			program, command = "make a=b", "bash -c 'make a=b'"
		}
		if j.Program != program || j.Command != command {
			t.Errorf("job %s: program %q of %q, want %q of %q", j.ID, j.Program, j.Command, program, command)
		}
	}
}

func TestParseQueue(t *testing.T) {
	n := func(v int64) string { return fmt.Sprintf(`{"set": true, "infinite": false, "number": %d}`, v) }
	job := func(id int, state, rest string) string {
		return fmt.Sprintf(`{"job_id": %d, "array_job_id": %s, "name": "a\nb", "account": "l", "job_state": [%s], "cpus": %s, "submit_time": %s, "eligible_time": %s, "start_time": %s%s}`,
			id, n(0), state, n(2), n(100), n(110), n(160), rest)
	}
	jobs, err := parseQueue([]byte(`{"jobs": [` + strings.Join([]string{
		job(1, `"RUNNING"`, `, "tres_req_str": "cpu=2,gres/shard=1"`),
		job(2, `"PENDING"`, `, "state_reason": "Priority"`),
		job(3, `"PENDING"`, `, "state_reason": "Dependency", "dependency": "afterok:1(unfulfilled),afterany:7(fulfilled),afterok:4_*(failed)"`),
		job(4, `"PENDING"`, `, "state_reason": "BeginTime", "restart_cnt": 1`),
		job(5, `"COMPLETED","COMPLETING"`, ``),
		job(6, `"PENDING"`, `, "state_reason": "JobHeldUser"`),
		job(7, `"PENDING"`, `, "state_reason": "JobHeldAdmin", "restart_cnt": 1`),
		job(8, `"PENDING"`, `, "state_reason": "DependencyNeverSatisfied", "dependency": "afterok:1(failed)"`),
	}, ",") + `]}`))
	if err != nil {
		t.Fatal(err)
	}
	var states []State
	for _, j := range jobs {
		states = append(states, j.State)
	}
	if want := []State{Running, Pending, Waiting, Requeued, Running, Pending, Requeued, Waiting}; !slices.Equal(states, want) {
		t.Errorf("states %v, want %v", states, want)
	}
	now := time.Unix(200, 0)
	if j := jobs[0]; j.GPU != "shard" || j.Cores != 2 || j.Name != "a\nb" || j.RunTime(now) != 40*time.Second || j.QueueTime(now) != 50*time.Second {
		t.Errorf("running job %+v", j)
	}
	if j := jobs[1]; !j.Start.IsZero() || j.QueueTime(now) != 90*time.Second {
		t.Errorf("pending job keeps Slurm's expected start or a wrong queue time: %+v", j)
	}
	for i, word := range map[int]string{5: "held", 6: "held", 7: "never runs"} {
		if j := jobs[i]; j.Word != word || j.QueueTime(now) != 0 {
			t.Errorf("job %s (%s) reads %q after %s in the queue, want %q and none", j.ID, j.Reason, j.Word, j.QueueTime(now), word)
		}
	}
	if j := jobs[2]; !slices.Equal(j.Deps, []string{"1", "4"}) || j.QueueTime(now) != 0 {
		t.Errorf("waiting job %+v", j)
	}
}

func TestParseHistory(t *testing.T) {
	line := func(f ...string) string { return strings.Join(f, fieldSep) + "\n" }
	jobs := parseHistory(
		line("1", "l", "TIMEOUT", "100", "100", "110", "170", "2", "2", "cpu=2,gres/gpu=1", "0:0", "0", "/w", "run a")+"\n  rest of the name\n"+
			line("2", "l", "CANCELLED by 1000", "100", "Unknown", "None", "130", "4", "0", "cpu=4", "0:0", "0", "/w", "b")+
			line("3", "l", "RUNNING", "100", "100", "110", "Unknown", "1", "1", "cpu=1", "0:0", "0", "/w", "c"), true)
	if len(jobs) != 2 {
		t.Fatalf("%d jobs, want the 2 finished ones: %+v", len(jobs), jobs)
	}
	// squeue gives the whole name, line breaks included
	if want := "run a\n\n  rest of the name"; jobs[0].Name != want {
		t.Errorf("name %q, want %q", jobs[0].Name, want)
	}
	if j := jobs[0]; j.State != Failed || j.Word != "timeout" || j.GPU != "card" || j.RunTime(t0) != time.Minute {
		t.Errorf("timed out job %+v", j)
	}
	if j := jobs[1]; j.State != Cancelled || j.Cores != 4 || j.RunTime(t0) != 0 || j.QueueTime(t0) != 0 {
		t.Errorf("job cancelled before it started %+v", j)
	}
}

// Slurm 23.11 has no Restarts field: the first read retries without it and later ones do not ask again.
func TestHistoryWithoutRestarts(t *testing.T) {
	dir := t.TempDir()
	calls := filepath.Join(dir, "calls")
	line := strings.Join([]string{"1", "l", "COMPLETED", "100", "100", "110", "170", "2", "2", "cpu=2", "0:0", "/w", "run a"}, fieldSep)
	script := "#!/bin/sh\necho x >> " + calls + "\ncase \"$*\" in *Restarts*) echo 'sacct: error: Invalid field requested: \"Restarts\"' >&2; exit 1;; esac\nprintf '%s\\n' '" + line + "'\n"
	if err := os.WriteFile(filepath.Join(dir, "sacct"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	noRestarts.Store(false)
	t.Cleanup(func() { noRestarts.Store(false) })
	for range 2 {
		jobs, err := History()
		if err != nil || len(jobs) != 1 {
			t.Fatalf("jobs %+v, error %v, want one job", jobs, err)
		}
		if j := jobs[0]; j.WorkDir != "/w" || j.Name != "run a" || j.ExitCode != "0:0" || j.Restarts != 0 {
			t.Errorf("job %+v", j)
		}
	}
	if b, _ := os.ReadFile(calls); strings.Count(string(b), "x") != 3 {
		t.Errorf("%d sacct calls, want 3", strings.Count(string(b), "x"))
	}
}

func TestFailures(t *testing.T) {
	bead := func(id string, j *Job) *Job { j.Link.Bead = id; return j }
	recorded := func(program, cmd string, j *Job) *Job { j.Program, j.Command = program, cmd; return j }
	const trec = "trec run --repo r --tier branch --bead x.1 "
	for _, c := range []struct {
		name string
		jobs []*Job
		want string
	}{
		{"cleared by a later success only", []*Job{
			done("1", "a", "fixed", Failed, time.Minute), done("2", "a", "fixed", Completed, 2*time.Minute),
			done("3", "a", "again", Failed, 4*time.Minute), done("4", "a", "again", Completed, time.Minute), done("5", "a", "again", Failed, 3*time.Minute),
			done("7", "a", "dropped", Cancelled, time.Minute)}, "3×2"},
		{"a retry with other arguments clears it", []*Job{
			bead("x.1", done("1", "a", trec+"--ref b -- make -j 4 test FILTER=one", Failed, time.Minute)),
			bead("x.1", done("2", "a", "make test", Completed, 2*time.Minute))}, ""},
		{"a success for another bead does not", []*Job{
			bead("x.1", done("1", "a", "make test", Failed, time.Minute)),
			bead("x.2", done("2", "a", "make test", Completed, 2*time.Minute)),
			done("3", "a", "make test", Completed, 3*time.Minute)}, "1×1"},
		{"one for the same bead from another lane does", []*Job{
			bead("x.1", done("1", "a", "make test", Failed, time.Minute)),
			bead("x.1", done("2", "b", "make test", Completed, 2*time.Minute))}, ""},
		{"without a bead the lane counts", []*Job{
			done("1", "a", "make test", Failed, time.Minute), done("2", "b", "make test", Completed, 2*time.Minute)}, "1×1"},
		{"checks meant to fail are left out", []*Job{
			done("1", "a", trec+"--label fail-first -- make test", Failed, time.Minute),
			done("2", "a", "/s/check.sh --label fail-first", Failed, time.Minute),
			done("3", "a", trec+"--label fail-first-review -- make lint", Failed, time.Minute),
			done("4", "a", "spray-fail-first", Failed, time.Minute),
			done("5", "a", "failfirst of the pane", Failed, time.Minute),
			recorded("make x", trec+"--label=fail-first -- make x", done("6", "a", "pane facts", Failed, time.Minute)),
			done("7", "a", "shot.sh /c/failfirst/out", Failed, time.Minute)}, "7×1"},
		{"the recorded program counts, not the name", []*Job{
			recorded("make a", "timeout 9 make a", done("1", "a", "gate", Failed, time.Minute)),
			recorded("make a", "make a X=1", done("2", "a", "gate again", Completed, 2*time.Minute)),
			recorded("make b", "make b", done("3", "a", "gate", Failed, time.Minute)),
			recorded("", "make c", done("4", "a", "c one", Failed, time.Minute)),
			done("5", "a", "make c", Completed, 2*time.Minute)}, "3×1"},
	} {
		var s []string
		for _, f := range Failures(c.jobs) {
			s = append(s, fmt.Sprintf("%s×%d", f.Job.ID, f.Count))
		}
		if got := strings.Join(s, " "); got != c.want {
			t.Errorf("%s: failures %q, want %q", c.name, got, c.want)
		}
	}
}

func TestProgram(t *testing.T) {
	for name, want := range map[string]string{
		"make build": "make build",
		"env -C /r /usr/bin/make -C sub -j 4 V=1 all x": "make all",
		"make -j4": "make",
		"tools/godot.sh --path game -s res://tests/walk_test.gd":      "walk_test.gd",
		"/c/orch/x/row20.sh layer_pipe_d12":                           "row20.sh",
		"bash -c cd /r && FOO=1 ./t.sh 2 a":                           "t.sh",
		"uv run --quiet python tools/fit.py":                          "uv fit.py",
		"dotnet test src/Core.Tests":                                  "dotnet test",
		"bash /c/enc.sh fast":                                         "bash enc.sh",
		"trec run --tier b --junit /o.xml -- env A=1 /c/gate.sh q":    "gate.sh",
		"/b/trec run --tier b -- dotnet test src":                     "dotnet test",
		"trec run --tier b --bead x.1 --junit /a/name/cut/short/of/t": "trec run --tier b --bead x.1 --junit /a/name/cut/short/of/t",
		"": "",
	} {
		if got := program(name); got != want {
			t.Errorf("program(%q) = %q, want %q", name, got, want)
		}
	}
}

func TestBoardKeepsJobsBetweenReads(t *testing.T) {
	states := func(b *Board) map[string]State {
		m := map[string]State{}
		for _, j := range b.Jobs() {
			m[j.ID] = j.State
		}
		return m
	}
	check := func(b *Board, want map[string]State) {
		t.Helper()
		if got := states(b); !maps.Equal(got, want) {
			t.Errorf("jobs %v, want %v", got, want)
		}
	}
	var b Board
	b.SetQueue([]Job{*live("1", Running, ""), *live("2", Waiting, "", "1")}, t0)
	b.SetQueue([]Job{*live("2", Running, "")}, t0.Add(3*time.Second))
	check(&b, map[string]State{"1": Ended, "2": Running})
	b.SetHistory([]Job{*done("1", "a", "n1", Failed, time.Second)})
	check(&b, map[string]State{"1": Failed, "2": Running})
	b.SetQueue(nil, t0.Add(6*time.Second))
	check(&b, map[string]State{"1": Failed, "2": Ended})
	b.SetQueue(nil, t0.Add(time.Hour))
	check(&b, map[string]State{"1": Failed})
}

func TestBoardWithRestartedIDs(t *testing.T) {
	old := *done("1", "a", "old", Failed, time.Minute)
	again := *live("1", Running, "")
	again.Name, again.Submit = "new", t0.Add(time.Hour)
	check := func(what string, b *Board, st State) {
		t.Helper()
		if jobs := b.Jobs(); len(jobs) != 1 || jobs[0].Name != "new" || jobs[0].State != st {
			t.Errorf("%s: %+v, want only the new job 1", what, jobs)
		}
	}
	var b Board
	b.SetHistory([]Job{old})
	b.SetQueue([]Job{again}, t0.Add(time.Hour))
	check("queued", &b, Running)
	b.SetQueue(nil, t0.Add(time.Hour+time.Minute))
	check("gone from the queue", &b, Ended)
	b.SetHistory([]Job{old})
	check("accounting still only knows the old one", &b, Ended)
	finished := *done("1", "a", "new", Completed, 2*time.Hour)
	finished.Submit = again.Submit
	b.SetHistory([]Job{old, finished})
	check("accounting lists both", &b, Completed)
}
