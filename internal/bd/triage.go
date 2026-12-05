package bd

import (
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"
)

// TriageRule is one hygiene check from the beads workflow rules.
type TriageRule struct {
	ID      string `json:"rule"`
	Name    string `json:"name"`
	Fix     string `json:"fix"` // bd command template; {id} is the issue
	Key     string `json:"-"`   // TUI key that fixes it, if any
	matches func(s *Snapshot, is *Issue) bool
	fix     func(s *Snapshot, is *Issue) string // per-issue command, when the template cannot say it
}

// FixFor is the bd command that fixes is under this rule.
func (r TriageRule) FixFor(s *Snapshot, is *Issue) string {
	if r.fix != nil {
		return r.fix(s, is)
	}
	return strings.ReplaceAll(r.Fix, "{id}", is.ID)
}

var TriageRules = []TriageRule{
	{"no-machine-label", "no machine label", "bd update {id} --add-label machine:<host>", "m", func(s *Snapshot, is *Issue) bool {
		return (is.Status == "open" || is.Status == "in_progress") && is.LabelWithPrefix("machine:") == ""
	}, nil},
	{"root-without-external-ref", "root without external ref", "bd update {id} --external-ref <wl-key>", "x", func(s *Snapshot, is *Issue) bool {
		return is.Parent == "" && !is.Closed() && is.ExternalRef == ""
	}, nil},
	{"root-without-estimate", "root without estimate", "bd update {id} -e <minutes>", "e", func(s *Snapshot, is *Issue) bool {
		return is.Parent == "" && !is.Closed() && is.EstimatedMinutes == 0
	}, nil},
	{"not-under-epic", "not under an epic", "bd update {id} --parent <epic-id>", "", func(s *Snapshot, is *Issue) bool {
		return !is.Closed() && is.IssueType != "epic" && s.Epic(is) == nil
	}, nil},
	{"stale-in-progress", "in progress, idle 3+ days", "bd update {id} --status open|blocked|deferred, or bd close {id}", "s", func(s *Snapshot, is *Issue) bool {
		return is.Status == "in_progress" && time.Since(is.UpdatedAt) > 72*time.Hour
	}, nil},
	{"closable-epic", "epic with every child closed", "bd close {id}", "c", func(s *Snapshot, is *Issue) bool {
		if is.IssueType != "epic" || is.Closed() || len(s.Children[is.ID]) == 0 {
			return false
		}
		for _, c := range s.Children[is.ID] {
			if !c.Closed() {
				return false
			}
		}
		return true
	}, nil},
	{"not-claimed-by-session", "open or in progress, not claimed by a session", "bd update {id} --status in_progress, from the agent session working it", "", func(s *Snapshot, is *Issue) bool {
		return (is.Status == "open" || is.Status == "in_progress") && is.IssueType != "epic" && !is.HasSession()
	}, nil},
	{"repo-task-without-refs", "repo task without code refs", `bd update {id} --metadata '{"refs":[{"repo":"~/repo/x","file":"path","symbol":"Name","line":1}]}'`, "", func(s *Snapshot, is *Issue) bool {
		return is.Status == "in_progress" && is.IssueType != "epic" && is.LabelWithPrefix("repo:") != "" && len(is.Refs()) == 0
	}, nil},
	{"text-claimed-link", "text names a duplicate or successor with no dependency", "bd dep add {id} <id> --type duplicates|supersedes", "F", func(s *Snapshot, is *Issue) bool {
		return len(s.TextClaims(is)) > 0
	}, func(s *Snapshot, is *Issue) string {
		var cmds []string
		for _, c := range s.TextClaims(is) {
			cmds = append(cmds, "bd "+strings.Join(c.Args(is.ID), " "))
		}
		return strings.Join(cmds, " && ")
	}},
	{"child-of-closed-parent", "open or in progress under a closed parent", "bd update {id} --parent <epic-id>, or bd close {id}", "P", func(s *Snapshot, is *Issue) bool {
		return s.ParentGone(is) == "closed"
	}, nil},
	{"child-of-missing-parent", "open or in progress under a parent missing from the database", "bd update {id} --parent <epic-id>, or bd close {id}", "P", func(s *Snapshot, is *Issue) bool {
		return s.ParentGone(is) == "missing"
	}, nil},
}

