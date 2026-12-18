package workspace_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// bindingCase is one row of the hostile table of a state write under a lock
// that names the token or the job that took it. The lock holder is alice.
type bindingCase struct {
	name string
	// lockToken and lockJob are the token and the job that take the lock.
	lockToken, lockJob string
	// named reports whether the write names its token with WithLockToken.
	named bool
	// token and job are the caller of the write.
	token, job string
	// lockHolder is the subject that takes the lock.
	lockHolder string
	// want is nil, ErrLockTokenMismatch, or ErrLockedByOther for a refusal
	// by subject that is not a refusal by token.
	want error
}

// bindRow builds a row: the lock (token, job), whether the write names its
// token, the caller (token, job), the subject that takes the lock and the
// error the write must match.
func bindRow(name string, lock [2]string, named bool, caller [2]string, holder string, want error) bindingCase {
	return bindingCase{
		name: name, lockToken: lock[0], lockJob: lock[1], named: named, token: caller[0], job: caller[1],
		lockHolder: holder, want: want,
	}
}

// bindingCases returns the hostile table. Each row is a caller that the
// binding of the lock must refuse or let pass on its own.
func bindingCases() []bindingCase {
	mismatch := workspace.ErrLockTokenMismatch

	return []bindingCase{
		bindRow("the token that took the lock", [2]string{"tok-a", ""}, true, [2]string{"tok-a", ""}, "alice", nil),
		bindRow("another token of the same subject", [2]string{"tok-a", ""}, true, [2]string{"tok-b", ""}, "alice",
			mismatch),
		bindRow("a caller with an empty token ID", [2]string{"tok-a", ""}, true, [2]string{"", ""}, "alice", mismatch),
		bindRow("a caller that names no token", [2]string{"tok-a", ""}, false, [2]string{"tok-a", ""}, "alice",
			mismatch),
		bindRow("the job that took the lock", [2]string{"", "job-a"}, true, [2]string{"", "job-a"}, "alice", nil),
		bindRow("another job of the same subject", [2]string{"", "job-a"}, true, [2]string{"", "job-b"}, "alice",
			mismatch),
		bindRow("an access token under a job lock", [2]string{"", "job-a"}, true, [2]string{"tok-a", ""}, "alice",
			mismatch),
		bindRow("a job token under an access token lock", [2]string{"tok-a", ""}, true, [2]string{"", "job-a"},
			"alice", mismatch),
		// A lock with no stored token and no job keeps the subject rule.
		bindRow("any token under a lock with no binding", [2]string{"", ""}, true, [2]string{"tok-b", ""}, "alice",
			nil),
		bindRow("the token of a lock of another subject", [2]string{"tok-a", ""}, true, [2]string{"tok-a", ""}, "bob",
			workspace.ErrLockedByOther),
	}
}

// lockFor takes the lock of the workspace of f for tc, and returns its ID.
func lockFor(t *testing.T, f fixture, tc bindingCase) string {
	t.Helper()

	putInCollection(f)

	lockCtx := workspace.WithLockToken(t.Context(), tc.lockToken)
	if _, err := f.svc.LockForJobInCollection(lockCtx, f.ws.ID, tc.lockHolder, "apply", tc.lockJob); err != nil {
		t.Fatalf("lock: %v", err)
	}

	got, err := f.svc.GetByID(t.Context(), f.ws.ID)
	if err != nil {
		t.Fatalf("get: %v", err)
	}

	return got.Lock.ID
}

// callerContext returns the context of the write of tc.
func callerContext(t *testing.T, tc bindingCase) context.Context {
	t.Helper()

	ctx := workspace.WithJob(t.Context(), tc.job)
	if tc.named {
		ctx = workspace.WithLockToken(ctx, tc.token)
	}

	return ctx
}

// checkBindingErr checks the error of one write against the row.
func checkBindingErr(t *testing.T, tc bindingCase, err error) {
	t.Helper()

	switch {
	case tc.want == nil && err != nil:
		t.Fatalf("write = %v, want success", err)
	case tc.want == nil:
		return
	case !errors.Is(err, tc.want):
		t.Fatalf("write = %v, want %v", err, tc.want)
	case !errors.Is(err, workspace.ErrLockedByOther):
		t.Fatalf("write = %v, want a match of ErrLockedByOther, which the adapters answer as a lock conflict", err)
	case tc.want == workspace.ErrLockedByOther && errors.Is(err, workspace.ErrLockTokenMismatch):
		t.Fatalf("write = %v, want a refusal by subject, not by token", err)
	}
}

// TestDeclareUnderABoundLockNeedsItsTokenOrJob declares state under a lock
// that names the token or the job that took it. Only that token or that job
// declares. Each other caller of the same subject gets ErrLockTokenMismatch
// and no pending version, also with the unlocked override on. The service
// runs alone here: no adapter checks the caller first. It fails when the
// declare stops comparing the binding of the lock, or when it lets a caller
// that names no token pass.
func TestDeclareUnderABoundLockNeedsItsTokenOrJob(t *testing.T) {
	t.Parallel()

	for _, tc := range bindingCases() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newFixture(t)
			lockFor(t, f, tc)

			allow := namespace.Overrides{Forced: true, Unlocked: true}
			record := func(workspace.Override) error { return nil }

			_, err := f.svc.BeginStateInCollection(
				callerContext(t, tc), f.ws.ID, "alice", newState("lin-bind", 1, "{}"), authority(allow, record),
			)
			checkBindingErr(t, tc, err)

			if tc.want != nil {
				requireNoPending(t, f)
			}
		})
	}
}

// TestStreamedWriteUnderABoundLockNeedsItsTokenOrJob is the same table for
// the streamed write of the HTTP backend. The write names the ID of the lock,
// as a client that read the lock info can. Only the token or the job that
// took the lock writes. It fails when the streamed write stops comparing the
// binding of the lock.
func TestStreamedWriteUnderABoundLockNeedsItsTokenOrJob(t *testing.T) {
	t.Parallel()

	for _, tc := range bindingCases() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newFixture(t)
			lockID := lockFor(t, f, tc)

			allow := namespace.Overrides{Forced: true, Unlocked: true}
			record := func(workspace.Override, int64) error { return nil }

			_, err := f.svc.WriteState(
				callerContext(t, tc), f.ws.ID,
				workspace.StreamInput{Holder: "alice", LockID: lockID, MD5: ""},
				streamAuthority(allow, record), strings.NewReader(`{"serial":1,"lineage":"lin-bind"}`),
			)
			checkBindingErr(t, tc, err)
		})
	}
}

// TestRestoreUnderABoundLockNeedsItsTokenOrJob is the same table for the
// restore of a state version. The restore under the lock of its subject makes
// a forced version, so only the token or the job that took the lock restores.
// The service runs alone here. It fails when the restore stops comparing the
// binding of the lock.
func TestRestoreUnderABoundLockNeedsItsTokenOrJob(t *testing.T) {
	t.Parallel()

	for _, tc := range bindingCases() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newFixture(t)

			mustLock(t, f, "alice")

			first := pushVersion(t, f, 1, "{\"v\":1}")
			pushVersion(t, f, 2, "{\"v\":2}")

			mustUnlock(t, f)
			lockFor(t, f, tc)

			_, err := f.svc.Restore(callerContext(t, tc), f.ws.ID, first.ID, "alice")
			checkBindingErr(t, tc, err)
		})
	}
}
