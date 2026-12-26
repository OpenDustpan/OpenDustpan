// Package sqlitetest holds the test helper that gives each test a migrated
// SQLite database. A test binary migrates one template database, and each test
// gets a copy of its file, because the migration of a new database takes most of
// the time of a small test under the race detector.
package sqlitetest

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"opendustpan.org/opendustpan/internal/store/sqlite"
)

// TemplateEnv names the variable that holds the directory of the migrated
// template database. Main sets it once for the test binary, and every package
// of the binary reads it.
const TemplateEnv = "DUSTPAN_TEST_SQLITE_TEMPLATE_DIR"

const (
	// templateName is the name of the template in its directory.
	templateName = "template.db"
	// copyName is the name of a copy in the temporary directory of a test.
	copyName = "dustpan.db"
	// copyMode is the only mode that the store accepts for a database file.
	copyMode os.FileMode = 0o600
	// templateMode keeps a test from writing to the template.
	templateMode os.FileMode = 0o400
)

var (
	// errWALStays reports a template whose -wal file is still there after the
	// close.
	errWALStays = errors.New("the -wal file of the template stays after the close")
	// errTemplateChanged reports a test that wrote to the template.
	errTemplateChanged = errors.New("a test changed the SQLite template")
)

// Runner runs the tests of a binary. *testing.M is one.
type Runner interface {
	Run() int
}

// Main is the Runner for the TestMain of a package that calls Path. It makes
// the template from the migrations of this binary, runs Tests, and removes the
// template. The run fails if a test changed the template.
//
// No run uses the template of another run, so a changed migration is in the
// template of the next run.
type Main struct {
	Tests Runner
}

// Run implements Runner.
func (m Main) Run() int {
	code, err := m.withTemplate(context.Background())
	if err != nil {
		fmt.Fprintf(os.Stderr, "SQLite template: %v\n", err)

		return 1
	}

	return code
}

// withTemplate makes a directory for the template, and removes it after the
// tests.
func (m Main) withTemplate(ctx context.Context) (int, error) {
	dir, err := os.MkdirTemp("", "sqlitetest-")
	if err != nil {
		return 0, fmt.Errorf("make the directory: %w", err)
	}

	code, err := m.runWith(ctx, dir)

	return code, errors.Join(err, os.RemoveAll(dir))
}

// runWith makes the template in dir and runs the tests.
func (m Main) runWith(ctx context.Context, dir string) (int, error) {
	if err := migrate(ctx, filepath.Join(dir, templateName)); err != nil {
		return 0, err
	}

	before, err := readTemplate(dir)
	if err != nil {
		return 0, err
	}

	if err = os.Setenv(TemplateEnv, dir); err != nil {
		return 0, fmt.Errorf("set %s: %w", TemplateEnv, err)
	}

	code := m.Tests.Run()

	after, err := readTemplate(dir)
	if err != nil {
		return 0, err
	}

	if !bytes.Equal(before, after) {
		return 0, errTemplateChanged
	}

	return code, nil
}

// migrate opens and closes a store on the new file path, and makes the file
// read-only.
func migrate(ctx context.Context, path string) error {
	st, err := sqlite.Open(ctx, path)
	if err != nil {
		return fmt.Errorf("open: %w", err)
	}

	if err = st.Close(); err != nil {
		return fmt.Errorf("close: %w", err)
	}

	// The last connection that closes moves the content of the -wal file into
	// the database file and deletes the -wal file. A file that stays holds
	// content that a copy would not have.
	if _, statErr := os.Lstat(path + "-wal"); !errors.Is(statErr, os.ErrNotExist) {
		return errors.Join(errWALStays, statErr)
	}

	if err = os.Chmod(path, templateMode); err != nil {
		return fmt.Errorf("make the file read-only: %w", err)
	}

	return nil
}

// readTemplate returns the content of the template in dir. Root.ReadFile makes
// the buffer in the size of the file. A read into a buffer that grows takes ten
// times as long under the race detector.
func readTemplate(dir string) ([]byte, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, fmt.Errorf("open the directory of the template: %w", err)
	}

	data, err := root.ReadFile(templateName)
	if err = errors.Join(err, root.Close()); err != nil {
		return nil, fmt.Errorf("read the template: %w", err)
	}

	return data, nil
}

// Path returns the path of a new database file in a temporary directory of tb.
// The file is a copy of the template, which the store opened and closed one
// time. The open of the copy runs each check of the store and finds no pending
// migration.
//
// The rows that the first open writes, for example the housekeeping grants, are
// the same in each copy, with the same IDs and times. A test of the first open
// of a new database must not use Path.
func Path(tb testing.TB) string {
	tb.Helper()

	dir := os.Getenv(TemplateEnv)
	if dir == "" {
		tb.Fatalf("%s is not set: TestMain must run the tests with sqlitetest.Main", TemplateEnv)
	}

	data, err := readTemplate(dir)
	if err != nil {
		tb.Fatal(err)
	}

	target := tb.TempDir()

	if err = writeCopy(target, data); err != nil {
		tb.Fatalf("copy the SQLite template: %v", err)
	}

	return filepath.Join(target, copyName)
}

// writeCopy writes the content of the template to a new file in dir.
func writeCopy(dir string, data []byte) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return fmt.Errorf("open the directory: %w", err)
	}

	if err = errors.Join(root.WriteFile(copyName, data, copyMode), root.Close()); err != nil {
		return fmt.Errorf("write the file: %w", err)
	}

	return nil
}
