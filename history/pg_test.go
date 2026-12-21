package history

import (
	"database/sql"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"sort"
	"strconv"
	"sync/atomic"
	"testing"
)

// A throwaway PostgreSQL for the tests: started once, one database per test.
// Skipped where no PostgreSQL server binaries are installed (set
// HISTORY_PG_BIN to their directory if they aren't under /usr/lib/postgresql).

var (
	pgSocketDir string
	pgBin       string
	pgAsUser    []string // runuser prefix when the tests run as root
	pgDBs       atomic.Int64
)

func TestMain(m *testing.M) {
	stop, err := startPostgres()
	if err != nil {
		if os.Getenv("HISTORY_PG_REQUIRED") != "" {
			fmt.Fprintln(os.Stderr, "history tests: PostgreSQL required but not started:", err)
			os.Exit(1)
		}
		fmt.Fprintln(os.Stderr, "history tests: no PostgreSQL, database tests skip:", err)
	}
	code := m.Run()
	if stop != nil {
		stop()
	}
	os.Exit(code)
}

func findPGBin() string {
	if d := os.Getenv("HISTORY_PG_BIN"); d != "" {
		return d
	}
	matches, _ := filepath.Glob("/usr/lib/postgresql/*/bin/initdb")
	sort.Strings(matches)
	if len(matches) == 0 {
		if p, err := exec.LookPath("initdb"); err == nil {
			return filepath.Dir(p)
		}
		return ""
	}
	return filepath.Dir(matches[len(matches)-1])
}

func startPostgres() (func(), error) {
	pgBin = findPGBin()
	if pgBin == "" {
		return nil, fmt.Errorf("initdb not found")
	}
	base, err := os.MkdirTemp("", "historypg")
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(base, 0o755); err != nil {
		return nil, err
	}
	if os.Geteuid() == 0 { // postgres refuses to run as root
		u, err := user.Lookup("postgres")
		if err != nil {
			return nil, fmt.Errorf("running as root and no postgres user")
		}
		uid, _ := strconv.Atoi(u.Uid)
		gid, _ := strconv.Atoi(u.Gid)
		if err := os.Chown(base, uid, gid); err != nil {
			return nil, err
		}
		pgAsUser = []string{"runuser", "-u", "postgres", "--"}
	}
	run := func(args ...string) error {
		full := append(append([]string{}, pgAsUser...), args...)
		out, err := exec.Command(full[0], full[1:]...).CombinedOutput()
		if err != nil {
			return fmt.Errorf("%v: %v\n%s", args, err, out)
		}
		return nil
	}
	data := filepath.Join(base, "data")
	if err := run(filepath.Join(pgBin, "initdb"), "-D", data, "-U", "postgres", "--auth=trust", "-E", "UTF8"); err != nil {
		return nil, err
	}
	if err := run(filepath.Join(pgBin, "pg_ctl"), "-D", data, "-w", "-l", filepath.Join(base, "log"),
		"-o", fmt.Sprintf("-k %s -c listen_addresses='' -p 5432 -c fsync=off", base), "start"); err != nil {
		return nil, err
	}
	pgSocketDir = base
	return func() {
		_ = run(filepath.Join(pgBin, "pg_ctl"), "-D", data, "-m", "immediate", "stop")
		_ = os.RemoveAll(base)
	}, nil
}

// newTestDB creates an empty database with the schema and returns its
// connection string.
func newTestDB(t *testing.T) string {
	t.Helper()
	if pgSocketDir == "" {
		t.Skip("no PostgreSQL")
	}
	admin, err := sql.Open("postgres", fmt.Sprintf("host=%s port=5432 user=postgres dbname=postgres sslmode=disable", pgSocketDir))
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	name := fmt.Sprintf("hist_%d", pgDBs.Add(1))
	if _, err := admin.Exec("CREATE DATABASE " + name); err != nil {
		t.Fatal(err)
	}
	conn := fmt.Sprintf("host=%s port=5432 user=postgres dbname=%s sslmode=disable", pgSocketDir, name)
	db, err := sql.Open("postgres", conn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(Schema); err != nil {
		t.Fatalf("schema: %v", err)
	}
	return conn
}
