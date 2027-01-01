//go:build e2e

package e2e

import (
	"context"
	"database/sql"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/ident"
)

// registrySweepKind is the kind of the operation that one tick of the schedule of
// the registry sweep starts.
const registrySweepKind = "registry.blob-sweep"

// registrySweepWait bounds the wait for one run of the registry sweep.
const registrySweepWait = time.Minute

// registrySweepPoll is the interval between reads of the state of one run.
const registrySweepPoll = 100 * time.Millisecond

// RegistryFiles returns the path of each file of the registry in the blob
// directory of the environment, relative to the directory of its namespace. It
// needs the SQLite store, the directory blob store and E2E_SERVER=binary.
func (e *Env) RegistryFiles(tb testing.TB) []string {
	tb.Helper()

	var out []string

	err := filepath.WalkDir(e.registryBlobDir(tb), func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}

		if _, rel, ok := strings.Cut(filepath.ToSlash(path), "/registry/"); ok {
			out = append(out, rel)
		}

		return nil
	})
	if err != nil {
		tb.Fatalf("walk the blob directory: %v", err)
	}

	return out
}

// SweepRegistry makes each registry file as old as age, starts one operation of
// the registry sweep, as a tick of its schedule does, and waits until the server
// ran it. The schedule itself ticks one time each hour.
func (e *Env) SweepRegistry(ctx context.Context, tb testing.TB, age time.Duration) {
	tb.Helper()

	if err := ageRegistryFiles(e.registryBlobDir(tb), time.Now().Add(-age)); err != nil {
		tb.Fatalf("change the age of the registry files: %v", err)
	}

	conn, err := e.openSweepDB()
	if err != nil {
		tb.Fatalf("open the database: %v", err)
	}

	defer func() {
		if closeErr := conn.Close(); closeErr != nil {
			tb.Errorf("close the database: %v", closeErr)
		}
	}()

	id := ident.NewID("op-")
	if err := startRegistrySweep(ctx, conn, id); err != nil {
		tb.Fatalf("start the registry sweep: %v", err)
	}

	waitRegistrySweep(ctx, tb, conn, id)
}

// ageRegistryFiles gives each registry file of dir the time old.
func ageRegistryFiles(dir string, old time.Time) (err error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return fmt.Errorf("open the blob directory: %w", err)
	}

	defer func() {
		if closeErr := root.Close(); closeErr != nil && err == nil {
			err = closeErr
		}
	}()

	err = fs.WalkDir(root.FS(), ".", func(name string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil || d.IsDir() || !strings.Contains("/"+filepath.ToSlash(name), "/registry/") {
			return walkErr
		}

		return root.Chtimes(name, old, old)
	})
	if err != nil {
		return fmt.Errorf("walk the blob directory: %w", err)
	}

	return nil
}

// openSweepDB opens the SQLite database of the environment for one operation of
// the registry sweep.
func (e *Env) openSweepDB() (*sql.DB, error) {
	query := url.Values{}
	query.Add("_pragma", "busy_timeout(10000)")

	conn, err := sql.Open("sqlite3", (&url.URL{
		Scheme: sqliteFileScheme, Path: strings.TrimPrefix(e.dbURL, "sqlite:"), RawQuery: query.Encode(),
	}).String())
	if err != nil {
		return nil, fmt.Errorf("open the SQLite database: %w", err)
	}

	return conn, nil
}

// startRegistrySweep stores a pending operation of the registry sweep.
func startRegistrySweep(ctx context.Context, conn *sql.DB, id string) error {
	_, err := conn.ExecContext(ctx, `INSERT INTO durable_operations (id, start_key, kind, input, version, state,
attempt, last_error, claim_token, cancel_requested, not_before_ms, created_at_ms, updated_at_ms)
VALUES (?, ?, ?, x'', 1, 'pending', 0, '', 0, 0, 0, 0, 0)`, id, id, registrySweepKind)
	if err != nil {
		return fmt.Errorf("start the registry sweep: %w", err)
	}

	return nil
}

// waitRegistrySweep waits until the server ends the operation of the registry
// sweep, and fails the test when it ends refused, canceled or too late.
func waitRegistrySweep(ctx context.Context, tb testing.TB, conn *sql.DB, id string) {
	tb.Helper()

	wait := time.NewTimer(registrySweepWait)
	defer wait.Stop()

	poll := time.NewTicker(registrySweepPoll)
	defer poll.Stop()

	for {
		var state string

		err := conn.QueryRowContext(ctx, `SELECT state FROM durable_operations WHERE id = ?`, id).Scan(&state)
		if err != nil {
			tb.Fatalf("read the run of the registry sweep: %v", err)
		}

		switch state {
		case "succeeded":
			return
		case "failed", "canceled":
			tb.Fatalf("the registry sweep ended %s", state)
		default:
		}

		select {
		case <-ctx.Done():
			tb.Fatalf("the registry sweep did not end: %v", ctx.Err())
		case <-wait.C:
			tb.Fatalf("the registry sweep did not end in %s", registrySweepWait)
		case <-poll.C:
		}
	}
}

func (e *Env) registryBlobDir(tb testing.TB) string {
	tb.Helper()

	if e.store != StoreSQLite || e.blobName == blobS3 {
		tb.Fatal("the registry sweep step needs the SQLite store and the directory blob store")
	}

	return e.BlobDir(tb)
}
