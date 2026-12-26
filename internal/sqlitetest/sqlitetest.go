// Package sqlitetest holds the test helper that gives each test a migrated
// SQLite database. A test binary migrates one template database, and each test
// gets a copy of its file, because the migration of a new database takes most of
// the time of a small test under the race detector.
package sqlitetest

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"opendustpan.org/opendustpan/internal/store/sqlite"
)

// fileMode is the only mode that the store accepts for a database file.
const fileMode os.FileMode = 0o600

// template returns the content of the migrated template file. The first call
// makes it, and each later call of the test binary gets the same content.
//
//nolint:gochecknoglobals // The template is made one time for the test binary.
var template = sync.OnceValues(buildTemplate)

// Path returns the path of a new database file in a temporary directory of tb.
// The file is a copy of a database that the store opened and closed one time.
// The open of the copy runs each check of the store and finds no pending
// migration.
//
// The rows that the first open writes, for example the housekeeping grants, are
// the same in each copy, with the same IDs and times. A test of the first open
// of a new database must not use Path.
func Path(tb testing.TB) string {
	tb.Helper()

	data, err := template()
	if err != nil {
		tb.Fatalf("make the SQLite template: %v", err)
	}

	path := filepath.Join(tb.TempDir(), "dustpan.db")

	if err = os.WriteFile(path, data, fileMode); err != nil {
		tb.Fatalf("copy the SQLite template: %v", err)
	}

	return path
}

// errWALStays reports a template whose -wal file is still there after the close.
var errWALStays = errors.New("the -wal file of the template stays after the close")

// buildTemplate makes the template in a new directory, and removes the
// directory. The template outlives the test that asks for it first, so it uses
// no context and no directory of that test.
func buildTemplate() ([]byte, error) {
	dir, err := os.MkdirTemp("", "sqlitetest-")
	if err != nil {
		return nil, fmt.Errorf("make the template directory: %w", err)
	}

	data, err := migratedFile(context.Background(), filepath.Join(dir, "template.db"))

	return data, errors.Join(err, os.RemoveAll(dir))
}

// migratedFile opens and closes a store on the new file path, and returns the
// content of the file.
func migratedFile(ctx context.Context, path string) ([]byte, error) {
	st, err := sqlite.Open(ctx, path)
	if err != nil {
		return nil, fmt.Errorf("open the template: %w", err)
	}

	if err = st.Close(); err != nil {
		return nil, fmt.Errorf("close the template: %w", err)
	}

	// The last connection that closes moves the content of the -wal file into
	// the database file and deletes the -wal file. A file that stays holds
	// content that the copy would not have.
	if _, statErr := os.Lstat(path + "-wal"); !errors.Is(statErr, os.ErrNotExist) {
		return nil, errors.Join(errWALStays, statErr)
	}

	data, err := os.ReadFile(path) //nolint:gosec // The path is in the directory that buildTemplate made.
	if err != nil {
		return nil, fmt.Errorf("read the template: %w", err)
	}

	return data, nil
}
