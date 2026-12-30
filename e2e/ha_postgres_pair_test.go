//go:build e2e

package e2e_test

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"opendustpan.org/opendustpan/internal/listentest"
)

const pairTimeout = 45 * time.Second

// postgresPair owns two private databases for the promotion and stale-server
// tests. The names follow the original roles even after promotion.
type postgresPair struct {
	primary *pairServer
	standby *pairServer
}

type pairServer struct {
	bin  string
	dir  string
	auth string
	port string
}

// newPostgresPair returns only after commits wait for replay on the standby.
func newPostgresPair(t *testing.T) postgresPair {
	t.Helper()

	bin := os.Getenv("DUSTPAN_TEST_PG_BIN")
	if bin == "" {
		t.Skip("set DUSTPAN_TEST_PG_BIN to the PostgreSQL bin directory to test database failover")
	}
	if !filepath.IsAbs(bin) {
		t.Fatal("DUSTPAN_TEST_PG_BIN must be an absolute path")
	}

	home := t.TempDir()
	password := rand.Text()
	write := func(name, value string) string {
		t.Helper()

		path := filepath.Join(home, name)
		if err := os.WriteFile(path, []byte(value+"\n"), 0o600); err != nil {
			t.Fatalf("write private PostgreSQL test file: %v", err)
		}
		return path
	}

	// Do not pass passwords on the command line or use trust on a shared host.
	write("pgpass", "127.0.0.1:*:*:postgres:"+password)
	primary := &pairServer{bin: bin, dir: filepath.Join(home, "primary"), auth: password, port: ""}
	standby := &pairServer{bin: bin, dir: filepath.Join(home, "standby"), auth: password, port: ""}

	primary.run(t, "initdb", "--no-locale", "-E", "UTF8", "-U", "postgres",
		"--auth=scram-sha-256", "--pwfile="+write("init", password))
	// Command-line settings stay on the original primary. The backup must
	// not make the standby wait for a peer of its own after promotion.
	primary.start(t, "-c synchronous_commit=remote_apply -c synchronous_standby_names=peer")

	standby.run(t, "pg_basebackup", "-R", "-X", "stream", "-c", "fast", "-w",
		"-d", "host=127.0.0.1 port="+primary.port+" user=postgres application_name=peer sslmode=disable")
	standby.start(t, "")

	// A catalog write with remote_apply waits until the standby replays
	// the commit. The same transaction removes the probe before it commits.
	primary.exec(t, "CREATE SCHEMA replication_probe; DROP SCHEMA replication_probe")
	primary.checkSync(t)

	return postgresPair{primary: primary, standby: standby}
}

// command gives libpq only the private test settings, independent of any
// service, connection options or password file of the user.
func (s *pairServer) command(ctx context.Context, name string, args ...string) error {
	ctx, cancel := context.WithTimeout(ctx, pairTimeout)
	defer cancel()

	home := filepath.Dir(s.dir)
	// Use only the three known executables in the selected directory.
	var cmd *exec.Cmd
	switch name {
	case "initdb":
		cmd = exec.CommandContext(ctx, "./initdb")
	case "pg_ctl":
		cmd = exec.CommandContext(ctx, "./pg_ctl")
	case "pg_basebackup":
		cmd = exec.CommandContext(ctx, "./pg_basebackup")
	default:
		return fmt.Errorf("unknown PostgreSQL tool %q: %w", name, os.ErrInvalid)
	}
	// Every tool operates on the private data directory. The caller
	// supplies only the options for this operation.
	cmd.Args = append(cmd.Args, "-D", s.dir)
	cmd.Args = append(cmd.Args, args...)
	cmd.Dir = s.bin
	cmd.Env = []string{
		"HOME=" + home, "LC_ALL=C", "PATH=" + s.bin + ":/usr/bin:/bin",
		"PGPASSFILE=" + filepath.Join(home, "pgpass"),
	}
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("%s on %s: %w", name, filepath.Base(s.dir), err)
	}
	return nil
}

func (s *pairServer) run(t *testing.T, name string, args ...string) {
	t.Helper()

	if err := s.command(t.Context(), name, args...); err != nil {
		t.Fatal(err)
	}
}

func (s *pairServer) start(t *testing.T, options string) {
	t.Helper()

	// Register before pg_ctl starts. Even a failed readiness wait may
	// leave a postmaster running, and t.Context is canceled at cleanup.
	t.Cleanup(func() {
		if _, err := os.Stat(filepath.Join(s.dir, "postmaster.pid")); errors.Is(err, os.ErrNotExist) {
			return
		}
		ctx := context.WithoutCancel(t.Context())
		if err := s.command(ctx, "pg_ctl", "stop", "-m", "immediate", "-w"); err != nil {
			t.Errorf("stop PostgreSQL: %v", err)
		}
	})

	logs, openErr := os.OpenRoot(filepath.Dir(s.dir))
	if openErr != nil {
		t.Fatalf("open PostgreSQL log directory: %v", openErr)
	}
	defer func() {
		if err := logs.Close(); err != nil {
			t.Errorf("close PostgreSQL log directory: %v", err)
		}
	}()
	err := listentest.Retry(t.Context(), pairTimeout, func() (string, error) {
		addr := listentest.FreeAddr(t.Context(), t)
		_, port, err := net.SplitHostPort(addr)
		if err != nil {
			return "", fmt.Errorf("split PostgreSQL address: %w", err)
		}
		s.port = port
		log := filepath.Base(s.dir) + "-" + port + ".log"

		// pg_ctl passes -o to a shell. Only a numeric port and fixed
		// test options appear there. No filesystem path comes from -o.
		opts := "-h 127.0.0.1 -p " + port + " -c unix_socket_directories= " + options
		err = s.command(t.Context(), "pg_ctl", "start", "-w", "-t", "30",
			"-l", filepath.Join(logs.Name(), log), "-o", opts)
		if err == nil {
			return "", nil
		}

		data, readErr := logs.ReadFile(log)
		if readErr != nil {
			return "", errors.Join(err, readErr)
		}
		return strings.ToLower(string(data)), err
	})
	if err != nil {
		t.Fatalf("start PostgreSQL: %v", err)
	}
}

