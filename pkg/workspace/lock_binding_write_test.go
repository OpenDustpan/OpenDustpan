package workspace_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/identity"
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

// bindRow builds a row of a caller that names its token: the lock (token,
// job), the caller (token, job), the subject that takes the lock and the error
// that the write must match.
func bindRow(name string, lock, caller [2]string, holder string, want error) bindingCase {
	return bindingCase{
		name: name, lockToken: lock[0], lockJob: lock[1], named: true, token: caller[0], job: caller[1],
		lockHolder: holder, want: want,
	}
}

// unnamed returns row for a caller that names no token with WithLockToken.
func unnamed(row bindingCase) bindingCase {
	row.named = false

	return row
}

// bindingCases returns the hostile table. Each row is a caller that the
// binding of the lock must refuse or let pass on its own.
func bindingCases() []bindingCase {
	mismatch := workspace.ErrLockTokenMismatch
	tokA, jobA := [2]string{"tok-a", ""}, [2]string{"", "job-a"}

	return []bindingCase{
		bindRow("the token that took the lock", tokA, tokA, "alice", nil),
		bindRow("another token of the same subject", tokA, [2]string{"tok-b", ""}, "alice", mismatch),
		bindRow("a caller with an empty token ID", tokA, [2]string{"", ""}, "alice", mismatch),
		unnamed(bindRow("a caller that names no token", tokA, tokA, "alice", mismatch)),
		bindRow("the job that took the lock", jobA, jobA, "alice", nil),
		bindRow("another job of the same subject", jobA, [2]string{"", "job-b"}, "alice", mismatch),
		bindRow("an access token under a job lock", jobA, tokA, "alice", mismatch),
		bindRow("a job token under an access token lock", tokA, jobA, "alice", mismatch),
		// A lock with no stored token and no job keeps the subject rule, but not
		// for a job: that lock is the lock of the person who started it.
		bindRow("any token under a lock with no binding", [2]string{"", ""}, [2]string{"tok-b", ""}, "alice", nil),
		bindRow("a job token under a lock with no binding", [2]string{"", ""}, jobA, "alice", mismatch),
		bindRow("the token of a lock of another subject", tokA, tokA, "bob", workspace.ErrLockedByOther),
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
	case !errors.Is(tc.want, workspace.ErrLockTokenMismatch) && errors.Is(err, workspace.ErrLockTokenMismatch):
		t.Fatalf("write = %v, want a refusal by subject, not by token", err)
	default:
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
				workspace.StreamInput{Holder: "alice", LockID: lockID, MD5: "", ExpectCurrent: nil},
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

			_, err := f.svc.Restore(callerContext(t, tc), f.ws.ID, first.ID, "alice", restoreTemplate(f.ws))
			checkBindingErr(t, tc, err)
		})
	}
}

// TestRestoreOfAFreeWorkspaceReleasesItsOwnLock restores a version of a free
// workspace from a caller that names its token, as the TFE handler does. The
// restore takes its own lock, which stores no token, and releases it. It fails
// when the release reads the token of the caller: the lock then stays.
func TestRestoreOfAFreeWorkspaceReleasesItsOwnLock(t *testing.T) {
	t.Parallel()

	f := newFixture(t)

	mustLock(t, f, "alice")

	first := pushVersion(t, f, 1, "{\"v\":1}")
	pushVersion(t, f, 2, "{\"v\":2}")

	mustUnlock(t, f)

	ctx := workspace.WithLockToken(t.Context(), "tok-a")
	if _, err := f.svc.Restore(ctx, f.ws.ID, first.ID, "alice", restoreTemplate(f.ws)); err != nil {
		t.Fatalf("restore: %v", err)
	}

	got, err := f.svc.GetByID(t.Context(), f.ws.ID)
	if err != nil {
		t.Fatalf("get: %v", err)
	}

	if got.Lock.Locked() {
		t.Fatalf("the workspace is locked by %+v after the restore, want free", got.Lock)
	}
}

