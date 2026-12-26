package sqlite

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/store/storetest"
)

// TestRestoreSwapRetryAfterKeep runs the retry case of the store suite: a
// swap fails after its keeps and the retry decides another way.
func TestRestoreSwapRetryAfterKeep(t *testing.T) {
	t.Parallel()

	for _, tc := range storetest.SwapRetryCases() {
		t.Run(tc.Name, func(t *testing.T) {
			t.Parallel()

			s, err := Open(t.Context(), filepath.Join(t.TempDir(), "dustpan.db"))
			if err != nil {
				t.Fatalf("open store: %v", err)
			}

			t.Cleanup(func() {
				if closeErr := s.Close(); closeErr != nil {
					t.Errorf("close store: %v", closeErr)
				}
			})

			storetest.CheckSwapRetryAfterKeep(t, s, s.SettingStore(), func(hook func(context.Context) error) {
				s.swapAfterKeepHook = hook
			}, tc)
		})
	}
}

// swapFaults returns each place where a swap can fail after it changed the
// work copy. The rename is the only one after the commit of the fence.
func swapFaults(s *Store) []storetest.SwapFault {
	return []storetest.SwapFault{
		{Name: "after the keeps", Install: func(hook func(context.Context) error) { s.swapAfterKeepHook = hook }},
		{Name: "before the commit of the fence", Install: func(hook func(context.Context) error) {
			s.swapBeforeCommitHook = hook
		}},
		{Name: "at the rename", Install: func(hook func(context.Context) error) { s.swapBeforeRenameHook = hook }},
	}
}

// TestRestoreSwapRetryAfterFaults runs the fault cases of the store suite, for
// a restore that keeps the access tables and for one that replaces them: a
// swap fails at each place in turn, then once more at the last place.
func TestRestoreSwapRetryAfterFaults(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name       string
		keepAccess bool
	}{
		{name: "keep the access tables", keepAccess: true},
		{name: "replace the access tables", keepAccess: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			s := openSwapStore(t)
			faults := swapFaults(s)

			r := s.Runners()
			ports := storetest.RunnerPorts{Pools: r, Members: r, Sessions: r, Proxy: r}

			storetest.CheckSwapRetryAfterFaults(t, s, ports, append(faults, faults[len(faults)-1]), tc.keepAccess)
		})
	}
}

// mustReadFile returns the bytes of the file at path.
func mustReadFile(t *testing.T, path string) []byte {
	t.Helper()

	data, err := fs.ReadFile(os.DirFS(filepath.Dir(path)), filepath.Base(path))
	if err != nil {
		t.Fatalf("read %s: %v", filepath.Base(path), err)
	}

	return data
}

// errRenameFault is the injected failure of the rename of a swap.
var errRenameFault = errors.New("injected rename failure")

// TestFailedSwapKeepsTheStagedFile proves that a swap whose rename fails
// leaves the staged file as the backup made it, byte for byte, and no work
// copy.
func TestFailedSwapKeepsTheStagedFile(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name       string
		keepAccess bool
	}{
		{name: "keep the access tables", keepAccess: true},
		{name: "replace the access tables", keepAccess: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			s := openSwapStore(t)
			staged := storetest.StageRestoreArea(t, s)
			path := stagedPath(t, s, staged)
			work := mustWorkCopyPath(t, path)
			before := mustReadFile(t, path)

			s.swapBeforeRenameHook = func(context.Context) error { return errRenameFault }

			_, err := s.ApplyRestoreArea(t.Context(), staged.Swap, staged.Area, backup.PlainSwap(tc.keepAccess))
			if !errors.Is(err, errRenameFault) {
				t.Fatalf("swap = %v, want the injected failure", err)
			}

			if !bytes.Equal(mustReadFile(t, path), before) {
				t.Error("the failed swap changed the staged file")
			}

			if _, statErr := os.Lstat(work); !errors.Is(statErr, os.ErrNotExist) {
				t.Errorf("work copy after the failed swap: %v, want no file", statErr)
			}
		})
	}
}

// stagedPath returns the path of the staged file of staged.
func stagedPath(t *testing.T, s *Store, staged storetest.StagedArea) string {
	t.Helper()

	path, err := s.areaPath(staged.Area)
	if err != nil {
		t.Fatalf("area path: %v", err)
	}

	return path
}

// mustWorkCopyPath returns the path of the work copy of the staged file path.
func mustWorkCopyPath(t *testing.T, path string) string {
	t.Helper()

	work, err := workCopyPath(path)
	if err != nil {
		t.Fatalf("work copy path: %v", err)
	}

	return work
}

// TestStaleHolderMakesNoWorkCopy proves the two checks of the fence before the
// store write lock, each alone. A holder that lost its claim does not touch
// the name of the work copy. A holder that loses its claim while it makes the
// copy does not write the first pass into it.
func TestStaleHolderMakesNoWorkCopy(t *testing.T) {
	t.Parallel()

	s := openSwapStore(t)
	staged := storetest.StageRestoreArea(t, s)
	path := stagedPath(t, s, staged)
	work := mustWorkCopyPath(t, path)
	ops := s.DurableOperationsPort()

	if err := ops.Release(t.Context(), getOperation(t, ops, staged.Swap.Operation).Claim); err != nil {
		t.Fatalf("release the claim: %v", err)
	}

	// A copy that starts clears the name first, so the file shows a start.
	if err := os.WriteFile(work, []byte("the copy of another holder"), 0o600); err != nil {
		t.Fatalf("write the file at the name of the work copy: %v", err)
	}

	_, err := s.ApplyRestoreArea(t.Context(), staged.Swap, staged.Area, backup.PlainSwap(false))
	if !errors.Is(err, durable.ErrClaimLost) {
		t.Fatalf("swap by a stale holder = %v, want ErrClaimLost", err)
	}

	if got := mustReadFile(t, work); string(got) != "the copy of another holder" {
		t.Error("the stale holder replaced the work copy")
	}

	if _, err = s.workCopy(t.Context(), path); err != nil {
		t.Fatalf("work copy: %v", err)
	}

	before := mustReadFile(t, work)

	err = s.copyDurableFirstPass(t.Context(), staged.Swap, staged.Area, path, work)
	if !errors.Is(err, durable.ErrClaimLost) {
		t.Fatalf("first pass of a stale holder = %v, want ErrClaimLost", err)
	}

	if !bytes.Equal(mustReadFile(t, work), before) {
		t.Error("the stale holder wrote the work copy")
	}
}

// TestWorkCopyOfAMissingStagedFile proves that a swap of a staged file that
// does not exist fails and makes no file.
func TestWorkCopyOfAMissingStagedFile(t *testing.T) {
	t.Parallel()

	s := openSwapStore(t)
	path := filepath.Join(t.TempDir(), "dustpan.db.stage-gone")

	if _, err := s.workCopy(t.Context(), path); err == nil {
		t.Error("work copy of a missing staged file = nil error, want a refusal")
	}

	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil || len(entries) != 0 {
		t.Errorf("files after the refusal = %v, %v; want none", entries, err)
	}
}