// ParentGone tells why an open or in-progress bead's parent no longer holds it: "closed", or "missing"
// when no bead read has that id; "" when the parent is live or the bead is not open or in progress.
func (s *Snapshot) ParentGone(is *Issue) string {
	if is.Parent == "" || (is.Status != "open" && is.Status != "in_progress") {
		return ""
	}
	switch p := s.Find(is.Parent); {
	case p == nil:
		return "missing"
	case p.Closed():
		return "closed"
	}
	return ""
}

var (
	claimRe    = regexp.MustCompile("(?i)\\b(duplicate\\s+of|absorbed\\s+by|superseded\\s+by|folded\\s+into)\\s*:?\\s*(?:(?:bead|issue)\\s+)?[`'\"(]?([a-z0-9_][a-z0-9_.-]*)")
	idTokRe    = regexp.MustCompile(`(?i)[a-z0-9_]+-[a-z0-9_.-]*[a-z0-9]`)
	hedgeRe    = regexp.MustCompile(`(?i)n't\b|\b(not|no|never|if|whether|unless|maybe|perhaps|possibly|might|may|could|should|would)\b`)
	sentenceRe = regexp.MustCompile(`[.!?;]\s+`)
)

// TextClaim is a bead named in another bead's text as its canonical copy or successor.
type TextClaim struct {
	Phrase string // lower-cased: duplicate of, absorbed by, superseded by, folded into
	Target string
}

// Args are the bd arguments recording the claim of id as a typed link, without closing anything. bd
// stores the duplicate or superseded bead as the dependent side, as bd duplicate and bd supersede do.
func (c TextClaim) Args(id string) []string {
	typ := "supersedes"
	if c.Phrase == "duplicate of" {
		typ = "duplicates"
	}
	return []string{"dep", "add", id, c.Target, "--type", typ}
}

// TextClaims lists every bead is's text claims as duplicate or successor that no dependency, typed or
// parent-child, links to it either way. Ids must name a known bead whole, case aside; unknown ones,
// a deleted child of a known parent included, are skipped. So are claims that are negated or
// conditional, inside fenced code, a quote line, double quotes or a code span, or whose sentence
// names another bead as the subject.
func (s *Snapshot) TextClaims(is *Issue) []TextClaim {
	var out []TextClaim
	for _, txt := range []string{is.Title, is.Description, is.Design, is.Notes, is.CloseReason} {
		fenced := false
		for _, line := range strings.Split(txt, "\n") {
			trim := strings.TrimSpace(line)
			if strings.HasPrefix(trim, "```") || strings.HasPrefix(trim, "~~~") {
				fenced = !fenced
				continue
			}
			if fenced || strings.HasPrefix(trim, ">") {
				continue
			}
			for _, sent := range sentenceRe.Split(line, -1) {
				prev := 0
				for _, m := range claimRe.FindAllStringSubmatchIndex(sent, -1) {
					lead, seg := sent[:m[0]], sent[prev:m[0]]
					prev = m[1]
					t := s.resolveID(sent[m[4]:m[5]])
					if t == nil || t.ID == is.ID || linked(is, t) || hedgeRe.MatchString(seg) ||
						strings.Count(lead, `"`)%2 == 1 || strings.Count(lead, "`")%2 == 1 || s.namesOther(seg, is) ||
						slices.ContainsFunc(out, func(c TextClaim) bool { return c.Target == t.ID }) {
						continue
					}
					out = append(out, TextClaim{strings.ToLower(strings.Join(strings.Fields(sent[m[2]:m[3]]), " ")), t.ID})
				}
			}
		}
	}
	return out
}

// resolveID finds the bead whose id is tok, trailing sentence punctuation and case aside.
func (s *Snapshot) resolveID(tok string) *Issue {
	tok = strings.TrimRight(tok, ".-_")
	if t := s.Find(tok); t != nil {
		return t
	}
	return s.Find(strings.ToLower(tok))
}

// namesOther tells whether text names a known bead other than is.
func (s *Snapshot) namesOther(text string, is *Issue) bool {
	for _, tok := range idTokRe.FindAllString(text, -1) {
		if t := s.resolveID(tok); t != nil && t.ID != is.ID {
			return true
		}
	}
	return false
}

func linked(a, b *Issue) bool {
	if a.Parent == b.ID || b.Parent == a.ID {
		return true
	}
	to := func(from, to *Issue) bool {
		return slices.ContainsFunc(from.Dependencies, func(d Dependency) bool { return d.DependsOnID == to.ID })
	}
	return to(a, b) || to(b, a)
}

