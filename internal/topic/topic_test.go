package topic

import (
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/FoamScience/beads-tui/internal/bd"
)

func TestParseTakesAKnownRepoOffTheFront(t *testing.T) {
	repos := []string{"particode"}
	for typed, want := range map[string][2]string{
		"Particode  loop fusion": {"loop fusion", "particode"},
		"loop fusion":            {"loop fusion", ""},
		"particode":              {"particode", ""},
	} {
		if got := Parse(typed, repos, nil); got.Name != want[0] || got.Repo != want[1] {
			t.Errorf("Parse(%q) = %q in %q, want %q in %q", typed, got.Name, got.Repo, want[0], want[1])
		}
	}
}

func TestPoolFollowsTheRepoOfAnAncestor(t *testing.T) {
	s := bd.NewSnapshot([]bd.Issue{
		{ID: "t-a", IssueType: "epic", Title: "particode: framework"},
		{ID: "t-a.1", Parent: "t-a", Title: "fused loops"},
		{ID: "t-a.2", Parent: "t-a", Title: "dropped"},
		{ID: "t-b", Title: "fused bodies"},
	})
	tp := &Topic{Name: "fused", Repo: "particode", Dropped: []string{"t-a.2"}}
	got := tp.Pool(s)
	if len(got) != 1 || got[0].ID != "t-a.1" {
		t.Errorf("candidates %v, want t-a.1 alone", got)
	}
}

func TestPickKeepsWhatTheUserAddedAndDropped(t *testing.T) {
	cands := []Candidate{{ID: "t-1"}, {ID: "t-2"}, {ID: "t-3"}, {ID: "t-10"}}
	tp := &Topic{}
	tp.Add("t-9")
	tp.Drop("t-2")
	if err := tp.Pick(cands, "```json\n{\"in\":[\"t-10\",\"t-1\",\"t-2\",\"made-up\"],\"maybe\":[\"t-3\",\"t-1\"]}\n```"); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(tp.Beads, []string{"t-1", "t-10", "t-9"}) {
		t.Errorf("beads %v", tp.Beads)
	}
	if !slices.Equal(tp.Maybe, []string{"t-3"}) {
		t.Errorf("maybe %v, want t-3", tp.Maybe)
	}
	if err := tp.Pick(cands, `{"in":["t-3"]}`); err != nil || !slices.Equal(tp.Beads, []string{"t-1", "t-10", "t-3", "t-9"}) {
		t.Errorf("a second pick left %v, %v", tp.Beads, err)
	}
	if err := tp.Pick(cands, "sorry, I cannot"); err == nil {
		t.Error("an answer without JSON was accepted")
	}
}

func TestReadAddsAStepForAnUnmetCriterion(t *testing.T) {
	tp := &Topic{}
	is := &bd.Issue{ID: "t-1", AcceptanceCriteria: "x"}
	err := tp.Read(is, `{"now":"building\n\u001b[31mnow","steps":[{"text":"build","state":"done","jobs":["7"]},{"text":"odd","state":"finished?"}],
	  "criteria":[{"text":"builds","step":1},{"text":"baseline written down","step":0},{"text":"out of range","step":9}],"watch":["hold"]}`)
	if err != nil {
		t.Fatal(err)
	}
	steps := tp.Steps["t-1"]
	if len(steps) != 4 || steps[0].State != Done || steps[1].State != Left || steps[2].Text != "baseline written down" || steps[2].State != Left {
		t.Errorf("steps %+v", steps)
	}
	if tp.Now["t-1"] != "building now" {
		t.Errorf("now %q", tp.Now["t-1"])
	}
	if err := tp.Read(is, `{"steps":[{"text":"a","state":"left"}]}`); err != nil {
		t.Fatal(err)
	}
	if watch := strings.Join(tp.Watch, "|"); watch != "t-1: hold|t-1: acceptance criteria were not checked against the steps" {
		t.Errorf("watch %q", watch)
	}
	if err := tp.Read(is, `{"steps":[]}`); err == nil || len(tp.Steps["t-1"]) != 1 {
		t.Errorf("an answer without steps replaced them: %v, %v", err, tp.Steps["t-1"])
	}
}

func TestOnlySavedTopicsAreWritten(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	if ts, err := Load(); err != nil || ts != nil {
		t.Fatalf("no file: %v, %v", ts, err)
	}
	if err := Save([]*Topic{{Name: "kept", Saved: true, Beads: []string{"t-1"}}, {Name: "gone"}}); err != nil {
		t.Fatal(err)
	}
	ts, err := Load()
	if err != nil || len(ts) != 1 || ts[0].Name != "kept" || !ts[0].Saved || len(ts[0].Beads) != 1 {
		t.Errorf("read back %+v, %v", ts, err)
	}
}