// TestLockWithIDForJobBindsTheJob proves that a lock with a lock ID of the
// client, as the OpenTofu HTTP backend takes it, stores the job that took it. A
// write of state under it needs the same job, through the declare of the
// TFE-compatible API and through the streamed write of the HTTP backend. The
// person who started the job still releases the lock by its ID. It fails when the
// lock does not store the job.
func TestLockWithIDForJobBindsTheJob(t *testing.T) {
	t.Parallel()

	jobA := [2]string{"", "job-a"}
	mismatch := workspace.ErrLockTokenMismatch

	for _, tc := range []bindingCase{
		bindRow("the job that took the lock", jobA, jobA, "alice", nil),
		bindRow("another job of the same subject", jobA, [2]string{"", "job-b"}, "alice", mismatch),
		bindRow("an access token of the same subject", jobA, [2]string{"tok-a", ""}, "alice", mismatch),
		bindRow("a job under the lock of its person", [2]string{"", ""}, jobA, "alice", mismatch),
		bindRow("a person under a lock that stores no job", [2]string{"", ""}, [2]string{"tok-a", ""}, "alice", nil),
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			allow := namespace.Overrides{Forced: true, Unlocked: true}

			f := lockWithIDFor(t, tc)
			_, err := f.svc.BeginStateInCollection(
				callerContext(t, tc), f.ws.ID, "alice", newState("lin-bind", 1, "{}"),
				authority(allow, func(workspace.Override) error { return nil }),
			)
			checkBindingErr(t, tc, err)

			f = lockWithIDFor(t, tc)
			_, err = f.svc.WriteState(
				callerContext(t, tc), f.ws.ID,
				workspace.StreamInput{Holder: "alice", LockID: clientLockID, MD5: "", ExpectCurrent: nil},
				streamAuthority(allow, func(workspace.Override, int64) error { return nil }),
				strings.NewReader(`{"serial":1,"lineage":"lin-bind"}`),
			)
			checkBindingErr(t, tc, err)

			f = lockWithIDFor(t, tc)
			if _, err = f.svc.UnlockLock(t.Context(), f.ws.ID, clientLockID, "alice"); err != nil {
				t.Fatalf("unlock by the lock ID: %v", err)
			}
		})
	}
}

// clientLockID is a lock ID that the client of the HTTP backend chose.
const clientLockID = "lock-of-the-client"

// lockWithIDFor returns a fixture whose workspace has the lock of tc, taken as
// the HTTP backend takes it.
func lockWithIDFor(t *testing.T, tc bindingCase) fixture {
	t.Helper()

	f := newFixture(t)
	putInCollection(f)

	locked, err := f.svc.LockWithIDForJob(t.Context(), f.ws.ID, workspace.LockRequest{
		Holder: tc.lockHolder, Reason: "apply", LockID: clientLockID, JobID: tc.lockJob,
	})
	if err != nil {
		t.Fatalf("lock: %v", err)
	}

	if locked.Lock.JobID != tc.lockJob || locked.Lock.ID != clientLockID || locked.Lock.TokenID != "" {
		t.Errorf("lock = %+v, want the ID %q, the job %q and no token", locked.Lock, clientLockID, tc.lockJob)
	}

	return f
}

// releaseCase is one row of the hostile table of a release. The lock has the
// ID clientLockID, and the caller names this ID.
type releaseCase struct {
	name string
	// holder and lockJob are the subject and the job of the lock.
	holder, lockJob string
	// job is the job of the caller, whose subject is alice.
	job  string
	want error
}

// brokenJobToken returns a principal with the credential of a job token and no
// job ID.
func brokenJobToken() identity.Principal {
	var p identity.Principal

	p.Credential = identity.CredentialJobToken

	return p
}

// checkRelease takes the lock of tc, releases it with release as the caller of
// tc and proves the answer. After a refusal the lock is the same.
func checkRelease(t *testing.T, tc releaseCase, release func(ctx context.Context, f fixture) error) {
	t.Helper()

	f := lockWithIDFor(t, bindRow(tc.name, [2]string{"", tc.lockJob}, [2]string{"", tc.job}, tc.holder, tc.want))

	before, err := f.svc.GetByID(t.Context(), f.ws.ID)
	if err != nil {
		t.Fatalf("get: %v", err)
	}

	if err = release(workspace.WithJob(t.Context(), tc.job), f); !errors.Is(err, tc.want) {
		t.Fatalf("release = %v, want %v", err, tc.want)
	}

	after, err := f.svc.GetByID(t.Context(), f.ws.ID)
	if err != nil {
		t.Fatalf("get: %v", err)
	}

	if tc.want == nil && after.Lock.Locked() {
		t.Fatalf("lock = %+v, want free", after.Lock)
	}

	if tc.want != nil && after.Lock != before.Lock {
		t.Fatalf("lock = %+v, want %+v", after.Lock, before.Lock)
	}
}

