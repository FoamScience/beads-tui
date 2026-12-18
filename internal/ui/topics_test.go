package ui

import (
	"errors"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/FoamScience/beads-tui/internal/bd"
	"github.com/FoamScience/beads-tui/internal/slurm"
	"github.com/FoamScience/beads-tui/internal/topic"
	"github.com/charmbracelet/x/ansi"
)

func typeKeys(a *App, keys string) {
	for _, r := range keys {
		drive(a, tea.KeyPressMsg{Code: r, Text: string(r)})
	}
}

// topicsApp opens the tab on the fixture, with a model that answers by a text its prompt contains.
func topicsApp(t *testing.T, answers map[string]string) (*App, *atomic.Int32) {
	t.Helper()
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	var calls atomic.Int32
	old := askModel
	t.Cleanup(func() { askModel = old })
	oldRank := rankMeaning
	t.Cleanup(func() { rankMeaning = oldRank })
	rankMeaning = func(string, []topic.Candidate) ([]string, error) { return nil, errors.New("no model") }
	askModel = func(p string) (string, error) {
		calls.Add(1)
		for has, answer := range answers {
			if strings.Contains(p, has) {
				return answer, nil
			}
		}
		return "", errors.New("model is down")
	}
	a := New(bd.Client{Dir: t.TempDir()})
	a.state, a.host = defaultState(), "u-host"
	a.Update(tea.WindowSizeMsg{Width: 120, Height: 40})
	a.Update(snapshotMsg{Load: bd.Load{Issues: fixture(), Full: true}})
	typeKeys(a, "#")
	return a, &calls
}

func TestTopicIsMatchedReadAndSaved(t *testing.T) {
	a, calls := topicsApp(t, map[string]string{
		"Pick the issues": `{"in":["t-a.1","t-a.2"],"maybe":["t-a.3"]}`,
		"second note":     `{"now":"writing the body","steps":[{"text":"first part","state":"done","evidence":"abc123"},{"text":"second part","state":"doing"}],"watch":["nothing measured yet"]}`,
		`"id":"t-a.2"`:    `{"steps":[{"text":"third part","state":"left"}]}`,
	})
	typeKeys(a, "/child")
	drive(a, tea.KeyPressMsg{Code: tea.KeyEnter})
	out := ansi.Strip(a.render())
	for _, want := range []string{"1/3 steps", "0/2 closed", "writing the body", "✓ first part", "abc123", "third part", "blocked by a.1", "a.1: nothing measured yet", "MAYBE RELATED", "Ready child", "matched by words only", "not saved"} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in\n%s", want, out)
		}
	}
	typeKeys(a, "s")
	if again := newTopics(); len(again.topics) != 1 || len(again.topics[0].Steps["t-a.1"]) != 2 {
		t.Errorf("the saved topic came back as %+v", again.topics)
	}

	issues := fixture()
	issues[1].Status = "closed"
	a.gen++
	a.Update(snapshotMsg{Load: bd.Load{Issues: issues, Full: true}, gen: a.gen})
	if out := ansi.Strip(a.render()); !strings.Contains(out, "2/3 steps") || !strings.Contains(out, "1/2 closed") || strings.Contains(out, "nothing measured yet") {
		t.Errorf("closing the bead did not complete its steps:\n%s", out)
	}
	if n := calls.Load(); n != 3 {
		t.Errorf("the model was called %d times, want once to pick and once per bead", n)
	}
}

func TestTopicKeepsItsStepsWhenTheModelFails(t *testing.T) {
	answers := map[string]string{"Pick the issues": `{"in":["t-a.1"]}`, "second note": `{"steps":[{"text":"first part","state":"left"}]}`}
	a, _ := topicsApp(t, answers)
	typeKeys(a, "/child")
	drive(a, tea.KeyPressMsg{Code: tea.KeyEnter})
	read := a.topics().topic().At
	for _, gone := range []string{"second note", "Pick the issues"} {
		delete(answers, gone)
		typeKeys(a, "r")
		if out := ansi.Strip(a.render()); !strings.Contains(out, "model is down") || !strings.Contains(out, "first part") || a.topics().busy != nil {
			t.Errorf("after a failed read:\n%s", out)
		}
	}
	if !a.topics().topic().At.Equal(read) {
		t.Error("a failed read counts as a fresh one")
	}
	typeKeys(a, "-")
	if tp := a.topics().topic(); len(tp.Beads) != 0 || len(tp.Dropped) != 1 {
		t.Errorf("- left beads %v, dropped %v", tp.Beads, tp.Dropped)
	}
}

