package inventory_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/api/refusal"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/collection"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/manuallock"
	"opendustpan.org/opendustpan/pkg/namespace"
)

var errCoveringDown = errors.New("manual lock store down")

// coveringLocks is a manual lock store that answers one covering lock, or an
// error, for every unit.
type coveringLocks struct {
	*memLocks

	lock manuallock.Lock
	err  error
}

func (c coveringLocks) CoveringLock(context.Context, collection.UnitRef) (manuallock.Lock, error) {
	if c.err != nil {
		return manuallock.Lock{}, c.err
	}

	return c.lock, nil
}

// GetLock answers the lock when it is on t, so the check of a move reads the
// source collection itself.
func (c coveringLocks) GetLock(_ context.Context, t manuallock.Target) (manuallock.Lock, error) {
	if c.err != nil {
		return manuallock.Lock{}, c.err
	}

	if c.lock.Target != t {
		return manuallock.Lock{}, manuallock.ErrNotLocked
	}

	return c.lock, nil
}

func (c coveringLocks) CoveringLocks(context.Context, collection.UnitRef) ([]manuallock.Lock, error) {
	if c.err != nil {
		return nil, c.err
	}

	return []manuallock.Lock{c.lock}, nil
}

// lockOf returns a manual lock of alice on target.
func lockOf(target manuallock.Target) manuallock.Lock {
	return manuallock.Lock{
		Since:  time.Date(2026, time.October, 19, 10, 0, 0, 0, time.UTC),
		Target: target, Holder: "alice", Reason: "change window closed",
	}
}

// lockService returns a factory for the manual lock service over store.
func lockService(
	t *testing.T,
	store coveringLocks,
	authz identity.Authorizer,
) func(namespace.Store) *manuallock.Service {
	t.Helper()

	return func(ns namespace.Store) *manuallock.Service {
		svc, err := manuallock.NewService(manuallock.Config{
			Store: store, Namespaces: ns, Authorizer: authz, Phases: nil, Now: nil,
		})
		if err != nil {
			t.Fatalf("manual lock service: %v", err)
		}

		return svc
	}
}

// moveCase is one case of the move out of a collection: the manual lock store,
// whether the caller holds unit:manage, the expected status, a text that the
// answer must hold, and the text that the audit version must hold.
type moveCase struct {
	name       string
	store      coveringLocks
	canManage  bool
	wantStatus int
	wantText   string
	wantAudit  string
}

// checkMoveCase checks the answer, the unit and the audit entry of one case.
func checkMoveCase(t *testing.T, tc moveCase, f moveFixture, rec *httptest.ResponseRecorder) {
	t.Helper()

	if rec.Code != tc.wantStatus {
		t.Fatalf("status = %d, want %d: %s", rec.Code, tc.wantStatus, rec.Body.String())
	}

	if tc.wantText != "" && !strings.Contains(rec.Body.String(), tc.wantText) {
		t.Errorf("body = %s, want it to name %q", rec.Body.String(), tc.wantText)
	}

	if moved := f.store.members[f.unitRef] == "new"; moved != (tc.wantStatus == http.StatusOK) {
		t.Errorf("unit moved = %v after status %d", moved, rec.Code)
	}

	if tc.wantStatus != http.StatusOK {
		if len(f.store.entries) != 0 {
			t.Errorf("audit entries after a refused move = %d, want 0", len(f.store.entries))
		}

		return
	}

	if len(f.store.entries) != 1 {
		t.Fatalf("audit entries = %d, want 1", len(f.store.entries))
	}

	version := f.store.entries[0].Version
	if got := strings.Contains(version, "manual-lock"); got != (tc.wantAudit != "") {
		t.Errorf("audit version = %q, want manual-lock named = %v", version, tc.wantAudit != "")
	}

	if !strings.Contains(version, tc.wantAudit) {
		t.Errorf("audit version = %q, want it to hold %q", version, tc.wantAudit)
	}
}