// TestUnlockLockByAJobNeedsItsOwnLock releases a lock by its ID, with no token
// named, as the HTTP backend does. A job releases only its own lock. A person
// releases each lock of the same subject. The service runs alone here. It
// fails when the release stops comparing the job.
func TestUnlockLockByAJobNeedsItsOwnLock(t *testing.T) {
	t.Parallel()

	mismatch := workspace.ErrLockTokenMismatch

	for _, tc := range []releaseCase{
		{name: "the job of the lock", holder: "alice", lockJob: "job-a", job: "job-a", want: nil},
		{name: "another job", holder: "alice", lockJob: "job-a", job: "job-b", want: mismatch},
		{name: "a job and the lock of its person", holder: "alice", lockJob: "", job: "job-b", want: mismatch},
		{name: "a job and the lock of another person", holder: "bob", lockJob: "", job: "job-b", want: mismatch},
		{
			name: "a broken job token and a lock of no job", holder: "alice", lockJob: "", job: brokenJobToken().JobMark(),
			want: mismatch,
		},
		{name: "the person of the job", holder: "alice", lockJob: "job-a", job: "", want: nil},
		{name: "a person and a lock of no job", holder: "alice", lockJob: "", job: "", want: nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			checkRelease(t, tc, func(ctx context.Context, f fixture) error {
				_, err := f.svc.UnlockLock(ctx, f.ws.ID, clientLockID, "alice")

				return err
			})
		})
	}
}

// TestForceUnlockByAJobKeepsTheLockOfAnotherJob is the same table for the
// force-unlock, the way out of a person. The service runs alone here. It fails
// when the force-unlock stops comparing the job.
func TestForceUnlockByAJobKeepsTheLockOfAnotherJob(t *testing.T) {
	t.Parallel()

	mismatch := workspace.ErrLockTokenMismatch

	for _, tc := range []releaseCase{
		{name: "the job of the lock", holder: "alice", lockJob: "job-a", job: "job-a", want: nil},
		{name: "another job", holder: "alice", lockJob: "job-a", job: "job-b", want: mismatch},
		{name: "a job of another person", holder: "bob", lockJob: "job-a", job: "job-b", want: mismatch},
		{name: "a job and the lock of its person", holder: "alice", lockJob: "", job: "job-b", want: mismatch},
		{name: "a job and the lock of another person", holder: "bob", lockJob: "", job: "job-b", want: mismatch},
		{
			name: "a broken job token and a lock of no job", holder: "alice", lockJob: "", job: brokenJobToken().JobMark(),
			want: mismatch,
		},
		{name: "a person", holder: "bob", lockJob: "job-a", job: "", want: nil},
		{name: "a person and a lock of no job", holder: "bob", lockJob: "", job: "", want: nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			checkRelease(t, tc, func(ctx context.Context, f fixture) error {
				_, _, err := f.svc.ForceUnlock(ctx, f.ws.ID, "alice", noOverrides(), nil, forceEntry())

				return err
			})
		})
	}
}

// TestLockWithIDForJobRepeatsOnlyForItsJob sends a lock request again with the
// lock ID of job-a. Only job-a gets the lock. It fails when the repeat does
// not compare the job.
func TestLockWithIDForJobRepeatsOnlyForItsJob(t *testing.T) {
	t.Parallel()

	f := lockWithIDFor(t, bindRow("job-a", [2]string{"", "job-a"}, [2]string{"", "job-a"}, "alice", nil))

	for _, tc := range []struct {
		job  string
		want error
	}{
		{job: "job-a", want: nil},
		{job: "job-b", want: workspace.ErrLocked},
		{job: "", want: workspace.ErrLocked},
	} {
		_, err := f.svc.LockWithIDForJob(t.Context(), f.ws.ID, workspace.LockRequest{
			Holder: "alice", Reason: "apply", LockID: clientLockID, JobID: tc.job,
		})
		if !errors.Is(err, tc.want) {
			t.Errorf("repeat by job %q = %v, want %v", tc.job, err, tc.want)
		}
	}
}

// TestLockForJobStoresTheJob proves that a lock with a lock ID of the server
// stores the job that took it.
func TestLockForJobStoresTheJob(t *testing.T) {
	t.Parallel()

	f := newFixture(t)

	locked, err := f.svc.LockForJob(t.Context(), f.ws.ID, "alice", "apply", "job-a")
	if err != nil {
		t.Fatalf("lock: %v", err)
	}

	if locked.Lock.JobID != "job-a" || locked.Lock.TokenID != "" {
		t.Fatalf("lock = %+v, want the job job-a and no token", locked.Lock)
	}
}