func TestSlashListsTopicsAndTakesANewOne(t *testing.T) {
	a, calls := topicsApp(t, map[string]string{"Pick the issues": `{"in":[]}`})
	v := a.topics()
	v.topics = []*topic.Topic{{Name: "first thing", Repo: "alpha", Saved: true}, {Name: "second thing"}}
	enter := tea.KeyPressMsg{Code: tea.KeyEnter}
	if out := ansi.Strip(a.render()); !strings.Contains(out, "no topic shown: / picks one of 2") || strings.Contains(out, "first thing") {
		t.Errorf("a topic shows before one was picked:\n%s", out)
	}
	typeKeys(a, "/")
	if out := ansi.Strip(a.render()); !strings.Contains(out, "alpha first thing") || !strings.Contains(out, "second thing") || strings.Contains(out, "+ new topic") {
		t.Errorf("/ does not list the topics:\n%s", out)
	}
	typeKeys(a, "second")
	drive(a, enter)
	if v.topic().Name != "second thing" || calls.Load() != 0 {
		t.Errorf("picked %q with %d model calls, want the second topic and none", v.topic().Name, calls.Load())
	}
	typeKeys(a, "/child")
	if out := ansi.Strip(a.render()); !strings.Contains(out, "+ new topic child") || strings.Contains(out, "alpha first thing") {
		t.Errorf("typing does not offer a new topic alone:\n%s", out)
	}
	drive(a, enter)
	if len(v.topics) != 3 || v.topic().Name != "child" || calls.Load() != 1 {
		t.Errorf("%d topics, on %q", len(v.topics), v.topic().Name)
	}
}

func TestLaneTopicGroupsWorkUnderItsParent(t *testing.T) {
	a, calls := topicsApp(t, map[string]string{`"id":"t-p.3"`: `{"now":"digging","steps":[{"text":"dig","state":"done"},{"text":"fill","state":"doing"},{"text":"test","state":"left"}]}`})
	lane := []byte(`{"lane":"bugs"}`)
	hour, old := time.Now().Add(-time.Hour), time.Now().Add(-10*24*time.Hour)
	issues := []bd.Issue{
		{ID: "t-p", Title: "Soil physics", IssueType: "epic", Status: "open"},
		{ID: "t-p.1", Parent: "t-p", Title: "Spec long ago", Status: "closed", Metadata: lane, ClosedAt: &old},
		{ID: "t-p.2", Parent: "t-p", Title: "Sandbox lately", Status: "closed", Metadata: lane, ClosedAt: &hour},
		{ID: "t-p.3", Parent: "t-p", Title: "Ants cope with water", Status: "in_progress", Metadata: lane},
		{ID: "t-p.4", Parent: "t-p", Title: "Overlays", Status: "open"},
		{ID: "t-q", Title: "Release", IssueType: "epic", Status: "open"},
		{ID: "t-q.1", Parent: "t-q", Title: "Godot crash", Status: "closed", Assignee: "bugs", ClosedAt: &hour},
		{ID: "t-q.2", Parent: "t-q", Title: "Other lane", Status: "in_progress", Metadata: []byte(`{"lane":"ui"}`)},
	}
	a.Update(snapshotMsg{Load: bd.Load{Issues: issues, Full: true}, gen: a.gen})
	typeKeys(a, "/what bugs lane is up to")
	drive(a, tea.KeyPressMsg{Code: tea.KeyEnter})
	if tp := a.topics().topic(); tp.Lane != "bugs" || calls.Load() != 1 {
		t.Fatalf("lane %q after %d model calls, want bugs after one read", tp.Lane, calls.Load())
	}
	out := ansi.Strip(a.render())
	for _, want := range []string{"NOW", "digging", "LARGER WORK", "Soil physics", "2/4 closed", "✓ 1 closed before", "Sandbox lately", "1/3 steps", "fill", "Other lane", "Overlays", "Release", "Godot crash", "2 closed in 3d", "○ 0 open"} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in\n%s", want, out)
		}
	}
	for _, unwanted := range []string{"Spec long ago"} {
		if strings.Contains(out, unwanted) {
			t.Errorf("%q shows in\n%s", unwanted, out)
		}
	}
}

