package bd

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"
)

// TestListMatchesBDLive compares bt's SQL reads (list, comments, memories) with bd's --json output on a server-mode beads dir.
// Point BT_DIFF_BEADS_DIR at a scratch copy served by its own dolt sql-server, never at ~/tasks.
func TestListMatchesBDLive(t *testing.T) {
	dir := os.Getenv("BT_DIFF_BEADS_DIR")
	if dir == "" {
		t.Skip("live diff test: set BT_DIFF_BEADS_DIR to a scratch server-mode .beads dir")
	}
	var want []Issue
	bdJSON(t, dir, &want, "list", "--all", "--limit", "0", "--include-ephemeral", "--include-gates")
	busiest := Issue{}
	for _, is := range want {
		if is.CommentCount > busiest.CommentCount {
			busiest = is
		}
	}
	var wantC []Comment
	if busiest.ID != "" {
		bdJSON(t, dir, &wantC, "comments", busiest.ID)
	}
	var wantM map[string]any
	bdJSON(t, dir, &wantM, "memories")

	t.Setenv("PATH", t.TempDir())
	c := Client{Dir: dir}
	got, err := c.List()
	if err != nil {
		t.Fatal(err)
	}
	if gotC, err := c.Comments(busiest.ID); err != nil || jsonOf(wantC) != jsonOf(gotC) {
		t.Errorf("comments of %s: %v\nbd %s\nbt %s", busiest.ID, err, jsonOf(wantC), jsonOf(gotC))
	}
	gotM, err := c.Memories()
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range wantM {
		if s, ok := v.(string); ok && gotM[k] != s {
			t.Errorf("memory %s differs", k)
		}
		delete(gotM, k)
	}
	if len(gotM) > 0 {
		t.Errorf("bt has %d memories bd does not list", len(gotM))
	}
	if len(got) != len(want) {
		t.Errorf("bt has %d issues, bd %d", len(got), len(want))
	}
	byID := map[string]Issue{}
	for _, is := range got {
		byID[is.ID] = is
	}
	bad := 0
	for _, w := range want {
		g, ok := byID[w.ID]
		if !ok {
			t.Errorf("%s missing from bt", w.ID)
		} else if d := issueDiff(normalize(sortedDeps(w)), normalize(g)); d != "" {
			t.Errorf("%s differs: %s", w.ID, d)
		} else {
			continue
		}
		if bad++; bad > 10 {
			t.Fatal("too many differences")
		}
	}
}

// sortedDeps puts bd's edges, which its JSON_ARRAYAGG leaves unordered, in the order bt promises
// (target, then type), with a comparator of its own so a bug in bt's sort shows.
func sortedDeps(is Issue) Issue {
	is.Dependencies = slices.Clone(is.Dependencies)
	sort.Slice(is.Dependencies, func(i, j int) bool {
		a, b := is.Dependencies[i], is.Dependencies[j]
		return a.DependsOnID+"\x00"+a.Type < b.DependsOnID+"\x00"+b.Type
	})
	return is
}

// normalize drops metadata whitespace, which bd re-marshals.
func normalize(is Issue) Issue {
	if len(is.Metadata) > 0 {
		var v any
		if json.Unmarshal(is.Metadata, &v) == nil {
			is.Metadata, _ = json.Marshal(v)
		}
	}
	return is
}

func issueDiff(want, got Issue) string {
	wv, gv := reflect.ValueOf(want), reflect.ValueOf(got)
	var diffs []string
	for i := range wv.NumField() {
		a, b := wv.Field(i).Interface(), gv.Field(i).Interface()
		if !reflect.DeepEqual(jsonOf(a), jsonOf(b)) {
			diffs = append(diffs, wv.Type().Field(i).Name+": bd "+jsonOf(a)+" bt "+jsonOf(b))
		}
	}
	return strings.Join(diffs, "; ")
}

func jsonOf(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func bdJSON(t *testing.T, dir string, v any, args ...string) {
	t.Helper()
	cmd := exec.Command("bd", append(args, "--json")...)
	cmd.Env = append(os.Environ(), "BEADS_DIR="+dir)
	cmd.Dir = filepath.Dir(dir)
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(out, v); err != nil {
		t.Fatal(err)
	}
}
