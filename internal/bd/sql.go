package bd

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-sql-driver/mysql"
	"gopkg.in/yaml.v3"
)

var (
	dbMu sync.Mutex
	dbs  = map[string]*sql.DB{}
)

// db opens, once per beads dir, the dolt sql-server bd is configured for. bt reads only in server mode.
func (c Client) db() (*sql.DB, error) {
	dbMu.Lock()
	defer dbMu.Unlock()
	if db := dbs[c.Dir]; db != nil {
		return db, nil
	}
	cfg, err := serverConfig(c.Dir)
	if err != nil {
		return nil, err
	}
	db, err := sql.Open("mysql", cfg.FormatDSN())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(4)
	db.SetMaxIdleConns(2)
	db.SetConnMaxIdleTime(time.Minute)
	dbs[c.Dir] = db
	return db, nil
}

const serverModeHint = `set "dolt_mode": "server" in metadata.json (a new DB: bd init --server) and point bd at the server with bd dolt set host|port|database`

// serverConfig resolves the connection like bd: env overrides, then metadata.json, the
// dolt-server.port file and config.yaml's dolt.port.
func serverConfig(dir string) (*mysql.Config, error) {
	var meta struct {
		Mode     string `json:"dolt_mode"`
		Host     string `json:"dolt_server_host"`
		Port     int    `json:"dolt_server_port"`
		User     string `json:"dolt_server_user"`
		Database string `json:"dolt_database"`
	}
	b, err := os.ReadFile(filepath.Join(dir, "metadata.json"))
	if err != nil {
		return nil, fmt.Errorf("bt needs bd in server mode: %w; %s", err, serverModeHint)
	}
	if err := json.Unmarshal(b, &meta); err != nil {
		return nil, fmt.Errorf("%s: %w", filepath.Join(dir, "metadata.json"), err)
	}
	if meta.Mode != "server" {
		return nil, fmt.Errorf("bt needs bd in server mode (a dolt sql-server); %s has dolt_mode %q; %s", dir, meta.Mode, serverModeHint)
	}
	port := 0
	if p, err := strconv.Atoi(os.Getenv("BEADS_DOLT_SERVER_PORT")); err == nil {
		port = p
	} else if b, err := os.ReadFile(filepath.Join(dir, "dolt-server.port")); err == nil {
		port, _ = strconv.Atoi(strings.TrimSpace(string(b)))
	}
	if port == 0 {
		var y struct {
			Dolt struct {
				Port int `yaml:"port"`
			} `yaml:"dolt"`
		}
		if b, err := os.ReadFile(filepath.Join(dir, "config.yaml")); err == nil && yaml.Unmarshal(b, &y) == nil {
			port = y.Dolt.Port
		}
	}
	port = cmp.Or(port, meta.Port)
	if port == 0 {
		return nil, fmt.Errorf("no dolt sql-server port for %s (BEADS_DOLT_SERVER_PORT, dolt-server.port, config.yaml dolt.port or metadata.json dolt_server_port)", dir)
	}
	cfg := mysql.NewConfig()
	cfg.Net = "tcp"
	cfg.Addr = fmt.Sprintf("%s:%d", cmp.Or(os.Getenv("BEADS_DOLT_SERVER_HOST"), meta.Host, "127.0.0.1"), port)
	cfg.User = cmp.Or(os.Getenv("BEADS_DOLT_SERVER_USER"), meta.User, "root")
	cfg.Passwd = os.Getenv("BEADS_DOLT_PASSWORD")
	cfg.DBName = cmp.Or(os.Getenv("BEADS_DOLT_SERVER_DATABASE"), meta.Database)
	cfg.ParseTime, cfg.Loc = true, time.UTC
	cfg.InterpolateParams = true // dolt rejects placeholders in table functions such as DOLT_DIFF
	cfg.Timeout = 5 * time.Second
	if cfg.DBName == "" {
		return nil, fmt.Errorf("%s names no dolt_database", filepath.Join(dir, "metadata.json"))
	}
	return cfg, nil
}