func (s *pairServer) url() string {
	return "postgres://postgres:" + s.auth + "@127.0.0.1:" + s.port + "/postgres?sslmode=disable"
}

func (s *pairServer) connect(ctx context.Context, t *testing.T) *pgx.Conn {
	t.Helper()

	conn, err := pgx.Connect(ctx, s.url())
	if err != nil {
		t.Fatalf("connect to PostgreSQL on %s: %v", s.port, err)
	}
	return conn
}

func closePairConn(t *testing.T, conn *pgx.Conn) {
	t.Helper()

	if err := conn.Close(t.Context()); err != nil {
		t.Errorf("close PostgreSQL connection: %v", err)
	}
}

func (s *pairServer) exec(t *testing.T, sql string) {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), pairTimeout)
	defer cancel()
	conn := s.connect(ctx, t)
	defer closePairConn(t, conn)

	if _, err := conn.Exec(ctx, sql); err != nil {
		t.Fatalf("PostgreSQL on %s: %v", s.port, err)
	}
}

func (s *pairServer) checkSync(t *testing.T) {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), pairTimeout)
	defer cancel()
	conn := s.connect(ctx, t)
	defer closePairConn(t, conn)

	const query = `SELECT EXISTS (SELECT FROM pg_stat_replication
		WHERE application_name='peer' AND state='streaming' AND sync_state='sync')`
	var ready bool
	if err := conn.QueryRow(ctx, query).Scan(&ready); err != nil {
		t.Fatalf("read PostgreSQL replication state: %v", err)
	}
	if !ready {
		t.Fatal("no synchronous streaming standby after the probe commit")
	}
}

// promote leaves the original primary stopped until the stale-server test.
func (p postgresPair) promote(t *testing.T) {
	t.Helper()

	p.primary.run(t, "pg_ctl", "stop", "-m", "immediate", "-w")
	p.standby.run(t, "pg_ctl", "promote", "-w")
}

func (p postgresPair) restartReadOnly(t *testing.T) {
	t.Helper()

	p.primary.start(t, "-c default_transaction_read_only=on -c synchronous_standby_names=")
}

func TestHAPostgresPair(t *testing.T) {
	t.Parallel()

	t.Run("promotion", func(t *testing.T) {
		t.Parallel()
		testPromotion(t, time.Now)
	})
	t.Run("stale_primary", testStalePrimary)
	t.Run("replication", testPairReplication)
}

func testPairReplication(t *testing.T) {
	t.Parallel()

	p := newPostgresPair(t)
	p.primary.exec(t, "CREATE TABLE marker (n integer PRIMARY KEY)")
	p.primary.exec(t, "INSERT INTO marker VALUES (1)")
	checkPairMarker(t, p.standby, pairMarker{inRecovery: true, max: 1})

	p.promote(t)
	p.standby.exec(t, "INSERT INTO marker VALUES (2)")
	checkPairMarker(t, p.standby, pairMarker{inRecovery: false, max: 2})

	p.restartReadOnly(t)
	checkPairMarker(t, p.primary, pairMarker{inRecovery: false, max: 1})
	ctx, cancel := context.WithTimeout(t.Context(), pairTimeout)
	defer cancel()
	conn := p.primary.connect(ctx, t)
	defer closePairConn(t, conn)

	_, err := conn.Exec(ctx, "INSERT INTO marker VALUES (3)")
	if pgErr, ok := errors.AsType[*pgconn.PgError](err); !ok || pgErr.Code != "25006" {
		t.Fatalf("write to stale primary: got %v, want read-only SQLSTATE 25006", err)
	}
}

type pairMarker struct {
	inRecovery bool
	max        int
}

func checkPairMarker(t *testing.T, s *pairServer, want pairMarker) {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), pairTimeout)
	defer cancel()
	conn := s.connect(ctx, t)
	defer closePairConn(t, conn)

	var got pairMarker
	row := conn.QueryRow(ctx, "SELECT pg_is_in_recovery(), max(n) FROM marker")
	if err := row.Scan(&got.inRecovery, &got.max); err != nil {
		t.Fatalf("read marker on %s: %v", s.port, err)
	}
	if got != want {
		t.Fatalf("on %s got %+v, want %+v", s.port, got, want)
	}
}