// TestMoveOutOfALockedCollection proves a unit moves out of a collection that
// has a manual lock only for a caller with unit:manage on the unit, that the
// refusal names the lock, and that the audit entry of an allowed move names it.
// A lock on the unit, on another collection or on the namespace does not stop
// the move, and a lock that cannot be read does.
func TestMoveOutOfALockedCollection(t *testing.T) {
	t.Parallel()

	old := manuallock.CollectionTarget(collection.Ref{Namespace: "acme", Name: "old"})
	other := manuallock.CollectionTarget(collection.Ref{Namespace: "acme", Name: "new"})
	unit := manuallock.UnitTarget(collection.UnitRef{Namespace: "acme", Tool: "pulumi", Name: "web/prod"})
	space := manuallock.NamespaceTarget("acme")

	covered := func(target manuallock.Target) coveringLocks {
		return coveringLocks{memLocks: nil, lock: lockOf(target), err: nil}
	}
	failing := func(err error) coveringLocks {
		none := manuallock.UnitTarget(collection.UnitRef{Namespace: "", Tool: "", Name: ""})

		return coveringLocks{
			memLocks: nil,
			lock:     manuallock.Lock{Since: time.Time{}, Target: none, Holder: "", Reason: ""},
			err:      err,
		}
	}

	conflict := "is in collection acme/old, which has a manual lock by alice"
	cases := []moveCase{
		{"locked collection, caller without unit:manage", covered(old), false, http.StatusConflict, conflict, ""},
		{"locked collection, caller with unit:manage", covered(old), true, http.StatusOK, "", "manual-lock=old"},
		{"lock on the unit", covered(unit), false, http.StatusOK, "", ""},
		{"lock on the other collection", covered(other), false, http.StatusOK, "", ""},
		{"lock on the namespace", covered(space), false, http.StatusOK, "", ""},
		{"no lock", failing(manuallock.ErrNotLocked), false, http.StatusOK, "", ""},
		{"lock cannot be read", failing(errCoveringDown), true, http.StatusInternalServerError, "", ""},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			tc.store.memLocks = newMemLocks()

			var authz identity.Authorizer = objectDenier{action: identity.ActionUnitManage, object: "pulumi:acme/web/prod"}
			if tc.canManage {
				authz = objectDenier{action: "", object: ""}
			}

			f := newMoveFixtureFull(t, authz, allowMoves{}, nil, lockService(t, tc.store, authz))

			checkMoveCase(t, tc, f, f.move(t, "new"))
		})
	}
}

// failManageAuthz fails the unit:manage check with err and allows the rest.
type failManageAuthz struct {
	identity.Authorizer

	err error
}

func (a failManageAuthz) Authorize(
	_ context.Context, _ identity.Principal, action identity.Action, _ identity.Object,
) error {
	if action == identity.ActionUnitManage {
		return a.err
	}

	return nil
}

// TestMoveOutWhenTheAuthorizerFails proves that a move out of a locked
// collection does not go on when the Authorizer fails, and that the audit entry
// tells an outage from another error.
func TestMoveOutWhenTheAuthorizerFails(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		err    error
		status int
		reason string
	}{
		{errCoveringDown, http.StatusInternalServerError, refusal.ReasonFailed},
		{namespace.ErrUnavailable, http.StatusServiceUnavailable, refusal.ReasonStoreLost},
	} {
		old := manuallock.CollectionTarget(collection.Ref{Namespace: "acme", Name: "old"})
		store := coveringLocks{memLocks: newMemLocks(), lock: lockOf(old), err: nil}
		authz := failManageAuthz{Authorizer: objectDenier{action: "", object: ""}, err: tc.err}
		f := newMoveFixtureFull(t, authz, allowMoves{}, nil, lockService(t, store, authz))

		if rec := f.move(t, "new"); rec.Code != tc.status || f.store.members[f.unitRef] != "old" {
			t.Fatalf("status = %d, collection %s, want %d and no move: %s",
				rec.Code, f.store.members[f.unitRef], tc.status, rec.Body.String())
		}

		f.audit.mu.Lock()
		denied := append([]audit.Entry(nil), f.audit.entries...)
		f.audit.mu.Unlock()

		if len(denied) != 1 || denied[0].Outcome != audit.OutcomeDenied ||
			!strings.HasPrefix(denied[0].Reason, tc.reason) {
			t.Fatalf("denied audit entries = %+v, want one with reason %q", denied, tc.reason)
		}
	}
}

// TestMoveOutRefusalTextIsExact proves the exact error code and message of a
// refused move out of a locked collection. The message names the lock and the
// route that removes it.
func TestMoveOutRefusalTextIsExact(t *testing.T) {
	t.Parallel()

	old := manuallock.CollectionTarget(collection.Ref{Namespace: "acme", Name: "old"})
	store := coveringLocks{memLocks: newMemLocks(), lock: lockOf(old), err: nil}

	var authz identity.Authorizer = objectDenier{action: identity.ActionUnitManage, object: "pulumi:acme/web/prod"}
	f := newMoveFixtureFull(t, authz, allowMoves{}, nil, lockService(t, store, authz))

	rec := f.move(t, "new")
	if rec.Code != http.StatusConflict {
		t.Fatalf("status = %d, want %d: %s", rec.Code, http.StatusConflict, rec.Body.String())
	}

	var body struct {
		Message   string `json:"message"`
		ErrorCode string `json:"errorCode"`
	}

	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("body %q: %v", rec.Body.String(), err)
	}

	const wantCode = "lock.locked"

	const wantMessage = "stack or workspace acme/web/prod is in collection acme/old, which has a manual lock " +
		"by alice since 2026-10-19T10:00:00Z: change window closed: moving it out of the collection " +
		"needs unit:manage on it. To remove the lock, the holder sends DELETE " +
		"/api/dustpan/v1/namespaces/acme/collections/old/lock."

	if body.ErrorCode != wantCode {
		t.Errorf("errorCode = %q, want %q", body.ErrorCode, wantCode)
	}

	if body.Message != wantMessage {
		t.Errorf("message = %q, want %q", body.Message, wantMessage)
	}
}
