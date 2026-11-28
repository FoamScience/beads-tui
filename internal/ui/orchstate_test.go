package ui

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestHookRecordState(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("ORCH_SESSIONS", dir)
	t.Setenv("STALE_MIN", "")
	if d := orchSessionsDir(); d != dir {
		t.Fatalf("sessions dir %q, want %q", d, dir)
	}
	stale := staleAfter()
	if stale != 20*time.Minute {
		t.Fatalf("default stale %v, want 20m", stale)
	}
	now := time.Date(2026, 11, 28, 21, 0, 0, 0, time.Local)
	ago := func(m int) int64 { return now.Add(-time.Duration(m) * time.Minute).Unix() }
	soon, gone := now.Add(2*time.Hour).Unix(), now.Add(-time.Minute).Unix()

	cases := []struct {
		id, body, status string
		noRecord         bool
		state, ctx, note string // note: staleNote for working-stale, a limitNote substring for usage-limit
		notIn            string // limitNote must not contain it
	}{
		{id: "none", status: "working", noRecord: true, state: "working"},
		{id: "bad", body: `[1,2]`, status: "idle", noRecord: true, state: "idle"},
		{id: "broken", body: `{"event":"PreToolUse",`, status: "working", noRecord: true, state: "working"},
		{id: "null", body: `null`, status: "working", noRecord: true, state: "working"},
		{id: "../escape", status: "working", noRecord: true, state: "working"},
		{id: "stale", body: fmt.Sprintf(`{"event":"PreToolUse","tool":"Bash","at":%d,"ctx":45}`, ago(25)),
			status: "working", state: "working-stale", ctx: "45%", note: "in Bash for 25 min"},
		{id: "stale", status: "idle", state: "idle", ctx: "45%"},
		{id: "quiet", body: fmt.Sprintf(`{"event":"PostToolUse","at":%d}`, ago(30)),
			status: "working", state: "working-stale", ctx: "?", note: "after PostToolUse for 30 min"},
		{id: "noevent", body: fmt.Sprintf(`{"at":%d}`, ago(30)),
			status: "working", state: "working-stale", ctx: "?", note: "after the last hook event for 30 min"},
		{id: "fresh", body: fmt.Sprintf(`{"event":"PreToolUse","tool":"Edit","at":%d,"ctx":12}`, ago(5)),
			status: "working", state: "working", ctx: "12%"},
		{id: "typed", body: fmt.Sprintf(`{"event":"PreToolUse","at":"%d","ctx":"45"}`, ago(30)),
			status: "working", state: "working", ctx: "?"},
		{id: "limit", body: fmt.Sprintf(`{"event":"StopFailure","error":"rate_limit","at":%d,"ctx":80,`+
			`"five_hour":100,"five_hour_resets":%d,"seven_day":40,"seven_day_resets":%d}`, ago(3), soon, soon),
			status: "idle", state: "usage-limit", ctx: "80%", note: "5h 100% resets", notIn: "7d"},
		{id: "expired", body: fmt.Sprintf(`{"event":"StopFailure","error":"rate_limit","at":%d,`+
			`"five_hour":100,"five_hour_resets":%d,"seven_day":40,"seven_day_resets":%d}`, ago(3), gone, soon),
			status: "idle", state: "usage-limit", ctx: "?", note: "7d 40% resets", notIn: "5h"},
		{id: "over", body: fmt.Sprintf(`{"event":"StopFailure","error":"overloaded","at":%d}`, ago(30)),
			status: "idle", state: "idle", ctx: "?"},
	}
	for _, c := range cases {
		if c.body != "" {
			if err := os.WriteFile(filepath.Join(dir, c.id+".json"), []byte(c.body), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		h := readHookRecord(dir, c.id, stale)
		if (h == nil) != c.noRecord {
			t.Errorf("%s: record %+v, want none: %v", c.id, h, c.noRecord)
			continue
		}
		if got := hookState(c.status, h, now); got != c.state {
			t.Errorf("%s/%s: state %q, want %q", c.id, c.status, got, c.state)
		}
		if h == nil {
			continue
		}
		if got := h.ctxLabel(); got != c.ctx {
			t.Errorf("%s: ctx %q, want %q", c.id, got, c.ctx)
		}
		switch c.state {
		case "working-stale":
			if got := h.staleNote(now); got != c.note {
				t.Errorf("%s: stale note %q, want %q", c.id, got, c.note)
			}
		case "usage-limit":
			if got := h.limitNote(now); !strings.Contains(got, c.note) || strings.Contains(got, c.notIn) {
				t.Errorf("%s: limit note %q, want %q without %q", c.id, got, c.note, c.notIn)
			}
		}
	}

	t.Setenv("STALE_MIN", "40")
	if got := hookState("working", readHookRecord(dir, "stale", staleAfter()), now); got != "working" {
		t.Errorf("STALE_MIN=40: %q, want working", got)
	}
}
