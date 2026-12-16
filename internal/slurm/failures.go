package slurm

import (
	"cmp"
	"regexp"
	"slices"
	"strings"
)

var (
	reFailFirst = regexp.MustCompile(`--label[ =]fail-first`)
	reFailName  = regexp.MustCompile(`(?:^|\s)[^\s/]*fail-?first`) // a word of the name, not a directory
	reTrec      = regexp.MustCompile(`(?:^|[\s/])trec run\s`)
	reScene     = regexp.MustCompile(`[A-Za-z0-9_]+\.gd`)
	reCd        = regexp.MustCompile(`^cd [^ ]+ && `)
	reAssign    = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*=`)
	reNumber    = regexp.MustCompile(`^[0-9]+$`)
	reMakeArg   = regexp.MustCompile(`^(?:-[CfoWI]|--directory|--file)$`)
	reRunner    = regexp.MustCompile(`^(?:uv|uvx|python3?|dotnet|node|bun|bash|sh|cargo)$`)
	reRunnerArg = regexp.MustCompile(`^-|^(?:run|python3?)$`)
)

// FailedAsExpected tells whether the job is a failed check that was run to see it fail.
func (j *Job) FailedAsExpected() bool {
	return j.State == Failed && (reFailName.MatchString(j.Name) || reFailFirst.MatchString(j.CommandLine()))
}

// program names what a command runs whatever its arguments, such as "make test" or "bash gate.sh". It
// stands in for the program tspn records, on jobs without one.
func program(name string) string {
	s := strings.TrimSpace(name)
	if at := reTrec.FindStringIndex(s); at != nil {
		_, cmd, ok := strings.Cut(s[at[1]:], " -- ")
		if !ok {
			return s // the name was cut before the command
		}
		s = strings.TrimSpace(cmd)
	}
	base := func(w string) string { return w[strings.LastIndex(w, "/")+1:] }
	w := strings.Fields(s)
	if i := slices.IndexFunc(w, func(w string) bool { return base(w) == "make" }); i >= 0 {
		for i++; i < len(w); i++ {
			switch {
			case reMakeArg.MatchString(w[i]), w[i] == "-j" && i+1 < len(w) && reNumber.MatchString(w[i+1]):
				i++
			case !strings.HasPrefix(w[i], "-") && !strings.Contains(w[i], "="):
				return "make " + w[i]
			}
		}
		return "make"
	}
	if scene := reScene.FindString(s); scene != "" {
		return scene
	}
	w = strings.Fields(reCd.ReplaceAllString(strings.TrimPrefix(s, "bash -c "), ""))
	for len(w) > 0 && (w[0] == "env" || reAssign.MatchString(w[0])) {
		w = w[1:]
	}
	if len(w) == 0 {
		return ""
	}
	b := base(w[0])
	if reRunner.MatchString(b) {
		if i := slices.IndexFunc(w[1:], func(a string) bool { return !reRunnerArg.MatchString(a) }); i >= 0 {
			return b + " " + base(w[1+i])
		}
	}
	return b
}

// Failure is the newest of the failures of one program for one bead.
type Failure struct {
	Job   *Job
	Count int
}

// Failures lists, newest first, the failures after which the same program has not succeeded for the
// same bead, or in the same lane for jobs without one. Checks meant to fail are left out.
func Failures(jobs []*Job) []Failure {
	type key struct{ bead, lane, program string }
	keyOf := func(j *Job) key {
		k := key{bead: j.Link.Bead, program: j.Program}
		if k.bead == "" {
			k.lane = j.Lane
		}
		if k.program == "" {
			k.program = program(j.CommandLine())
		}
		return k
	}
	good := map[key]*Job{}
	for _, j := range jobs {
		if j.State != Completed {
			continue
		}
		if k := keyOf(j); good[k] == nil || j.End.After(good[k].End) {
			good[k] = j
		}
	}
	at := map[key]int{}
	var out []Failure
	for _, j := range jobs {
		if j.State != Failed || j.FailedAsExpected() {
			continue
		}
		k := keyOf(j)
		if good[k] != nil && good[k].End.After(j.End) {
			continue
		}
		i, ok := at[k]
		if !ok {
			i = len(out)
			at[k] = i
			out = append(out, Failure{Job: j})
		}
		out[i].Count++
		if j.End.After(out[i].Job.End) {
			out[i].Job = j
		}
	}
	slices.SortStableFunc(out, func(a, b Failure) int { return cmp.Or(b.Job.End.Compare(a.Job.End), compareIDs(b.Job.ID, a.Job.ID)) })
	return out
}
