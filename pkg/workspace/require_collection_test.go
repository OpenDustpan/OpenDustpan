package workspace_test

import (
	"errors"
	"testing"

	"opendustpan.org/opendustpan/pkg/collection"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// putInCollection makes the store report the workspace of f as a member of a
// collection.
func putInCollection(f fixture) {
	f.store.mu.Lock()
	defer f.store.mu.Unlock()

	f.store.placements[f.ws.ID] = memPlacement("acme")
}

// removeFromCollection makes the store report the workspace of f as a member
// of no collection.
func removeFromCollection(f fixture) {
	f.store.mu.Lock()
	defer f.store.mu.Unlock()

	delete(f.store.placements, f.ws.ID)
}

// TestLockForJobInCollection proves the lock of a workspace that a collection
// must hold. A workspace in no collection takes no lock and the refusal writes
// nothing. The lock is the only write that the case reaches, so removing the
// membership check makes the first case fail.
func TestLockForJobInCollection(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		member   bool
		holder   string
		wantErr  error
		wantHeld bool
	}{
		{name: "no collection", member: false, holder: "alice", wantErr: collection.ErrNoCollection, wantHeld: false},
		{
			name:     "no collection and no holder",
			member:   false,
			holder:   "",
			wantErr:  workspace.ErrNotLocked,
			wantHeld: false,
		},
		{name: "in a collection", member: true, holder: "alice", wantErr: nil, wantHeld: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newFixture(t)
			if tc.member {
				putInCollection(f)
			} else {
				removeFromCollection(f)
			}

			_, err := f.svc.LockForJobInCollection(t.Context(), f.ws.ID, tc.holder, "plan", "")
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("err = %v, want %v", err, tc.wantErr)
			}

			got, getErr := f.svc.GetByID(t.Context(), f.ws.ID)
			if getErr != nil {
				t.Fatalf("get: %v", getErr)
			}

			if got.Lock.Locked() != tc.wantHeld {
				t.Errorf("locked = %v, want %v", got.Lock.Locked(), tc.wantHeld)
			}
		})
	}
}

// TestLockForJobInCollectionRechecksOnTheWriteRead proves that the write of
// the lock checks the membership on its own read. A removal that commits after
// the first read, and before the read of the write, takes no lock. Removing the
// check inside the write makes this test fail.
func TestLockForJobInCollectionRechecksOnTheWriteRead(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	putInCollection(f)

	f.store.mu.Lock()
	f.store.afterGetByID = func(call int) {
		if call == 1 {
			removeFromCollection(f)
		}
	}
	f.store.getByIDCalls = 0
	f.store.mu.Unlock()

	_, err := f.svc.LockForJobInCollection(t.Context(), f.ws.ID, "alice", "plan", "")
	if !errors.Is(err, collection.ErrNoCollection) {
		t.Fatalf("err = %v, want %v", err, collection.ErrNoCollection)
	}

	got, getErr := f.svc.GetByID(t.Context(), f.ws.ID)
	if getErr != nil {
		t.Fatalf("get: %v", getErr)
	}

	if got.Lock.Locked() {
		t.Error("the workspace is locked after a refused lock")
	}
}

// TestBeginStateRequireCollection proves a declare that requires a collection
// writes no state version for a workspace in no collection, and that a declare
// that does not require one is unchanged.
func TestBeginStateRequireCollection(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		member  bool
		require bool
		wantErr error
	}{
		{name: "required, no collection", member: false, require: true, wantErr: collection.ErrNoCollection},
		{name: "required, in a collection", member: true, require: true, wantErr: nil},
		{name: "not required, no collection", member: false, require: false, wantErr: nil},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := lockedFixture(t)
			if tc.member {
				putInCollection(f)
			} else {
				removeFromCollection(f)
			}

			in := newState("l1", 1, "{\"v\":1}")
			begin := f.svc.BeginState
			if tc.require {
				begin = f.svc.BeginStateInCollection
			}

			_, err := begin(t.Context(), f.ws.ID, "alice", in, authority(forcedOnly(), nil))
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("err = %v, want %v", err, tc.wantErr)
			}

			if tc.wantErr != nil {
				requireNoPending(t, f)
			}
		})
	}
}

