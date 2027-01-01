package sqlite

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/durable"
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

	awaitStop(s)

	// A Close that does not wait closes the database in the time of these
	// reads.
	if err := readLive(t.Context(), s); err != nil {
		t.Errorf("read the store while the call runs: %v", err)
	}

	return files
}

// awaitStop returns when Close of s ended the running calls.
func awaitStop(s *Store) {
	for {
		s.files.mu.Lock()
		stopped := s.files.idle != nil
		s.files.mu.Unlock()

		if stopped {
			return
		}

		runtime.Gosched()
	}
}

// readLive reads the live database of s many times without the lock of s, so
// that a faulty call beside it gets the time to run.
func readLive(ctx context.Context, s *Store) error {
	for range 2000 {
		if _, err := schemaVersion(ctx, s.conn); err != nil {
			return err
		}
	}

	return nil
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
			}, backup.WantOf(sum), files, storetest.StageAs(t, s))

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
	if closed == nil {
		t.Fatal("the call did not reach the check")
	}

	names := <-closed
	if slices.ContainsFunc(names, func(name string) bool {
		return strings.HasPrefix(name, "dustpan-backup-") || strings.HasSuffix(name, workCopySuffix)
	}) {
		t.Errorf("files after Close = %v, want no file of the call", names)
	}

	if !errors.Is(err, errStoreClosed) {
		t.Errorf("the call = %v, want %v", err, errStoreClosed)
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

// TestEndedCallsKeepAndRemoveNoFile proves that a call whose context ended
// keeps no staged file and removes no staging area.
func TestEndedCallsKeepAndRemoveNoFile(t *testing.T) {
	t.Parallel()

	s := openSwapStore(t)
	staged := storetest.StageRestoreArea(t, s)

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	if err := s.keepStaged(ctx, "a staged file"); !errors.Is(err, context.Canceled) {
		t.Errorf("keep = %v, want %v", err, context.Canceled)
	}

	if s.stagingPath != "" {
		t.Errorf("staged file = %q, want none", s.stagingPath)
	}

	path, err := s.areaPath(staged.Area)
	if err != nil {
		t.Fatalf("area path: %v", err)
	}

	// The list of the restores needs a live context, so the test gives the
	// loop its own.
	_, err = s.removeAreasOf(ctx, map[backup.RestoreID]bool{staged.Area.Restore: true})
	if !errors.Is(err, context.Canceled) {
		t.Errorf("remove = %v, want %v", err, context.Canceled)
	}

	if _, err = os.Stat(path); err != nil {
		t.Errorf("the staging area is gone: %v", err)
	}
}

// TestCallsAfterCloseAreRefused proves that no call that changes files beside
// the database starts on a closed store.
func TestCallsAfterCloseAreRefused(t *testing.T) {
	t.Parallel()

	s := openClosable(t)
	if err := s.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	area := backup.StagingArea{Restore: "rst-3sacfrcenfmpuyb6hvys", Token: 1}

	var (
		want  backup.StageWant
		opts  backup.StageOptions
		in    backup.RestoreStageInput
		fence durable.StepFence
	)

	for name, call := range map[string]func(ctx context.Context) error{
		"ExportPortable": func(ctx context.Context) error {
			_, _, err := s.ExportPortable(ctx, nil)

			return err
		},
		"StagePortable": func(ctx context.Context) error {
			_, err := s.StagePortable(ctx, nil, want, nil, opts)

			return err
		},
		"StageRestore": func(ctx context.Context) error {
			_, _, err := s.StageRestore(ctx, area, in)

			return err
		},
		"DropStagedIssuerKeys": func(ctx context.Context) error {
			_, err := s.DropStagedIssuerKeys(ctx, area, "")

			return err
		},
		"ApplyRestoreArea": func(ctx context.Context) error {
			_, err := s.ApplyRestoreArea(ctx, fence, area, backup.PlainSwap(false))

			return err
		},
		"CleanRestoreAreas": func(ctx context.Context) error {
			_, err := s.CleanRestoreAreas(ctx, fence, area.Restore, 0)

			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			if err := call(t.Context()); !errors.Is(err, errStoreClosed) {
				t.Errorf("call after Close = %v, want %v", err, errStoreClosed)
			}
		})
	}
}

// TestCloseEndsWithAStalledTarget proves that a target that never answers
// cannot hold Close without an end.
func TestCloseEndsWithAStalledTarget(t *testing.T) {
	t.Parallel()

	s := openClosable(t)
	s.files.limit = 50 * time.Millisecond

	_, _, err := s.ExportPortable(t.Context(), func(string) (io.WriteCloser, error) {
		// The target answers only after Close returned.
		if closeErr := s.Close(); !errors.Is(closeErr, errCallsRunning) {
			t.Errorf("close = %v, want %v", closeErr, errCallsRunning)
		}

		return nil, io.ErrClosedPipe
	})
	if !errors.Is(err, errStoreClosed) {
		t.Errorf("export = %v, want %v", err, errStoreClosed)
	}
}
