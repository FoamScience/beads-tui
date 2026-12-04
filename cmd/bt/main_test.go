package main

import (
	"os"
	"testing"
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
