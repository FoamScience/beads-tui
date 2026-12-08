// Package bd reads the beads DB over SQL from the dolt sql-server bd runs on, and writes through bd subcommands.
package bd

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

type Dependency struct {
	IssueID     string    `json:"issue_id"`
	DependsOnID string    `json:"depends_on_id"`
	Type        string    `json:"type"`
	CreatedAt   time.Time `json:"created_at"`
}

type Ref struct {
	Repo    string `json:"repo"`
	File    string `json:"file"`
	Symbol  string `json:"symbol"`
	Pattern string `json:"pattern"`
	Line    int    `json:"line"`
}

type Issue struct {
	ID                 string          `json:"id"`
	Title              string          `json:"title"`
	Description        string          `json:"description"`
	Design             string          `json:"design"`
	AcceptanceCriteria string          `json:"acceptance_criteria"`
	Notes              string          `json:"notes"`
	Status             string          `json:"status"`
	Priority           int             `json:"priority"`
	IssueType          string          `json:"issue_type"`
	Owner              string          `json:"owner"`
	Assignee           string          `json:"assignee"`
	CreatedBy          string          `json:"created_by"`
	Labels             []string        `json:"labels"`
	Parent             string          `json:"parent"`
	ExternalRef        string          `json:"external_ref"`
	EstimatedMinutes   int             `json:"estimated_minutes"`
	CloseReason        string          `json:"close_reason"`
	Ephemeral          bool            `json:"ephemeral"`
	AwaitType          string          `json:"await_type"`
	AwaitID            string          `json:"await_id"`
	Timeout            Timeout         `json:"timeout"`
	Waiters            []string        `json:"waiters"`
	CreatedAt          time.Time       `json:"created_at"`
	UpdatedAt          time.Time       `json:"updated_at"`
	StartedAt          *time.Time      `json:"started_at"`
	ClosedAt           *time.Time      `json:"closed_at"`
	DeferUntil         *time.Time      `json:"defer_until"`
	DueAt              *time.Time      `json:"due_at"`
	Dependencies       []Dependency    `json:"dependencies"`
	DependencyCount    int             `json:"dependency_count"`
	DependentCount     int             `json:"dependent_count"`
	CommentCount       int             `json:"comment_count"`
	Metadata           json.RawMessage `json:"metadata"`
}

// Timeout is a gate's timeout. bd 1.3.4 emits integer nanoseconds or null; a duration string is
// read too, and anything else decodes to zero rather than failing the whole snapshot.
type Timeout time.Duration

func (t Timeout) Duration() time.Duration { return time.Duration(t) }

func (t *Timeout) UnmarshalJSON(b []byte) error {
	var n int64
	if json.Unmarshal(b, &n) == nil {
		*t = Timeout(n)
		return nil
	}
	var s string
	if json.Unmarshal(b, &s) == nil {
		d, _ := time.ParseDuration(s)
		*t = Timeout(d)
		return nil
	}
	*t = 0
	return nil
}

type Comment struct {
	ID        string    `json:"id"`
	Author    string    `json:"author"`
	Text      string    `json:"text"`
	CreatedAt time.Time `json:"created_at"`
}

func (i *Issue) Refs() []Ref {
	var m struct {
		Refs []Ref `json:"refs"`
	}
	if len(i.Metadata) == 0 || json.Unmarshal(i.Metadata, &m) != nil {
		return nil
	}
	return m.Refs
}

// HasSession reports whether an agent session was recorded on the issue by the herdr-bd-sessions hook.
func (i *Issue) HasSession() bool {
	var m map[string]json.RawMessage
	if len(i.Metadata) == 0 || json.Unmarshal(i.Metadata, &m) != nil {
		return false
	}
	for k := range m {
		if strings.HasPrefix(k, "claude_session.") {
			return true
		}
	}
	return false
}

func (i *Issue) HasLabel(l string) bool {
	for _, x := range i.Labels {
		if x == l {
			return true
		}
	}
	return false
}

func (i *Issue) LabelWithPrefix(p string) string {
	for _, x := range i.Labels {
		if strings.HasPrefix(x, p) {
			return strings.TrimPrefix(x, p)
		}
	}
	return ""
}

const AllMachines = "all"

// OnMachine reports whether the issue belongs to host m: labelled machine:m, or not labelled
// for any machine, since those belong to nobody and so show everywhere. AllMachines matches every issue.
func (i *Issue) OnMachine(m string) bool {
	l := i.LabelWithPrefix("machine:")
	return m == AllMachines || l == m || l == ""
}

func (i *Issue) Closed() bool { return i.Status == "closed" }

type Client struct {
	Dir string // BEADS_DIR
}

func NewClient() Client {
	dir := os.Getenv("BEADS_DIR")
	if dir == "" {
		home, _ := os.UserHomeDir()
		dir = filepath.Join(home, "tasks", ".beads")
	}
	return Client{Dir: dir}
}

// Run executes bd and returns stdout; the error carries bd's last stderr line.
func (c Client) Run(ctx context.Context, args ...string) ([]byte, error) {
	return c.run(ctx, "", args...)
}

// ExecInput runs a write that reads its payload from stdin (e.g. update --body-file -).
func (c Client) ExecInput(input string, args ...string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	_, err := c.run(ctx, input, args...)
	return err
}

func (c Client) run(ctx context.Context, input string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "bd", args...)
	if input != "" {
		cmd.Stdin = strings.NewReader(input)
	}
	cmd.Env = append(os.Environ(), "BEADS_DIR="+c.Dir)
	cmd.Dir = filepath.Dir(c.Dir)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		msg := lastLine(stderr.String())
		if msg == "" {
			msg = lastLine(stdout.String())
		}
		if msg == "" {
			msg = err.Error()
		}
		return nil, fmt.Errorf("bd %s: %s", args[0], msg)
	}
	return stdout.Bytes(), nil
}

func (c Client) Exec(args ...string) error {
	_, err := c.Output(args...)
	return err
}

// Output runs a bd command with the default write timeout.
func (c Client) Output(args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	return c.Run(ctx, args...)
}

func (c Client) runJSON(v any, args ...string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	out, err := c.Run(ctx, append(args, "--json")...)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(out, v); err != nil {
		return fmt.Errorf("bd %s: bad json: %w", args[0], err)
	}
	return nil
}

func lastLine(s string) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	return strings.TrimSpace(lines[len(lines)-1])
}