func TestPickOffersWhatDoesNotFitAsMaybe(t *testing.T) {
	var cands []Candidate
	var ids []string
	for i := range maxBeads + 2 {
		id := fmt.Sprintf("t-%d", i)
		cands, ids = append(cands, Candidate{ID: id}), append(ids, `"`+id+`"`)
	}
	tp := &Topic{}
	if err := tp.Pick(cands, `{"in":[`+strings.Join(ids, ",")+`]}`); err != nil {
		t.Fatal(err)
	}
	if len(tp.Beads) != maxBeads || len(tp.Maybe) != 2 {
		t.Errorf("%d beads and %d maybe, want %d and 2", len(tp.Beads), len(tp.Maybe), maxBeads)
	}
}

func TestJoinAddsMeaningBehindTheWordMatches(t *testing.T) {
	var pool []Candidate
	var words []string
	for i := range byWords + 5 {
		words = append(words, fmt.Sprintf("w%d", i))
		pool = append(pool, Candidate{ID: words[i]})
	}
	pool = append(pool, Candidate{ID: "meant"})
	var got []string
	for _, c := range Join(pool, append([]string{"elsewhere"}, words...), []string{"w3", "meant"}) {
		got = append(got, c.ID)
	}
	if want := append(slices.Clone(words[:byWords]), "meant"); !slices.Equal(got, want) {
		t.Errorf("joined %v, want %v", got, want)
	}
}

// TestRankLive prints the candidates per ranking for the topics in BT_TOPICS (split by ;) over a bd list --json file.
func TestRankLive(t *testing.T) {
	topics, path := os.Getenv("BT_TOPICS"), os.Getenv("BT_ISSUES")
	if topics == "" || path == "" {
		t.Skip("live ranking: set BT_TOPICS and BT_ISSUES")
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var issues []bd.Issue
	if err := json.Unmarshal(b, &issues); err != nil {
		t.Fatal(err)
	}
	s := bd.NewSnapshot(issues)
	for _, typed := range strings.Split(topics, ";") {
		tp := Parse(typed, Repos(s), Lanes(s))
		pool, start := tp.Pool(s), time.Now()
		ids, err := Meaning(tp.Name, pool)
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("%s in %q: %d beads in %s", tp.Name, tp.Repo, len(pool), time.Since(start))
		for _, c := range Join(pool, nil, ids) {
			t.Logf("   %-18s %-11s %.100s", c.ID, c.status, c.title)
		}
	}
}

func TestLaneTopicFollowsTheLaneNamedNextToLane(t *testing.T) {
	lanes := []string{"bugs", "particode"}
	for typed, want := range map[string]string{"what bugs lane is up to now": "bugs", "lane particode?": "particode", "bugs in the soil": "", "the lane of nobody": ""} {
		if got := Parse(typed, nil, lanes).Lane; got != want {
			t.Errorf("Parse(%q).Lane = %q, want %q", typed, got, want)
		}
	}
	closed := time.Now().Add(-time.Hour)
	old := time.Now().Add(-2 * Recent)
	s := bd.NewSnapshot([]bd.Issue{
		{ID: "t-1", Status: "in_progress", Metadata: []byte(`{"lane":"bugs"}`)},
		{ID: "t-2", Status: "in_progress", Labels: []string{"lane:bugs"}},
		{ID: "t-3", Status: "in_progress", Assignee: "bugs"},
		{ID: "t-4", Status: "in_progress", Assignee: "else"},
		{ID: "t-5", Status: "closed", Assignee: "bugs", ClosedAt: &closed},
		{ID: "t-6", Status: "closed", Assignee: "bugs", ClosedAt: &old},
	})
	if got := Lanes(s); !slices.Equal(got, []string{"bugs"}) {
		t.Errorf("lanes %v", got)
	}
	tp := &Topic{Lane: "bugs", Dropped: []string{"t-2"}, Added: []string{"t-4"}}
	if got := tp.LaneBeads(s); !slices.Equal(got, []string{"t-1", "t-3", "t-4"}) {
		t.Errorf("lane beads %v", got)
	}
	if !ClosedLately(s.ByID["t-5"], "bugs", time.Now()) || ClosedLately(s.ByID["t-6"], "bugs", time.Now()) {
		t.Error("closed lately is off")
	}
}
