package main

import (
	"maps"
	"os"
	"testing"
	"time"

	"github.com/FoamScience/beads-tui/internal/bd"
)

func TestTriageArgs(t *testing.T) {
	host, _ := os.Hostname()
	for _, c := range []struct {
		args    []string
		json    bool
		machine string
		days    int
		bad     bool
	}{
		{nil, false, "all", 14, false},
		{[]string{"--json"}, true, "all", 14, false},
		{[]string{"--machine"}, false, host, 14, false},
		{[]string{"--machine", "--json"}, true, host, 14, false},
		{[]string{"--json", "--machine", "box"}, true, "box", 14, false},
		{[]string{"--machine", "all"}, false, "all", 14, false},
		{[]string{"--aging-days", "7", "--machine"}, false, host, 7, false},
		{[]string{"--aging-days"}, false, "", 0, true},
		{[]string{"--aging-days", "x"}, false, "", 0, true},
		{[]string{"--bogus"}, false, "", 0, true},
	} {
		j, m, d, err := triageArgs(c.args)
		if (err != nil) != c.bad || j != c.json || m != c.machine || d != c.days {
			t.Errorf("%v: got %v %q %d %v", c.args, j, m, d, err)
		}
	}
}

func TestTriageJSONRuleIDs(t *testing.T) {
	s := bd.NewSnapshot([]bd.Issue{
		{ID: "x-a", Status: "open", Description: "superseded by x-b"},
		{ID: "x-b", Status: "open"},
		{ID: "x-c.1", Parent: "x-c", Status: "open"},
	})
	got := map[string]string{}
	for _, r := range triageRules(s, bd.AllMachines, bd.DefaultAgingDays, time.Now()) {
		for _, is := range r.Issues {
			if r.Rule == "text-claimed-link" || r.Rule == "child-of-missing-parent" {
				got[r.Rule] = is.ID + ": " + is.Fix
			}
		}
	}
	want := map[string]string{
		"text-claimed-link":       "x-a: bd dep add x-a x-b --type supersedes",
		"child-of-missing-parent": "x-c.1: bd update x-c.1 --parent <epic-id>, or bd close x-c.1",
	}
	if !maps.Equal(got, want) {
		t.Errorf("got %v want %v", got, want)
	}
}