// requireNoPending fails the test when the workspace of f holds a pending
// state version.
func requireNoPending(t *testing.T, f fixture) {
	t.Helper()

	if n, err := f.store.CountPendingStateVersions(t.Context(), f.ws.ID); err != nil || n != 0 {
		t.Errorf("pending versions = %d, %v, want 0", n, err)
	}
}

// TestLockForJobInCollectionRecordsTheToken proves that the lock keeps the
// token that the request context names, and that a request with no token
// leaves it empty. The TFE declare reads this field to tell the token that
// took the lock from another token of the same subject. It fails when the
// service stops recording the token.
func TestLockForJobInCollectionRecordsTheToken(t *testing.T) {
	t.Parallel()

	for _, tokenID := range []string{"tok-a", ""} {
		t.Run("token "+tokenID, func(t *testing.T) {
			t.Parallel()

			f := newFixture(t)
			putInCollection(f)

			ctx := workspace.WithLockToken(t.Context(), tokenID)
			if _, err := f.svc.LockForJobInCollection(ctx, f.ws.ID, "alice", "plan", ""); err != nil {
				t.Fatalf("lock: %v", err)
			}

			got, err := f.svc.GetByID(t.Context(), f.ws.ID)
			if err != nil {
				t.Fatalf("get: %v", err)
			}

			if got.Lock.TokenID != tokenID {
				t.Fatalf("lock token = %q, want %q", got.Lock.TokenID, tokenID)
			}
		})
	}
}

// TestLockForJobInCollectionRecordsTheJob proves that the lock keeps the job ID
// of the caller, so the declare and the unlock can tell the job from another
// job of the same subject.
func TestLockForJobInCollectionRecordsTheJob(t *testing.T) {
	t.Parallel()

	for _, jobID := range []string{"job-a", ""} {
		t.Run("job "+jobID, func(t *testing.T) {
			t.Parallel()

			f := newFixture(t)
			putInCollection(f)

			if _, err := f.svc.LockForJobInCollection(t.Context(), f.ws.ID, "alice", "plan", jobID); err != nil {
				t.Fatalf("lock: %v", err)
			}

			got, err := f.svc.GetByID(t.Context(), f.ws.ID)
			if err != nil {
				t.Fatalf("get: %v", err)
			}

			if got.Lock.JobID != jobID {
				t.Fatalf("lock job = %q, want %q", got.Lock.JobID, jobID)
			}
		})
	}
}

// TestUnlockByTokenNeedsTheTokenOfTheLock is the hostile table of the unlock
// that names its token. The holder subject is the same in each row, so only
// the token and the job decide. Each refusal leaves the lock held.
func TestUnlockByTokenNeedsTheTokenOfTheLock(t *testing.T) {
	t.Parallel()

	tests := []unlockCase{
		unlockRow("same token", [2]string{"tok-a", ""}, [2]string{"tok-a", ""}, "alice", outcomeReleased),
		unlockRow(
			"another token of the subject",
			[2]string{"tok-a", ""},
			[2]string{"tok-b", ""},
			"alice",
			outcomeMismatch,
		),
		unlockRow("no token against a token lock", [2]string{"tok-a", ""}, [2]string{"", ""}, "alice", outcomeMismatch),
		unlockRow(
			"token against a lock with no token",
			[2]string{"", ""},
			[2]string{"tok-b", ""},
			"alice",
			outcomeMismatch,
		),
		unlockRow(
			"no token against a lock with no token",
			[2]string{"", ""},
			[2]string{"", ""},
			"alice",
			outcomeReleased,
		),
		unlockRow("same job", [2]string{"", "job-a"}, [2]string{"", "job-a"}, "alice", outcomeReleased),
		unlockRow("another job", [2]string{"", "job-a"}, [2]string{"", "job-b"}, "alice", outcomeMismatch),
		unlockRow(
			"job against a lock with no job",
			[2]string{"", ""},
			[2]string{"", "job-b"},
			"alice",
			outcomeMismatch,
		),
		unlockRow("empty call against a lock with a token and job",
			[2]string{"tok-a", "job-a"}, [2]string{"", ""}, "alice", outcomeMismatch),
		// Another subject is refused by the holder rule, whatever its token or
		// job says. The refusal is ErrLockedByOther and not a token mismatch.
		unlockRow(
			"another subject with the same token",
			[2]string{"tok-a", ""},
			[2]string{"tok-a", ""},
			"bob",
			outcomeOtherSubject,
		),
		unlockRow(
			"another subject with the same job",
			[2]string{"", "job-a"},
			[2]string{"", "job-a"},
			"bob",
			outcomeOtherSubject,
		),
		unlockRow(
			"another subject with no token and no lock token",
			[2]string{"", ""},
			[2]string{"", ""},
			"bob",
			outcomeOtherSubject,
		),
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			checkUnlockCase(t, tc)
		})
	}
}