// Hygiene summarises the health of a set of issues; every count past Closed is over the not-closed ones.
type Hygiene struct {
	Total, Closed                                 int
	Open, InProgress, Blocked, Deferred, Pinned   int
	Stale30, Idle14                               int
	NoEstimate, HighPriority, Unassigned, NoDescr int
}

func (h Hygiene) Active() int { return h.Total - h.Closed }

// Measure computes Hygiene over issues as of now. Open issues waiting on a dependency count as
// blocked, as the list glyphs show them. Stale means no update for 30 days, idle for 14; deferred
// and pinned issues are left alone on purpose, so neither counts them.
func (s *Snapshot) Measure(issues []*Issue, now time.Time) Hygiene {
	var h Hygiene
	for _, is := range issues {
		h.Total++
		if is.Closed() {
			h.Closed++
			continue
		}
		switch is.Status {
		case "open":
			if s.IsBlocked(is) {
				h.Blocked++
			} else {
				h.Open++
			}
		case "in_progress":
			h.InProgress++
			if is.Assignee == "" {
				h.Unassigned++
			}
		case "blocked":
			h.Blocked++
		case "deferred":
			h.Deferred++
		case "pinned":
			h.Pinned++
		}
		if idle := now.Sub(is.UpdatedAt); is.Status != "deferred" && is.Status != "pinned" {
			if idle >= 30*24*time.Hour {
				h.Stale30++
			}
			if idle >= 14*24*time.Hour {
				h.Idle14++
			}
		}
		if is.EstimatedMinutes == 0 {
			h.NoEstimate++
		}
		if is.Priority <= 1 {
			h.HighPriority++
		}
		if strings.TrimSpace(is.Description) == "" {
			h.NoDescr++
		}
	}
	return h
}

type TriageResult struct {
	TriageRule
	Issues []*Issue `json:"issues"`
}

// DefaultAgingDays is how old an open bead must be before Aging lists it, unless told otherwise.
const DefaultAgingDays = 14

// Aging lists, one result per priority 1 to 3, the open non-epic beads created before local midnight
// days ago and labelled machine:<machine>, or with any machine label when machine is AllMachines.
// Unlabelled beads are left out. Issues are ordered by id.
func (s *Snapshot) Aging(machine string, days int, now time.Time) []TriageResult {
	y, m, d := now.AddDate(0, 0, -days).Date()
	cutoff := time.Date(y, m, d, 0, 0, 0, 0, now.Location())
	var hits [3][]*Issue
	for _, is := range s.Issues {
		if is.Priority >= 1 && is.Priority <= 3 && is.Status == "open" && is.IssueType != "epic" &&
			is.CreatedAt.Before(cutoff) && labelledFor(is, machine) {
			hits[is.Priority-1] = append(hits[is.Priority-1], is)
		}
	}
	out := make([]TriageResult, 0, len(hits))
	for i, h := range hits {
		sort.SliceStable(h, func(i, j int) bool { return IDLess(h[i].ID, h[j].ID) })
		out = append(out, TriageResult{TriageRule{
			ID:   fmt.Sprintf("aging-p%d", i+1),
			Name: fmt.Sprintf("P%d open, created %dd+ ago", i+1, days),
			Fix:  "bd update {id} --status in_progress|deferred, or bd close {id}",
			Key:  "s",
		}, h})
	}
	return out
}

// labelledFor tells whether is carries machine:<machine>, or any machine label when machine is AllMachines.
func labelledFor(is *Issue, machine string) bool {
	l := is.LabelWithPrefix("machine:")
	return l != "" && (machine == AllMachines || l == machine)
}

// Triage runs every rule; issues inside a rule are ordered by priority, then id.
func (s *Snapshot) Triage() []TriageResult {
	var out []TriageResult
	for _, r := range TriageRules {
		var hits []*Issue
		for _, is := range s.Issues {
			if r.matches(s, is) {
				hits = append(hits, is)
			}
		}
		sort.SliceStable(hits, func(i, j int) bool {
			if hits[i].Priority != hits[j].Priority {
				return hits[i].Priority < hits[j].Priority
			}
			return IDLess(hits[i].ID, hits[j].ID)
		})
		out = append(out, TriageResult{r, hits})
	}
	return out
}
