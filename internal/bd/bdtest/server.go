// Package bdtest runs a throwaway dolt sql-server holding bd's tables, for tests of bt's SQL reads.
package bdtest

import (
	"database/sql"
	_ "embed"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/go-sql-driver/mysql"
)

//go:embed schema.sql
var schema string

type Server struct {
	t   testing.TB
	Dir string // the server-mode BEADS_DIR to point a bd.Client at
	DB  *sql.DB
}

// Start serves an empty beads DB from a temp dir, or skips the test when dolt is not installed.
func Start(t testing.TB) *Server {
	t.Helper()
	if _, err := exec.LookPath("dolt"); err != nil {
		t.Skip("dolt not installed")
	}
	root := t.TempDir()
	data, beads := filepath.Join(root, "data"), filepath.Join(root, ".beads")
	for _, d := range []string{filepath.Join(data, "beads"), beads} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	env := append(os.Environ(), "HOME="+root, "DOLT_ROOT_PATH="+root)
	run := func(dir string, args ...string) {
		cmd := exec.Command("dolt", args...)
		cmd.Dir, cmd.Env = dir, env
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("dolt %v: %v\n%s", args, err, out)
		}
	}
	run(root, "config", "--global", "--add", "user.name", "bt")
	run(root, "config", "--global", "--add", "user.email", "bt@local")
	run(filepath.Join(data, "beads"), "init")

	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	l.Close()
	srv := exec.Command("dolt", "sql-server", "--host", "127.0.0.1", "--port", fmt.Sprint(port), "--data-dir", data)
	srv.Dir, srv.Env = data, env
	if err := srv.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { srv.Process.Kill(); srv.Wait() })

	meta := `{"backend":"dolt","database":"dolt","dolt_database":"beads","dolt_mode":"server","dolt_server_host":"127.0.0.1","dolt_server_user":"root"}`
	if err := os.WriteFile(filepath.Join(beads, "metadata.json"), []byte(meta), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(beads, "dolt-server.port"), []byte(fmt.Sprint(port)), 0o644); err != nil {
		t.Fatal(err)
	}

	cfg := mysql.NewConfig()
	cfg.Net, cfg.Addr, cfg.User, cfg.DBName = "tcp", fmt.Sprintf("127.0.0.1:%d", port), "root", "beads"
	cfg.MultiStatements, cfg.ParseTime = true, true
	db, err := sql.Open("mysql", cfg.FormatDSN())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	for deadline := time.Now().Add(30 * time.Second); db.Ping() != nil; time.Sleep(100 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("dolt sql-server did not come up")
		}
	}
	s := &Server{t: t, Dir: beads, DB: db}
	s.Exec(schema)
	s.Commit("schema")
	return s
}

func (s *Server) Exec(q string, args ...any) {
	s.t.Helper()
	if _, err := s.DB.Exec(q, args...); err != nil {
		s.t.Fatalf("%s: %v", q, err)
	}
}

// Issue inserts a row into table (issues or wisps); cols override the defaults for id and title.
func (s *Server) Issue(table, id, title string, cols map[string]any) {
	s.t.Helper()
	row := map[string]any{"id": id, "title": title, "description": "", "design": "", "acceptance_criteria": "", "notes": ""}
	for k, v := range cols {
		row[k] = v
	}
	names := make([]string, 0, len(row))
	for k := range row {
		names = append(names, k)
	}
	sort.Strings(names)
	args := make([]any, len(names))
	for i, k := range names {
		args[i] = row[k]
	}
	s.Exec(fmt.Sprintf("INSERT INTO %s (`%s`) VALUES (?%s)", table, strings.Join(names, "`, `"), strings.Repeat(", ?", len(names)-1)), args...)
}

func (s *Server) Commit(msg string) {
	s.t.Helper()
	s.Exec("CALL DOLT_COMMIT('-Am', ?, '--allow-empty')", msg)
}