// Load is one consistent read: the whole DB, or what changed since a previous Load's Head.
type Load struct {
	Issues []Issue
	Gone   []string // ids the delta found changed but no longer listed: deleted, or turned into templates
	Full   bool
	Stamp  string // working set hash; it moves on every write, committed or not
	Head   string // the HEAD commit read; the next delta diffs from it
}

type tables struct{ main, labels, deps, comments string }

var (
	issueTables = tables{"issues", "labels", "dependencies", "comments"}
	wispTables  = tables{"wisps", "wisp_labels", "wisp_dependencies", "wisp_comments"}
)

// List reads every issue as bd list --all --include-ephemeral --include-gates does.
func (c Client) List() ([]Issue, error) {
	l, err := c.Load("", "")
	return l.Issues, err
}

// Load reads the whole DB when since is empty, else only the issues whose rows changed between the
// commit since and the working set, nothing when the working set is still at stamp. A since the
// server cannot resolve (history rewritten, another DB) falls back to a full read.
func (c Client) Load(since, stamp string) (Load, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	var out Load
	err := c.readTx(ctx, func(tx *sql.Tx, have map[string]bool) error {
		if err := tx.QueryRowContext(ctx, "SELECT DOLT_HASHOF_DB(), HASHOF('HEAD')").Scan(&out.Stamp, &out.Head); err != nil {
			return err
		}
		if since != "" && out.Stamp == stamp {
			return nil
		}
		ids, full, err := changedSince(ctx, tx, have, since)
		if err != nil {
			return err
		}
		out.Full = full
		if !out.Full && len(ids) == 0 {
			return nil
		}
		if out.Issues, err = listIssues(ctx, tx, have, ids); err != nil {
			return err
		}
		if out.Full {
			slices.SortStableFunc(out.Issues, listOrder)
		} else {
			out.Gone = unlisted(ids, out.Issues)
		}
		return nil
	})
	return out, err
}

// changedSince returns the ids whose rows changed since the commit since, or full for a full read:
// since empty, or a ref the server does not know (history rewritten, another DB).
func changedSince(ctx context.Context, tx *sql.Tx, have map[string]bool, since string) (ids []string, full bool, err error) {
	if since == "" {
		return nil, true, nil
	}
	var h string
	if err := tx.QueryRowContext(ctx, "SELECT HASHOF(?)", since).Scan(&h); err != nil {
		var me *mysql.MySQLError
		if errors.As(err, &me) && strings.Contains(me.Message, "invalid ref spec") {
			return nil, true, nil
		}
		return nil, false, err
	}
	if ids, err = changedIDs(ctx, tx, have, since); err != nil {
		return nil, false, fmt.Errorf("changes since %s: %w", since, err)
	}
	return ids, false, nil
}

func unlisted(ids []string, listed []Issue) []string {
	in := map[string]bool{}
	for _, x := range listed {
		in[x.ID] = true
	}
	var out []string
	for _, id := range ids {
		if !in[id] {
			out = append(out, id)
		}
	}
	return out
}

// readTx runs read in one transaction, so every query sees the same snapshot, with the set of tables
// the DB has: wisp tables are optional in bd's schema.
func (c Client) readTx(ctx context.Context, read func(*sql.Tx, map[string]bool) error) error {
	db, err := c.db()
	if err != nil {
		return err
	}
	if err := c.inTx(ctx, db, read); err != nil {
		return serverErr(err)
	}
	return nil
}

func (c Client) inTx(ctx context.Context, db *sql.DB, read func(*sql.Tx, map[string]bool) error) error {
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx, "SELECT table_name FROM information_schema.tables WHERE table_schema = DATABASE()")
	if err != nil {
		return err
	}
	have := map[string]bool{}
	for rows.Next() {
		var t string
		if err := rows.Scan(&t); err != nil {
			rows.Close()
			return err
		}
		have[t] = true
	}
	if err := rows.Close(); err != nil {
		return err
	}
	return read(tx, have)
}

// diffKeys are the columns naming the issues a changed row shows on: its own, and for edges the
// target too, whose dependent count moves.
var diffKeys = map[string][]string{
	"issues": {"id"}, "wisps": {"id"},
	"labels": {"issue_id"}, "wisp_labels": {"issue_id"},
	"comments": {"issue_id"}, "wisp_comments": {"issue_id"},
	"dependencies":      {"issue_id", "depends_on_issue_id", "depends_on_wisp_id"},
	"wisp_dependencies": {"issue_id", "depends_on_issue_id", "depends_on_wisp_id"},
}

