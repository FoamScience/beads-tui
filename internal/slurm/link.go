package slurm

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// Link ties a job to the Claude session that queued it and the bead it runs for; either may be empty.
type Link struct {
	Session string
	Bead    string
	Source  string // explicit, workdir or session as tspn recorded it, or Guessed
}

// Guessed marks a bead bt read out of the job's directory or command because tspn recorded no link.
const Guessed = "guess"

// FilesDir is where tspn keeps a job's output, link and usage files.
func FilesDir() string {
	dir := os.Getenv("XDG_STATE_HOME")
	if dir == "" {
		home, _ := os.UserHomeDir()
		dir = filepath.Join(home, ".local", "state")
	}
	return filepath.Join(dir, "tsp-jobs")
}

// File is the path of one of the job's files in dir, such as its ".bead", or "" when the job has none.
// Job ids can restart, so a file older than the job belongs to an earlier one with the same id; a
// requeue resets the submit time, so a restarted job's files are taken as they are.
func (j *Job) File(dir, ext string) string {
	p := filepath.Join(dir, j.ID+ext)
	st, err := os.Stat(p)
	if err != nil || st.Size() == 0 || (j.Restarts == 0 && st.ModTime().Before(j.Submit)) {
		return ""
	}
	return p
}

// ReadRecords fills in the links, programs and commands tspn recorded for the jobs.
func ReadRecords(dir string, jobs []Job) {
	for i := range jobs {
		j := &jobs[i]
		if p := j.File(dir, ".bead"); p != "" {
			b, _ := os.ReadFile(p)
			j.Link, j.Program = parseLink(string(b))
		}
		if p := j.File(dir, ".cmd"); p != "" {
			b, _ := os.ReadFile(p)
			j.Command = cleanLine(strings.Join(strings.Fields(string(b)), " "))
		}
	}
}

func parseLink(s string) (l Link, program string) {
	for line := range strings.Lines(s) {
		k, v, _ := strings.Cut(strings.TrimSpace(line), "=")
		switch k {
		case "session":
			l.Session = v
		case "bead":
			l.Bead = v
		case "source":
			l.Source = v
		case "program":
			program = v
		}
	}
	return l, program
}

var reBeadArg = regexp.MustCompile(`(?:--bead[ =]|\bTSP_BEAD=)(\S+)`)

// Guess links the jobs without a recorded link to a known bead named by a --bead or TSP_BEAD=
// argument in their command, else in their working directory (the deepest one, as in tspn), else
// anywhere in the command.
// prefix is what the DB's bead ids start with, such as "tasks-".
func Guess(jobs []*Job, prefix string, known func(id string) bool) {
	if prefix == "" {
		return
	}
	re := regexp.MustCompile(`(?:^|[^A-Za-z0-9])(` + regexp.QuoteMeta(prefix) + `[a-z0-9]+(?:\.[0-9]+)*)`)
	ids := func(s string) []string {
		var out []string
		for _, m := range re.FindAllStringSubmatch(s, -1) {
			if known(m[1]) {
				out = append(out, m[1])
			}
		}
		return out
	}
	for _, j := range jobs {
		if j.Link != (Link{}) {
			continue
		}
		var explicit []string
		if m := reBeadArg.FindStringSubmatch(j.CommandLine()); m != nil {
			explicit = ids(m[1])
		}
		dir, named := ids(j.WorkDir), ids(j.CommandLine())
		switch {
		case len(explicit) > 0:
			j.Link = Link{Bead: explicit[0], Source: Guessed}
		case len(dir) > 0:
			j.Link = Link{Bead: dir[len(dir)-1], Source: Guessed}
		case len(named) > 0:
			j.Link = Link{Bead: named[0], Source: Guessed}
		}
	}
}
