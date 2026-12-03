package ui

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/FoamScience/beads-tui/internal/bd"
	"golang.org/x/sys/unix"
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

func TestOrchLaneGaps(t *testing.T) {
	dir := t.TempDir()
	lane := func(name string, beads ...string) string {
		d := filepath.Join(dir, name)
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(d, "sessions"), []byte(strings.Join(beads, "\n")+"\n\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(d, "lock"), nil, 0o644); err != nil {
			t.Fatal(err)
		}
		return filepath.Join(d, "lock")
	}
	watchedLock := lane("watched", "t-1")
	deadLock := lane("dead", "t-2", "t-3", "t-6", "t-gone", "t-9", "t-10")
	lane("between", "t-11")
	posixLock := lane("posix", "t-12")
	old := time.Now().Add(-time.Hour)
	for _, l := range []string{deadLock, posixLock} {
		if err := os.Chtimes(l, old, old); err != nil {
			t.Fatal(err)
		}
	}
	lockLine := func(n int, kind string, waiter bool, lock string) string {
		var st syscall.Stat_t
		if err := syscall.Stat(lock, &st); err != nil {
			t.Fatal(err)
		}
		arrow := ""
		if waiter {
			arrow = "-> "
		}
		return fmt.Sprintf("%d: %s%s  ADVISORY  WRITE 4242 %02x:%02x:%d 0 EOF", n, arrow, kind,
			unix.Major(uint64(st.Dev)), unix.Minor(uint64(st.Dev)), st.Ino)
	}
	locks := filepath.Join(dir, "locks")
	body := strings.Join([]string{"1: POSIX  ADVISORY  WRITE 1 00:1c:1 0 EOF", lockLine(2, "FLOCK", false, watchedLock),
		lockLine(2, "FLOCK", true, deadLock), lockLine(3, "POSIX", false, posixLock), lockLine(4, "OFDLCK", false, posixLock)}, "\n")
	if err := os.WriteFile(locks, []byte(body+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	orch := readOrchLanes(dir, heldLocks(locks), time.Now(), 20*time.Minute)
	if !orch["watched"].watched || orch["dead"].watched || !orch["between"].watched || orch["posix"].watched || len(orch["dead"].beads) != 6 {
		t.Fatalf("lanes %+v", orch)
	}
	if all := readOrchLanes(dir, heldLocks(filepath.Join(dir, "no-proc-locks")), time.Now(), 20*time.Minute); !all["dead"].watched {
		t.Errorf("unreadable locks must not flag a lane: %+v", all)
	}

	now := time.Now()
	lanes := func(name string) []byte { return []byte(`{"lane":"` + name + `"}`) }
	issues := []bd.Issue{
		{ID: "t-1", Title: "listed, watched", IssueType: "task", Status: "in_progress", UpdatedAt: now, Metadata: lanes("watched")},
		{ID: "t-2", Title: "listed, unwatched", IssueType: "task", Status: "in_progress", UpdatedAt: now},
		{ID: "t-3", Title: "listed, closed", IssueType: "task", Status: "closed", UpdatedAt: now},
		{ID: "t-4", Title: "lane misses it", IssueType: "task", Status: "in_progress", UpdatedAt: now, Metadata: lanes("watched")},
		{ID: "t-5", Title: "lane never ran", IssueType: "task", Status: "in_progress", UpdatedAt: now, Metadata: lanes("nolane")},
		{ID: "t-6", Title: "both", IssueType: "task", Status: "in_progress", UpdatedAt: now, Metadata: lanes("dead")},
		{ID: "t-7", Title: "elsewhere", IssueType: "task", Status: "in_progress", UpdatedAt: now, Labels: []string{"machine:u-other"}, Metadata: lanes("nolane")},
		{ID: "t-8", Title: "open, not started", IssueType: "task", Status: "open", UpdatedAt: now, Metadata: lanes("watched")},
		{ID: "t-9", Title: "listed, parked", IssueType: "task", Status: "deferred", UpdatedAt: now},
		{ID: "t-10", Title: "listed, open", IssueType: "task", Status: "open", UpdatedAt: now},
		{ID: "t-11", Title: "between watchers", IssueType: "task", Status: "in_progress", UpdatedAt: now},
		{ID: "t-12", Title: "posix lock only", IssueType: "task", Status: "in_progress", UpdatedAt: now},
	}
	a := New(bd.Client{Dir: t.TempDir()})
	a.state, a.host = defaultState(), "u-host"
	a.state.Machine = allMachines
	a.Update(tea.WindowSizeMsg{Width: 150, Height: 40})
	a.Update(snapshotMsg{Load: bd.Load{Issues: issues, Full: true}, gen: a.gen})
	a.Update(herdrMsg{panes: map[string]agentPane{}})
	a.Update(lanesMsg{orch: orch})

	got := map[string]string{}
	for _, f := range a.forgotten() {
		if _, dup := got[f.is.ID]; dup {
			t.Errorf("%s listed twice", f.is.ID)
		}
		got[f.is.ID] = f.why
	}
	want := map[string]string{"t-2": "no watcher dead", "t-6": "no watcher dead", "t-12": "no watcher posix", "t-4": "unlisted watched"}
	if len(got) != len(want) {
		t.Errorf("flags %v, want %v", got, want)
	}
	for id, why := range want {
		if got[id] != why {
			t.Errorf("%s: %q, want %q (all: %v)", id, got[id], why, got)
		}
	}
}