const (
	outcomeReleased     = "released"
	outcomeMismatch     = "mismatch"
	outcomeOtherSubject = "other subject"
)

// unlockCase is one row of TestUnlockByTokenNeedsTheTokenOfTheLock.
type unlockCase struct {
	name      string
	lockToken string
	lockJob   string
	token     string
	job       string
	by        string
	outcome   string
}

// unlockRow builds a row. The lock names (lockToken, lockJob) come first, then
// the caller (token, job), then the subject that unlocks. The outcome is one of
// the outcome constants. The lock holder is alice.
func unlockRow(name string, lock, caller [2]string, by, outcome string) unlockCase {
	return unlockCase{
		name: name, lockToken: lock[0], lockJob: lock[1], token: caller[0], job: caller[1], by: by, outcome: outcome,
	}
}

func checkUnlockCase(t *testing.T, tc unlockCase) {
	t.Helper()

	f := newFixture(t)
	putInCollection(f)

	lockCtx := workspace.WithLockToken(t.Context(), tc.lockToken)
	if _, err := f.svc.LockForJobInCollection(lockCtx, f.ws.ID, "alice", "plan", tc.lockJob); err != nil {
		t.Fatalf("lock: %v", err)
	}

	ctx := workspace.WithLockToken(workspace.WithJob(t.Context(), tc.job), tc.token)
	_, err := f.svc.Unlock(ctx, f.ws.ID, tc.by)

	got, getErr := f.svc.GetByID(t.Context(), f.ws.ID)
	if getErr != nil {
		t.Fatalf("get: %v", getErr)
	}

	if tc.outcome == outcomeReleased {
		if err != nil || got.Lock.Locked() {
			t.Fatalf("unlock = %v, locked = %v, want a release", err, got.Lock.Locked())
		}

		return
	}

	if !errors.Is(err, workspace.ErrLockedByOther) {
		t.Fatalf("unlock error = %v, want ErrLockedByOther", err)
	}

	if mismatch := errors.Is(err, workspace.ErrLockTokenMismatch); mismatch != (tc.outcome == outcomeMismatch) {
		t.Fatalf("unlock error = %v, token mismatch = %v, want outcome %q", err, mismatch, tc.outcome)
	}

	if !got.Lock.Locked() {
		t.Fatal("the refused unlock released the lock")
	}
}

// TestUnlockWithoutATokenKeepsTheHolderRule proves that a request that names
// no token (the HTTP backend) still releases a lock by its holder alone.
func TestUnlockWithoutATokenKeepsTheHolderRule(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	putInCollection(f)

	lockCtx := workspace.WithLockToken(t.Context(), "tok-a")
	if _, err := f.svc.LockForJobInCollection(lockCtx, f.ws.ID, "alice", "plan", ""); err != nil {
		t.Fatalf("lock: %v", err)
	}

	if _, err := f.svc.Unlock(t.Context(), f.ws.ID, "alice"); err != nil {
		t.Fatalf("unlock: %v", err)
	}
}
