package ui

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/FoamScience/beads-tui/internal/bd"
	"golang.org/x/sys/unix"
)

// hookRecord is a Claude session's record from the orch-state hook (~/.claude/hooks/orch-state.sh in
// dotfiles, which documents the keys), read the way the orchestrate skill's lib.sh session_state reads it.
type hookRecord struct {
	event, tool, err string
	at               time.Time // zero when the record has no hook event yet
	ctx              int       // -1 when unknown
	windows          []limitWindow
	stale            time.Duration // STALE_MIN as it was when the record was read
}

// limitWindow is a rate-limit window the record carries a reset time for.
type limitWindow struct {
	label  string  // 5h or 7d
	used   float64 // -1 when unknown
	resets time.Time
}

// orchSessionsDir is where the hook writes its records, as the hook and lib.sh resolve it; "" when
// there is no home to resolve it under.
func orchSessionsDir() string {
	if d := os.Getenv("ORCH_SESSIONS"); d != "" {
		return d
	}
	if d := os.Getenv("XDG_STATE_HOME"); d != "" {
		return filepath.Join(d, "orch")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".local", "state", "orch")
}

// staleAfter is how long a working session may go without a hook event before it is stale: STALE_MIN
// minutes, with lib.sh's default.
func staleAfter() time.Duration {
	n, err := strconv.Atoi(os.Getenv("STALE_MIN"))
	if err != nil {
		n = 20
	}
	return time.Duration(n) * time.Minute
}

// reSessionID is the session id charset the hook accepts for a record's file name.
var reSessionID = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// readHookRecord reads the hook record of a Claude session; nil when there is none, the id is not one the
// hook would name a file by, or the record is not a JSON object. stale is staleAfter(), read once per scan.
func readHookRecord(dir, id string, stale time.Duration) *hookRecord {
	if dir == "" || !reSessionID.MatchString(id) {
		return nil
	}
	b, err := os.ReadFile(filepath.Join(dir, id+".json"))
	if err != nil {
		return nil
	}
	var m map[string]any
	if json.Unmarshal(b, &m) != nil || m == nil {
		return nil
	}
	num := func(k string) (float64, bool) {
		v, ok := m[k].(float64)
		return v, ok
	}
	str := func(k string) string {
		v, _ := m[k].(string)
		return v
	}
	h := &hookRecord{event: str("event"), tool: str("tool"), err: str("error"), ctx: -1, stale: stale}
	if at, ok := num("at"); ok {
		h.at = time.Unix(int64(at), 0)
	}
	if c, ok := num("ctx"); ok {
		h.ctx = int(c)
	}
	for _, k := range [][2]string{{"five_hour", "5h"}, {"seven_day", "7d"}} {
		r, ok := num(k[0] + "_resets")
		if !ok {
			continue
		}
		w := limitWindow{label: k[1], used: -1, resets: time.Unix(int64(r), 0)}
		if u, ok := num(k[0]); ok {
			w.used = u
		}
		h.windows = append(h.windows, w)
	}
	return h
}

// limits are the windows still to reset at now: only those at 95% or more when any is.
func (h *hookRecord) limits(now time.Time) []limitWindow {
	var open, hot []limitWindow
	for _, w := range h.windows {
		if !w.resets.After(now) {
			continue
		}
		open = append(open, w)
		if w.used >= 95 {
			hot = append(hot, w)
		}
	}
	if len(hot) > 0 {
		return hot
	}
	return open
}

// hookState refines a herdr status by the session's hook record: usage-limit when its last turn ended on
// the rate limit, working-stale when herdr says working but no hook event came for STALE_MIN minutes.
// Without a record the herdr status stands alone.
func hookState(status string, h *hookRecord, now time.Time) string {
	switch {
	case h == nil:
		return status
	case h.event == "StopFailure" && h.err == "rate_limit":
		return "usage-limit"
	case status == "working" && !h.at.IsZero() && now.Sub(h.at) >= h.stale:
		return "working-stale"
	}
	return status
}

// ctxLabel is the context % used, or ? when the record carries none.
func (h *hookRecord) ctxLabel() string {
	if h == nil || h.ctx < 0 {
		return "?"
	}
	return fmt.Sprintf("%d%%", h.ctx)
}

// staleNote says where a stale session sits: in the tool it started, or after its last hook event.
func (h *hookRecord) staleNote(now time.Time) string {
	what := "after the last hook event"
	switch {
	case h.tool != "":
		what = "in " + h.tool
	case h.event != "":
		what = "after " + h.event
	}
	return fmt.Sprintf("%s for %d min", what, int(now.Sub(h.at).Minutes()))
}

