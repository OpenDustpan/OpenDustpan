package tfe_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"opendustpan.org/opendustpan/internal/api/tofuunit"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// removedAfterFirstReadWorkspaces is stubWorkspaces with a workspace that a
// collection holds until the first lock attempt and holds no more after it. The first
// lock loses the compare-and-swap, as a racing request does, and a later lock
// would win. The fixture counts the locks.
type removedAfterFirstReadWorkspaces struct {
	stubWorkspaces

	mu    sync.Mutex
	locks int
}

func (r *removedAfterFirstReadWorkspaces) GetByID(
	ctx context.Context, id workspace.ID,
) (workspace.Workspace, error) {
	w, err := r.stubWorkspaces.GetByID(ctx, id)
	if err != nil {
		return workspace.Workspace{}, err
	}

	r.mu.Lock()
	defer r.mu.Unlock()

	w.InCollection = r.locks == 0

	return w, nil
}

func (r *removedAfterFirstReadWorkspaces) LockForJobInCollection(
	ctx context.Context, id workspace.ID, holder, reason, jobID string,
) (workspace.Workspace, error) {
	r.mu.Lock()
	r.locks++
	first := r.locks == 1
	r.mu.Unlock()

	if first {
		return workspace.Workspace{}, workspace.ErrConcurrentModification
	}

	return r.stubWorkspaces.LockForJobInCollection(ctx, id, holder, reason, jobID)
}

func (r *removedAfterFirstReadWorkspaces) lockCalls() int {
	r.mu.Lock()
	defer r.mu.Unlock()

	return r.locks
}

// TestLockRetryChecksTheCollectionAgain proves the second check of the
// collection in the lock handler. The first lock loses the compare-and-swap,
// and the read for the retry shows that no collection holds the workspace. The
// handler answers 409 unit.no-collection, writes one denied entry, and does
// not call the service a second time. Removing the second requireMember call
// makes this test fail.
func TestLockRetryChecksTheCollectionAgain(t *testing.T) {
	t.Parallel()

	placer := &tofuunit.Placer{
		Rules: fixedRules{none: false}, Collections: fixedCollections{missing: false},
	}

	workspaces := &removedAfterFirstReadWorkspaces{stubWorkspaces: stubWorkspaces{}, mu: sync.Mutex{}, locks: 0}

	req := httptest.NewRequestWithContext(
		t.Context(), http.MethodPost, "/api/v2/workspaces/ws-test123/actions/lock", strings.NewReader(`{"data":{}}`),
	)
	req.Header.Set("Authorization", "Bearer test-token")

	rec := httptest.NewRecorder()
	entries := newTestAudit()
	newPlacedHandlerEntries(t, placer, workspaces, entries).ServeHTTP(rec, req)

	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "unit.no-collection") {
		t.Fatalf("lock = %d %s, want 409 with unit.no-collection", rec.Code, rec.Body.String())
	}

	if got := workspaces.lockCalls(); got != 1 {
		t.Errorf("service lock calls = %d, want 1", got)
	}

	if denied := deniedEntriesWithReason(entries, "workspace is in no collection"); len(denied) != 1 {
		t.Errorf("denied entries = %d, want 1", len(denied))
	}
}
