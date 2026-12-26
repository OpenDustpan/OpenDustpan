package sqlite

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/store/storetest"
)

// swapStep is a step of a swap at which a test runs a function.
type swapStep struct {
	name    string
	install func(s *Store, run func())
}

// swapSteps returns each step of a swap that a test can reach.
func swapSteps() []swapStep {
	return []swapStep{
		{"in the first pass", func(s *Store, run func()) { s.swapInFirstPassHook = func(context.Context) { run() } }},
		{
			"before the store lock",
			func(s *Store, run func()) { s.swapBeforeLockHook = func(context.Context) { run() } },
		},
		{"after the keeps", func(s *Store, run func()) {
			s.swapAfterKeepHook = func(context.Context) error {
				run()

				return nil
			}
		}},
		{"before the commit of the fence", func(s *Store, run func()) {
			s.swapBeforeCommitHook = func(context.Context) error {
				run()

				return nil
			}
		}},
		{"between the close and the rename", func(s *Store, run func()) {
			s.swapBeforeRenameHook = func(context.Context) error {
				run()

				return nil
			}
		}},
		{"at a rename that fails", func(s *Store, run func()) {
			s.swapBeforeRenameHook = func(context.Context) error {
				run()

				return errRenameFault
			}
		}},
	}
}

// TestCanceledSwapKeepsAnOpenDatabase cancels a swap at each of its steps. The
// store answers after it, and a swap that failed runs again to the end.
func TestCanceledSwapKeepsAnOpenDatabase(t *testing.T) {
	t.Parallel()

	for _, step := range swapSteps() {
		for _, keepAccess := range []bool{true, false} {
			name := step.name + ", replace the access tables"
			if keepAccess {
				name = step.name + ", keep the access tables"
			}

			t.Run(name, func(t *testing.T) {
				t.Parallel()

				cancelSwapAt(t, step, keepAccess)
			})
		}
	}
}

// cancelSwapAt cancels the swap of a new store at step and checks the store.
func cancelSwapAt(t *testing.T, step swapStep, keepAccess bool) {
	t.Helper()

	s := openSwapStore(t)
	staged := storetest.StageRestoreArea(t, s)
	plan := backup.PlainSwap(keepAccess)

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	step.install(s, cancel)

	_, err := s.ApplyRestoreArea(ctx, staged.Swap, staged.Area, plan)

	if ctx.Err() == nil {
		t.Fatal("the swap did not reach the step")
	}

	if _, readErr := s.List(t.Context(), audit.ServerScope, audit.Page{Size: 1, Before: 0}); readErr != nil {
		t.Fatalf("read after the canceled swap: %v", readErr)
	}

	if err == nil {
		return
	}

	s.swapInFirstPassHook, s.swapBeforeLockHook = nil, nil
	s.swapAfterKeepHook, s.swapBeforeCommitHook, s.swapBeforeRenameHook = nil, nil, nil

	_, err = s.ApplyRestoreArea(t.Context(), staged.Swap, staged.Area, plan)
	if err != nil {
		t.Errorf("swap after the canceled one: %v", err)
	}
}

// TestSwapKeepsAWriteThatStartsDuringIt starts a write between the copy of the
// live rows and the rename. The write must be in the database after the swap,
// not in the file that the rename replaced.
func TestSwapKeepsAWriteThatStartsDuringIt(t *testing.T) {
	t.Parallel()

	s := openSwapStore(t)
	staged := storetest.StageRestoreArea(t, s)
	written := make(chan error, 1)

	s.swapBeforeCommitHook = func(context.Context) error {
		go func() { //nolint:contextcheck // The write is not a part of the swap.
			_, err := s.AppendServer(t.Context(), activeMemberEntry())
			written <- err
		}()

		// Without the lock of the store, the write reaches the old file in
		// this time or waits there for the end of the fence transaction.
		<-time.After(100 * time.Millisecond)

		return nil
	}

	if _, err := s.ApplyRestoreArea(t.Context(), staged.Swap, staged.Area, backup.PlainSwap(false)); err != nil {
		t.Fatalf("swap: %v", err)
	}

	if err := <-written; err != nil {
		t.Fatalf("write during the swap: %v", err)
	}

	list, err := s.List(t.Context(), audit.ServerScope, audit.Page{Size: audit.MaxPageSize, Before: 0})
	if err != nil {
		t.Fatalf("list: %v", err)
	}

	want := activeMemberEntry()

	for i := range list.Entries {
		if list.Entries[i].Action == want.Action && list.Entries[i].Object == want.Object {
			return
		}
	}

	t.Error("the write passed, and its entry is not in the database after the swap")
}

// TestFailedWorkCopyNamesItsCause proves that the log names the cause of a
// copy that failed, and that the error does not carry the text of the driver.
func TestFailedWorkCopyNamesItsCause(t *testing.T) {
	t.Parallel()

	var logged bytes.Buffer

	s := openSwapStore(t)
	s.logger = slog.New(slog.NewTextHandler(&logged, nil))

	path := filepath.Join(t.TempDir(), "dustpan.db.stage-bad")
	if err := os.WriteFile(path, bytes.Repeat([]byte("not a database "), 1000), 0o600); err != nil {
		t.Fatalf("write the staged file: %v", err)
	}

	_, err := s.workCopy(t.Context(), path)
	if !errors.Is(err, backup.ErrExportRead) || strings.Contains(err.Error(), "not a database") {
		t.Errorf("work copy = %v, want %v with no text of the driver", err, backup.ErrExportRead)
	}

	if got := logged.String(); !strings.Contains(got, "file is not a database") {
		t.Errorf("log = %q, want the cause", got)
	}
}
