package sqlite

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/store/storetest"
)

// closeInside starts Close of s and checks that it does not return while the
// caller, a call that writes files, still runs. It sends the names of the
// files in the directory of the database at the return of Close.
func closeInside(t *testing.T, s *Store) <-chan []string {
	t.Helper()

	files := make(chan []string, 1)

	go func() {
		if err := s.Close(); err != nil {
			t.Errorf("close: %v", err)
		}

		entries, err := os.ReadDir(filepath.Dir(s.path))
		if err != nil {
			t.Errorf("read the directory: %v", err)
		}

		names := make([]string, 0, len(entries))

		for _, e := range entries {
			names = append(names, e.Name())
		}

		files <- names
	}()

	select {
	case names := <-files:
		t.Error("Close returned while the call runs")

		files <- names
	case <-time.After(100 * time.Millisecond):
	}

	return files
}

// openClosable opens a store that the test closes itself.
func openClosable(t *testing.T) *Store {
	t.Helper()

	s, err := Open(t.Context(), filepath.Join(t.TempDir(), "dustpan.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}

	return s
}

// fileCalls returns the calls that write files beside the database. Each runs
// inside while it writes, and returns the error of the call.
func fileCalls() map[string]func(t *testing.T, s *Store, inside func()) error {
	return map[string]func(t *testing.T, s *Store, inside func()) error{
		"export": func(t *testing.T, s *Store, inside func()) error {
			t.Helper()

			_, _, err := s.ExportPortable(t.Context(), func(string) (io.WriteCloser, error) {
				inside()

				return nopWriteCloser{Writer: io.Discard}, nil
			})

			return err
		},
		"stage": func(t *testing.T, s *Store, inside func()) error {
			t.Helper()

			sink := &keepMemSink{files: map[string]*bytes.Buffer{}}

			sum, files, err := s.ExportPortable(t.Context(), sink.open)
			if err != nil {
				t.Fatalf("export: %v", err)
			}

			_, err = s.StagePortable(t.Context(), func(path string) (io.ReadCloser, error) {
				inside()

				return sink.read(path)
			}, sum, files, storetest.StageAs(t, s))

			return err
		},
		"swap": func(t *testing.T, s *Store, inside func()) error {
			t.Helper()

			staged := storetest.StageRestoreArea(t, s)
			s.swapBeforeLockHook = func(context.Context) { inside() }

			_, err := s.ApplyRestoreArea(t.Context(), staged.Swap, staged.Area, backup.PlainSwap(false))

			return err
		},
	}
}

// TestCloseWaitsForTheCallsThatWriteFiles proves that Close ends each such
// call, waits for it, and that no file of the call stays or comes later.
func TestCloseWaitsForTheCallsThatWriteFiles(t *testing.T) {
	t.Parallel()

	for name, call := range fileCalls() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			closeDuring(t, call)
		})
	}
}

// closeDuring closes a new store while call writes files, and checks the end.
func closeDuring(t *testing.T, call func(t *testing.T, s *Store, inside func()) error) {
	t.Helper()

	s := openClosable(t)

	var closed <-chan []string

	err := call(t, s, func() {
		if closed == nil {
			closed = closeInside(t, s)
		}
	})
	if err == nil {
		t.Error("the call passed on a closing store")
	}

	if closed == nil {
		t.Fatal("the call did not reach the check")
	}

	names := <-closed
	if slices.ContainsFunc(names, func(name string) bool {
		return strings.HasPrefix(name, "dustpan-backup-") || strings.HasSuffix(name, workCopySuffix)
	}) {
		t.Errorf("files after Close = %v, want no file of the call", names)
	}

	_, _, err = s.ExportPortable(t.Context(), nil)
	if !errors.Is(err, errStoreClosed) {
		t.Errorf("export after Close = %v, want %v", err, errStoreClosed)
	}
}

// TestSwapStopsBeforeTheClose proves that a swap whose context ended does not
// close the live database and does not move the staged file.
func TestSwapStopsBeforeTheClose(t *testing.T) {
	t.Parallel()

	s := openSwapStore(t)
	live := s.conn

	temp, err := s.capture(t.Context())
	if err != nil {
		t.Fatalf("capture: %v", err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	if err = s.swapDatabaseLocked(ctx, temp); !errors.Is(err, context.Canceled) {
		t.Errorf("swap = %v, want %v", err, context.Canceled)
	}

	if s.conn != live {
		t.Error("the swap closed the live database")
	}

	if _, err = os.Stat(temp); err != nil {
		t.Errorf("the staged file moved: %v", err)
	}
}