func TestTopicSpinsUntilEveryBeadIsRead(t *testing.T) {
	a, _ := topicsApp(t, nil)
	v := a.topics()
	tp := &topic.Topic{Name: "x", Beads: []string{"t-a.1", "t-a.2"}}
	v.topics, v.at = []*topic.Topic{tp}, 0
	v.read(a, tp)
	one := ansi.Strip(a.render())
	a.Update(topicSpinMsg{})
	if two := ansi.Strip(a.render()); !strings.Contains(one, "bead 0/2 done") || strings.Count(one, "⠋") != 3 || strings.Count(two, "⠙") != 3 {
		t.Errorf("no moving marker in the header and on both beads:\n%s\n%s", one, two)
	}
	for i, id := range tp.Beads {
		a.Update(topicReadMsg{t: tp, is: a.snap.ByID[id], answer: `{"steps":[{"text":"early step","state":"left"}]}`})
		out := ansi.Strip(a.render())
		if i == 0 && (!strings.Contains(out, "bead 1/2 done") || !strings.Contains(out, "early step")) {
			t.Errorf("the first answer does not show:\n%s", out)
		}
	}
	a.Update(topicSpinMsg{})
	if out := a.render(); v.spinning || strings.ContainsAny(out, string(spinFrames)) {
		t.Errorf("still spinning after the last bead:\n%s", ansi.Strip(out))
	}
}

func TestTopicFitsTerminal(t *testing.T) {
	a, _ := topicsApp(t, nil)
	v := a.topics()
	v.topics = []*topic.Topic{{Name: strings.Repeat("long name ", 20), Beads: []string{"t-a.1", "t-a.2"}, Maybe: []string{"t-a.3"}, At: time.Now(),
		Steps: map[string][]topic.Step{"t-a.1": {{Text: strings.Repeat("word ", 40), State: topic.Doing, Evidence: strings.Repeat("e", 50), Jobs: []string{"1", "2", "3"}}}},
		Watch: []string{strings.Repeat("watch ", 40)}}}
	v.at = 0
	v.failed[v.topics[0]] = errors.New(strings.Repeat("broken ", 40))
	for _, size := range [][2]int{{60, 15}, {120, 40}, {160, 50}} {
		a.Update(tea.WindowSizeMsg{Width: size[0], Height: size[1]})
		v.Rebuild(a)
		for range 8 {
			lines := strings.Split(a.render(), "\n")
			if len(lines) != size[1] {
				t.Errorf("%v: %d lines", size, len(lines))
			}
			for _, l := range lines {
				if ansi.StringWidth(l) > size[0] {
					t.Errorf("%v: %q too wide", size, ansi.Strip(l))
				}
			}
			typeKeys(a, "j")
		}
	}
}

func TestJobChainsForkIntoTheirOwnLine(t *testing.T) {
	jobs := []*slurm.Job{{ID: "1"}, {ID: "2", Deps: []string{"1"}}, {ID: "3", Deps: []string{"1"}}, {ID: "4", Deps: []string{"2"}}, {ID: "5", Deps: []string{"9"}}}
	var got []string
	for _, c := range jobChains(jobs) {
		s := ""
		for _, j := range c {
			s += j.ID
		}
		got = append(got, s)
	}
	if want := "124 5 3"; strings.Join(got, " ") != want {
		t.Errorf("chains %v, want %s", got, want)
	}
}

// TestTopicLive reads the real DB, queue and sessions and calls the model.
func TestTopicLive(t *testing.T) {
	typed := os.Getenv("BT_TOPIC")
	if typed == "" {
		t.Skip("live topic test: set BT_TOPIC to a topic")
	}
	c := bd.NewClient()
	l, err := c.Load("", "")
	if err != nil {
		t.Fatal(err)
	}
	a := New(bd.Client{Dir: t.TempDir()})
	a.Update(tea.WindowSizeMsg{Width: 110, Height: 60})
	a.Update(snapshotMsg{Load: l})
	run(a, a.herdrPoll())
	typeKeys(a, "#/"+typed)
	drive(a, tea.KeyPressMsg{Code: tea.KeyEnter})
	t.Log("\n" + ansi.Strip(a.render()))
}