// limitNote is when the session hit the rate limit and when the windows that matter reset.
func (h *hookRecord) limitNote(now time.Time) string {
	s := "turn ended on the rate limit at " + h.at.Format("15:04")
	var ws []string
	for _, w := range h.limits(now) {
		used := "?%"
		if w.used >= 0 {
			used = fmt.Sprintf("%d%%", int(w.used))
		}
		ws = append(ws, fmt.Sprintf("%s %s resets %s", w.label, used, w.resets.Format("Mon 15:04")))
	}
	if len(ws) > 0 {
		s += "; " + strings.Join(ws, ", ")
	}
	return s
}

// orchLane is an orchestrate lane as its scripts keep it: the beads its sessions file lists, and whether a
// watch.sh holds its lock.
type orchLane struct {
	beads   []string
	watched bool
}

// orchLanesDir is where the orchestrate scripts keep lane state, as lib.sh resolves it; "" when there is no
// home to resolve it under.
func orchLanesDir() string {
	if d := os.Getenv("ORCH_STATE"); d != "" {
		return d
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".cache", "orch", "lanes")
}

// lockKey names a file as /proc/locks does: device major, minor, inode.
type lockKey [3]uint64

// heldLocks are the files a flock is held on, read from a /proc/locks file; nil when it cannot be read.
// Only flocks count, as watch.sh takes one; waiters ("->") hold nothing.
func heldLocks(path string) map[lockKey]bool {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	held := map[lockKey]bool{}
	for _, l := range strings.Split(string(b), "\n") {
		f := strings.Fields(l)
		if len(f) < 6 || f[1] != "FLOCK" {
			continue
		}
		var k lockKey
		if _, err := fmt.Sscanf(f[5], "%x:%x:%d", &k[0], &k[1], &k[2]); err == nil {
			held[k] = true
		}
	}
	return held
}

// watchGrace is how long a lane may go without a watcher after the last one armed: watch.sh exits on every
// event and the orchestrator arms the next once it has dealt with it. WATCH_GRACE_MIN minutes, default 20.
func watchGrace() time.Duration {
	n, err := strconv.Atoi(os.Getenv("WATCH_GRACE_MIN"))
	if err != nil {
		n = 20
	}
	return time.Duration(n) * time.Minute
}

// readOrchLanes reads every lane under dir that has a sessions file. A lane is watched when held has a flock
// on its lock file, when the lock was opened within grace before now (watch.sh truncates it on every arm), or
// when held is nil: nothing tells then, and taking the lock to find out is no option, since watch.sh refuses
// to start while anything holds it even briefly.
func readOrchLanes(dir string, held map[lockKey]bool, now time.Time, grace time.Duration) map[string]orchLane {
	ents, err := os.ReadDir(dir)
	if dir == "" || err != nil {
		return nil
	}
	lanes := map[string]orchLane{}
	for _, e := range ents {
		b, err := os.ReadFile(filepath.Join(dir, e.Name(), "sessions"))
		if !e.IsDir() || err != nil {
			continue
		}
		l := orchLane{beads: strings.Fields(string(b)), watched: held == nil}
		var st syscall.Stat_t
		if !l.watched && syscall.Stat(filepath.Join(dir, e.Name(), "lock"), &st) == nil {
			armed := time.Unix(int64(st.Mtim.Sec), int64(st.Mtim.Nsec))
			l.watched = held[lockKey{uint64(unix.Major(uint64(st.Dev))), uint64(unix.Minor(uint64(st.Dev))), st.Ino}] ||
				now.Sub(armed) < grace
		}
		lanes[e.Name()] = l
	}
	return lanes
}

// orchGaps are this machine's in-progress beads whose receipts an orchestrator would miss: listed by a lane
// no watch.sh has watched for watchGrace (no watcher), or naming in their lane metadata a lane whose sessions
// file does not list them (unlisted). A lane with no state dir is no orchestrate lane, only a label.
func (a *App) orchGaps() []attention {
	moving := func(is *bd.Issue) bool {
		return is != nil && is.Status == "in_progress" && is.OnMachine(a.host) && a.machineMatch(is)
	}
	var out []attention
	for _, name := range slices.Sorted(maps.Keys(a.orch)) {
		if l := a.orch[name]; !l.watched {
			for _, id := range l.beads {
				if is := a.snap.ByID[id]; moving(is) {
					out = append(out, attention{is, "no watcher " + name, 1})
				}
			}
		}
	}
	for _, is := range a.snap.Issues {
		name := metaString(is, "lane")
		if l, ok := a.orch[name]; ok && moving(is) && !slices.Contains(l.beads, is.ID) {
			out = append(out, attention{is, "unlisted " + name, 1})
		}
	}
	return out
}
