package workspace_test

import (
	"context"
	"errors"
	"testing"

	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/workspace"
)

func TestCommitFenceTransactionOutcomes(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		refused bool
		err     error
		pending int
	}{
		{"definite refusal", true, workspace.ErrConcurrentModification, 0},
		{"unconfirmed refusal", false, workspace.ErrConcurrentModification, 1},
		{"timeout", false, context.DeadlineExceeded, 1},
		{"canceled", false, context.Canceled, 1},
		{"contradictory result", true, nil, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := unlockedFenceStage(t, stateDoc)
			var candidate workspace.StateVersion
			commit := func(ctx context.Context, w workspace.Workspace, sv workspace.StateVersion,
				expect workspace.StateVersionID, guard namespace.Fence,
			) (bool, error) {
				if ctx != t.Context() || w != s.w || expect != s.cur.ID || guard != s.fence || candidate.ID != "" ||
					!s.pending(ctx, &sv) {
					t.Fatal("transaction lost the snapshot or pending row, or ran twice")
				}
				candidate = sv
				assertStagedFence(t, &sv)

				return tc.refused, tc.err
			}
			err := s.f.sealed.CommitFenceForTest(t.Context(), s.w, s.cur, s.fence, commit)
			want := tc.err
			if want == nil {
				want = workspace.ErrInvalidState
			}
			if !errors.Is(err, want) || candidate.ID == "" {
				t.Fatalf("commit candidate %s: %v, want %v", candidate.ID, err, want)
			}
			s.assertAfterCommit(t, &candidate, tc.pending)
		})
	}
}

func (s *fenceStage) pending(ctx context.Context, sv *workspace.StateVersion) bool {
	row, err := s.f.store.GetStateVersion(ctx, sv.ID)

	return err == nil && row.Status == workspace.StatusPending && row.Content == sv.Content
}

func (s *fenceStage) assertAfterCommit(t *testing.T, candidate *workspace.StateVersion, pending int) {
	t.Helper()
	s.unchanged(t, pending)
	if pending == 1 {
		assertBlobHidesState(t, s.f, *candidate)
		return
	}
	_, err := s.f.store.GetStateVersion(t.Context(), candidate.ID)
	if !errors.Is(err, workspace.ErrStateVersionNotFound) {
		t.Fatalf("refused row: %v", err)
	}
	if r, err := s.f.blobs.Get(t.Context(), candidate.Content); err == nil {
		t.Fatalf("refused blob still exists, close: %v", r.Close())
	} else if !errors.Is(err, blob.ErrNotFound) {
		t.Fatal(err)
	}
}

func TestCommitFenceRequiresTransactionAndValidStage(t *testing.T) {
	t.Parallel()
	s := unlockedFenceStage(t, stateDoc)
	ctx := t.Context()
	err := s.f.sealed.CommitFenceForTest(ctx, s.w, s.cur, s.fence, nil)
	if !errors.Is(err, workspace.ErrMissingDependency) {
		t.Fatalf("missing transaction: %v", err)
	}
	s.unchanged(t, 0)
	stale := s.fence
	stale.FailoverVersion++
	commit := func(context.Context, workspace.Workspace, workspace.StateVersion,
		workspace.StateVersionID, namespace.Fence,
	) (bool, error) {
		t.Fatal("invoked transaction after failed staging")
		return false, nil
	}
	err = s.f.sealed.CommitFenceForTest(ctx, s.w, s.cur, stale, commit)
	if !errors.Is(err, namespace.ErrFenced) {
		t.Fatalf("stale fence: %v", err)
	}
	s.unchanged(t, 0)
}
