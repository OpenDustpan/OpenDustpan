package tfe_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// lockedByWorkspaces is a workspace port whose workspace is locked by holder
// and which counts the declares that reach it.
type lockedByWorkspaces struct {
	*writeCounter

	holder string
	// tokenID is the token that took the lock.
	tokenID string
	// jobID is the job whose job token took the lock.
	jobID string
}

func (l lockedByWorkspaces) GetByID(ctx context.Context, id workspace.ID) (workspace.Workspace, error) {
	w, err := l.writeCounter.GetByID(ctx, id)
	w.Lock = workspace.Lock{
		LockedAt: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
		ID:       "lock-1",
		Holder:   l.holder,
		Reason:   "",
		TokenID:  l.tokenID,
		JobID:    l.jobID,
	}

	return w, err
}

func (l lockedByWorkspaces) BeginStateInCollection(
	ctx context.Context, id workspace.ID, holder string, in workspace.NewState, auth workspace.Authority,
) (workspace.PendingState, error) {
	l.bump()

	return l.stubWorkspaces.BeginStateInCollection(ctx, id, holder, in, auth)
}

// TestUnlockedDeclareMeetsTheAccessLimit sends a state version declare from a
// caller that does not hold the lock to a guard that refuses with an access
// limit. The route answers 403 gate.limited with the limit ID and the version
// is never declared. It fails when the guard call is removed.
func TestUnlockedDeclareMeetsTheAccessLimit(t *testing.T) {
	t.Parallel()

	limited := guardRefusals()[1]

	for _, holder := range []string{"", "bob"} {
		t.Run("holder "+holder, func(t *testing.T) {
			t.Parallel()

			ws := lockedByWorkspaces{writeCounter: newWriteCounter(), holder: holder, tokenID: "", jobID: ""}
			guard := newFakeGuard(limited.err)

			req := createStateRequest(t, "/api/v2/workspaces/ws-test123/state-versions", stateCreateBody(1, "{}"))
			rec := httptest.NewRecorder()
			newGuardedHandler(t, ws, guard).ServeHTTP(rec, req)

			if rec.Code != http.StatusForbidden || ws.count() != 0 {
				t.Fatalf("declare answers %d with %d declares, want 403 and none: %s", rec.Code, ws.count(), rec.Body)
			}

			body := rec.Body.String()
			if !strings.Contains(body, "gate.limited") || !strings.Contains(body, string(limited.err.Record)) {
				t.Fatalf("body = %s, want the code gate.limited and the record %s", body, limited.err.Record)
			}

			if len(guard.seen) != 1 || guard.seen[0].Operation != gate.OperationUnlockedWrite ||
				guard.seen[0].Action != identity.ActionUnitWriteUnlocked {
				t.Fatalf("guard saw %+v, want one unlocked-write check", guard.seen)
			}
		})
	}
}

// TestLockedDeclareAsksNoGuard sends a declare from the holder of the lock.
// The lock met the gates, so the guard is not asked and the declare goes on.
func TestLockedDeclareAsksNoGuard(t *testing.T) {
	t.Parallel()

	ws := lockedByWorkspaces{writeCounter: newWriteCounter(), holder: "tester", tokenID: "tok-a", jobID: ""}
	guard := newFakeGuard(guardRefusals()[1].err)

	req := createStateRequest(t, "/api/v2/workspaces/ws-test123/state-versions", stateCreateBody(1, "{}"))
	req.Header.Set("Authorization", "Bearer token-a")

	rec := httptest.NewRecorder()
	newTwoTokenHandler(t, ws, guard).ServeHTTP(rec, req)

	if rec.Code != http.StatusCreated || ws.count() != 1 || len(guard.seen) != 0 {
		t.Fatalf("declare answers %d with %d declares and %d checks, want 201, 1 and 0: %s",
			rec.Code, ws.count(), len(guard.seen), rec.Body)
	}
}
