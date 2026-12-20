package workspace_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// restoreInterleave lets a second instance complete a restore after the
// first has copied the blob, but before the first starts its transaction.
type restoreInterleave struct {
	workspace.StateStore

	before    func()
	duplicate workspace.StateVersionID
}

func (s *restoreInterleave) FinalizeStateVersion(
	ctx context.Context, sv workspace.StateVersion, fence namespace.Fence,
) error {
	s.before()

	err := s.StateStore.FinalizeStateVersion(ctx, sv, fence)
	if errors.Is(err, workspace.ErrAlreadyRestored) {
		s.duplicate = sv.ID
	}

	return err
}

func (s *restoreInterleave) FinalizeRestore(
	ctx context.Context, sv workspace.StateVersion, fence namespace.Fence,
	expect *workspace.StateVersionID, e audit.Entry,
) error {
	s.before()

	err := s.StateStore.FinalizeRestore(ctx, sv, fence, expect, e)
	if errors.Is(err, workspace.ErrAlreadyRestored) {
		s.duplicate = sv.ID
	}

	return err
}

// TestRestoreAcrossInstancesWritesOnce forces both services past their local
// retry check. Only the transaction can prevent a second restored version.
func TestRestoreAcrossInstancesWritesOnce(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	f := newCrashFixture(t, nil, nil)
	cfg, winner, ws := f.config, f.service, f.ws

	src := f.pushRestoreInput(t, 1, `{"version":4,"serial":1}`)
	f.pushRestoreInput(t, 2, `{"version":4,"serial":2}`)

	var first workspace.StateVersion

	interleave := &restoreInterleave{StateStore: cfg.States, duplicate: "", before: func() {
		t.Helper()

		var restoreErr error

		first, restoreErr = winner.Restore(ctx, ws.ID, src.ID, "alice", restoreTemplate(ws))
		if restoreErr != nil {
			t.Fatalf("winning restore: %v", restoreErr)
		}
	}}
	cfg.States = interleave

	other, err := workspace.NewService(cfg)
	if err != nil {
		t.Fatal(err)
	}

	got, err := other.Restore(ctx, ws.ID, src.ID, "alice", restoreTemplate(ws))
	if err != nil {
		t.Fatalf("duplicate restore: %v", err)
	}

	f.checkDiscardedRestore(t, interleave.duplicate)
	checkRestored(t, first, src)

	current, err := winner.Current(ctx, ws.ID)
	if err != nil {
		t.Fatal(err)
	}

	if got.ID != first.ID || current.ID != first.ID {
		t.Fatalf("duplicate = %s, current = %s, want winning restore %s", got.ID, current.ID, first.ID)
	}

	_, total, err := winner.History(ctx, ws.ID, workspace.Page{Limit: 0, Offset: 0})
	if err != nil || total != 3 {
		t.Fatalf("history total = %d, %v, want two uploads and one restore", total, err)
	}
}

func (f *crashFixture) pushRestoreInput(t *testing.T, serial int64, content string) workspace.StateVersion {
	t.Helper()
	pending := f.beginCrash(t, newState("lineage-1", serial, content))
	version, err := f.service.Upload(t.Context(), pending.Version.ID, pending.Upload, strings.NewReader(content))
	if err != nil {
		t.Fatal(err)
	}
	return version
}

func (f *crashFixture) checkDiscardedRestore(t *testing.T, id workspace.StateVersionID) {
	t.Helper()
	if id == "" {
		t.Fatal("the second finalize did not report ErrAlreadyRestored")
	}
	_, err := f.sql.GetStateVersion(t.Context(), id)
	if !errors.Is(err, workspace.ErrStateVersionNotFound) {
		t.Fatalf("duplicate lookup = %v, want ErrStateVersionNotFound", err)
	}
	if n := len(listWorkspaceBlobs(t, f.blobs, f.ws.ID)); n != 3 {
		t.Fatalf("stored blobs = %d, want two uploads and one restore", n)
	}
	assertContentReferenced(t, f.blobs, f.sql, f.ws.ID)
}