func changedIDs(ctx context.Context, tx *sql.Tx, have map[string]bool, since string) ([]string, error) {
	seen := map[string]bool{}
	var ids []string
	for _, t := range []string{"issues", "labels", "dependencies", "comments", "wisps", "wisp_labels", "wisp_dependencies", "wisp_comments"} {
		if !have[t] {
			continue
		}
		var cols []string
		for _, k := range diffKeys[t] {
			cols = append(cols, "from_"+k, "to_"+k)
		}
		rows, err := tx.QueryContext(ctx, fmt.Sprintf("SELECT %s FROM DOLT_DIFF(?, 'WORKING', '%s')", strings.Join(cols, ", "), t), since)
		if err != nil {
			return nil, err
		}
		vals := make([]sql.NullString, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		for rows.Next() {
			if err := rows.Scan(ptrs...); err != nil {
				rows.Close()
				return nil, err
			}
			for _, v := range vals {
				if v.Valid && v.String != "" && !seen[v.String] {
					seen[v.String] = true
					ids = append(ids, v.String)
				}
			}
		}
		if err := rows.Close(); err != nil {
			return nil, err
		}
	}
	return ids, nil
}

const depTarget = "COALESCE(depends_on_issue_id, depends_on_wisp_id, depends_on_external)"

// listSQL is bd's list query (sqlbuild.SearchCountsSQL) cut to the columns bt reads; ids, when
// given, narrow every subquery to them.
func listSQL(t tables, wispDeps bool, ids []string) (string, []any) {
	var in string
	var args []any
	if len(ids) > 0 {
		in = "?" + strings.Repeat(",?", len(ids)-1)
	}
	where := func(prefix, col string) string {
		if in == "" {
			return ""
		}
		return fmt.Sprintf(" %s %s IN (%s)", prefix, col, in)
	}
	use := func() {
		for _, id := range ids {
			args = append(args, id)
		}
	}
	rc := fmt.Sprintf("SELECT %s AS dep_id FROM dependencies WHERE type = 'blocks'%s", depTarget, where("AND", depTarget))
	if wispDeps {
		rc += fmt.Sprintf(" UNION ALL SELECT %s AS dep_id FROM wisp_dependencies WHERE type = 'blocks'%s", depTarget, where("AND", depTarget))
	}
	q := fmt.Sprintf(`SELECT i.id, i.title, i.description, i.design, i.acceptance_criteria, i.notes, i.status, i.priority,
	i.issue_type, i.owner, i.assignee, i.created_by, i.external_ref, i.estimated_minutes, i.close_reason, i.ephemeral,
	i.await_type, i.await_id, i.timeout_ns, i.waiters, i.created_at, i.updated_at, i.started_at, i.closed_at,
	i.defer_until, i.due_at, CAST(i.metadata AS CHAR),
	l.labels_json, COALESCE(dc.cnt, 0), COALESCE(rc.cnt, 0), COALESCE(cc.cnt, 0), pc.parent_id, d.deps_json
FROM (SELECT i.* FROM %[1]s i WHERE issue_type NOT IN ('agent','role','message') AND (is_template = 0 OR is_template IS NULL)%[3]s) i
LEFT JOIN (SELECT issue_id, JSON_ARRAYAGG(label) AS labels_json FROM %[2]s%[4]s GROUP BY issue_id) l ON l.issue_id = i.id
LEFT JOIN (SELECT issue_id, COUNT(*) AS cnt FROM %[5]s WHERE type = 'blocks'%[6]s GROUP BY issue_id) dc ON dc.issue_id = i.id
LEFT JOIN (SELECT dep_id, COUNT(*) AS cnt FROM (%[7]s) all_blockers GROUP BY dep_id) rc ON rc.dep_id = i.id
LEFT JOIN (SELECT issue_id, COUNT(*) AS cnt FROM %[8]s%[4]s GROUP BY issue_id) cc ON cc.issue_id = i.id
LEFT JOIN (SELECT issue_id, MIN(%[9]s) AS parent_id FROM %[5]s WHERE type = 'parent-child'%[6]s GROUP BY issue_id) pc ON pc.issue_id = i.id
LEFT JOIN (SELECT issue_id, JSON_ARRAYAGG(JSON_OBJECT('issue_id', issue_id, 'depends_on_id', %[9]s, 'type', type,
	'created_at', DATE_FORMAT(created_at, '%%Y-%%m-%%dT%%H:%%i:%%sZ'))) AS deps_json FROM %[5]s%[4]s GROUP BY issue_id) d ON d.issue_id = i.id`,
		t.main, t.labels, where("AND", "i.id"), where("WHERE", "issue_id"), t.deps, where("AND", "issue_id"), rc, t.comments, depTarget)
	// one id list per IN: driver, labels, dc, rc (one or two legs), cc, pc, deps
	n := 7
	if wispDeps {
		n++
	}
	for range n {
		use()
	}
	return q, args
}

func listIssues(ctx context.Context, tx *sql.Tx, have map[string]bool, ids []string) ([]Issue, error) {
	var out []Issue
	for _, t := range []tables{issueTables, wispTables} {
		if !have[t.main] {
			continue
		}
		q, args := listSQL(t, have["wisp_dependencies"], ids)
		is, err := scanIssues(ctx, tx, q, args)
		if err != nil {
			return nil, fmt.Errorf("list %s: %w", t.main, err)
		}
		out = append(out, is...)
	}
	return out, nil
}

func scanIssues(ctx context.Context, tx *sql.Tx, q string, args []any) ([]Issue, error) {
	rows, err := tx.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Issue
	for rows.Next() {
		var is Issue
		var owner, assignee, createdBy, extRef, closeReason, awaitType, awaitID, waiters, metadata, labels, parent, deps sql.NullString
		var est, timeout, ephemeral sql.NullInt64
		var started, closed, deferUntil, due sql.NullTime
		if err := rows.Scan(&is.ID, &is.Title, &is.Description, &is.Design, &is.AcceptanceCriteria, &is.Notes, &is.Status,
			&is.Priority, &is.IssueType, &owner, &assignee, &createdBy, &extRef, &est, &closeReason, &ephemeral,
			&awaitType, &awaitID, &timeout, &waiters, &is.CreatedAt, &is.UpdatedAt, &started, &closed, &deferUntil, &due, &metadata,
			&labels, &is.DependencyCount, &is.DependentCount, &is.CommentCount, &parent, &deps); err != nil {
			return nil, err
		}
		is.Owner, is.Assignee, is.ExternalRef, is.CloseReason = owner.String, assignee.String, extRef.String, closeReason.String
		is.AwaitType, is.AwaitID, is.Parent, is.CreatedBy = awaitType.String, awaitID.String, parent.String, createdBy.String
		is.Ephemeral = ephemeral.Int64 != 0
		is.EstimatedMinutes, is.Timeout = int(est.Int64), Timeout(timeout.Int64)
		is.StartedAt, is.ClosedAt, is.DeferUntil, is.DueAt = timePtr(started), timePtr(closed), timePtr(deferUntil), timePtr(due)
		if m := metadata.String; m != "" && m != "{}" {
			is.Metadata = json.RawMessage(m)
		}
		if waiters.String != "" {
			if err := json.Unmarshal([]byte(waiters.String), &is.Waiters); err != nil {
				return nil, fmt.Errorf("%s waiters: %w", is.ID, err)
			}
		}
		if labels.String != "" {
			if err := json.Unmarshal([]byte(labels.String), &is.Labels); err != nil {
				return nil, fmt.Errorf("%s labels: %w", is.ID, err)
			}
			sort.Strings(is.Labels)
		}
		if deps.String != "" {
			if err := json.Unmarshal([]byte(deps.String), &is.Dependencies); err != nil {
				return nil, fmt.Errorf("%s dependencies: %w", is.ID, err)
			}
			sortDeps(is.Dependencies)
		}
		out = append(out, is)
	}
	return out, rows.Err()
}

// sortDeps orders edges like bd's per-issue dependency reads, by target then type: JSON_ARRAYAGG has no order.
func sortDeps(ds []Dependency) {
	slices.SortFunc(ds, func(a, b Dependency) int {
		return cmp.Or(strings.Compare(a.DependsOnID, b.DependsOnID), strings.Compare(a.Type, b.Type))
	})
}

func timePtr(t sql.NullTime) *time.Time {
	if !t.Valid {
		return nil
	}
	return &t.Time
}

// listOrder is a full Load's order: issues before wisps, each by priority, newest first, then id.
func listOrder(a, b Issue) int {
	if a.Ephemeral != b.Ephemeral {
		if a.Ephemeral {
			return 1
		}
		return -1
	}
	return cmp.Or(cmp.Compare(a.Priority, b.Priority), b.CreatedAt.Compare(a.CreatedAt), strings.Compare(a.ID, b.ID))
}

// Merge returns a new list in a full Load's order: base with each issue in delta replacing its
// namesake, new ones added, and the gone ones dropped.
func Merge(base, delta []Issue, gone []string) []Issue {
	drop := map[string]bool{}
	for _, id := range gone {
		drop[id] = true
	}
	at := make(map[string]int, len(base))
	out := make([]Issue, 0, len(base)+len(delta))
	for _, is := range base {
		if !drop[is.ID] {
			at[is.ID] = len(out)
			out = append(out, is)
		}
	}
	for _, is := range delta {
		if i, ok := at[is.ID]; ok {
			out[i] = is
		} else {
			at[is.ID] = len(out)
			out = append(out, is)
		}
	}
	slices.SortStableFunc(out, listOrder)
	return out
}

func (c Client) Show(id string) (Issue, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	var is []Issue
	err := c.readTx(ctx, func(tx *sql.Tx, have map[string]bool) error {
		var err error
		is, err = listIssues(ctx, tx, have, []string{id})
		return err
	})
	if err != nil {
		return Issue{}, err
	}
	if len(is) == 0 {
		return Issue{}, errors.New("no issue " + id)
	}
	return is[0], nil
}

func (c Client) Comments(id string) ([]Comment, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	var out []Comment
	err := c.readTx(ctx, func(tx *sql.Tx, have map[string]bool) error {
		q := "SELECT id, author, text, created_at FROM comments WHERE issue_id = ?"
		args := []any{id}
		if have["wisp_comments"] {
			q += " UNION ALL SELECT id, author, text, created_at FROM wisp_comments WHERE issue_id = ?"
			args = append(args, id)
		}
		rows, err := tx.QueryContext(ctx, "SELECT * FROM ("+q+") c ORDER BY created_at ASC, id ASC", args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var cm Comment
			if err := rows.Scan(&cm.ID, &cm.Author, &cm.Text, &cm.CreatedAt); err != nil {
				return err
			}
			out = append(out, cm)
		}
		return rows.Err()
	})
	return out, err
}

const memoryPrefix = "kv.memory."

// Memories returns the bd remember store, key to content.
func (c Client) Memories() (map[string]string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	out := map[string]string{}
	err := c.readTx(ctx, func(tx *sql.Tx, _ map[string]bool) error {
		rows, err := tx.QueryContext(ctx, "SELECT `key`, value FROM config WHERE `key` LIKE ?", memoryPrefix+"%")
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var k, v string
			if err := rows.Scan(&k, &v); err != nil {
				return err
			}
			out[strings.TrimPrefix(k, memoryPrefix)] = v
		}
		return rows.Err()
	})
	return out, err
}

// ChangeStamp is the working set hash, which every write moves.
func (c Client) ChangeStamp() (string, error) {
	db, err := c.db()
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var s string
	if err := db.QueryRowContext(ctx, "SELECT DOLT_HASHOF_DB()").Scan(&s); err != nil {
		return "", serverErr(err)
	}
	return s, nil
}

// serverErr names the fix when the server cannot be reached at all.
func serverErr(err error) error {
	var ne *net.OpError
	if errors.As(err, &ne) {
		return fmt.Errorf("beads sql-server unreachable at %s: start the dolt sql-server bd is configured for (e.g. bd dolt start): %w", ne.Addr, err)
	}
	return fmt.Errorf("beads sql-server: %w", err)
}
