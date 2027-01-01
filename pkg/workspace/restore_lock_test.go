package workspace_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// restoreLockJob is the job of the lock of a restore in these tests.
const restoreLockJob = "job-1"

// lockAsRestore gives the workspace of f the lock of a restore, and returns the
// lock. The holder is the reserved subject. The lock stores the job too, which a
// restore never does: so a test shows the check of the holder alone, as if the
// rule about the stored job failed.
func lockAsRestore(t *testing.T, f fixture) workspace.Lock {
	t.Helper()

	putInCollection(f)

	got, err := f.svc.LockForJobInCollection(
		t.Context(), f.ws.ID, workspace.RestoreLockHolder, "the lock of a restore", restoreLockJob,
	)
	if err != nil {
		t.Fatalf("lock: %v", err)
	}

	if !got.Lock.SetByRestore() || got.Lock.JobID != restoreLockJob {
		t.Fatalf("lock = %+v, want the lock of a restore", got.Lock)
	}

	return got.Lock
}

// TestNobodyHoldsTheLockOfARestore calls the service as a caller that passed
// each other layer: it has the reserved subject, it is the job that the lock
// names, and it names the ID of the lock. The service refuses a forced release by any job
// and refuses the other calls by the name of the holder. The lock stays.
func TestNobodyHoldsTheLockOfARestore(t *testing.T) {
	t.Parallel()

	const holder = workspace.RestoreLockHolder

	allow := namespace.Overrides{Forced: true, Unlocked: true}

	calls := map[string]func(context.Context, *testing.T, fixture, workspace.Lock) error{
		"lock again": func(ctx context.Context, _ *testing.T, f fixture, l workspace.Lock) error {
			_, err := f.svc.LockWithIDForJob(ctx, f.ws.ID, workspace.LockRequest{
				Holder: holder, Reason: "apply", LockID: l.ID, JobID: restoreLockJob,
			})

			return err
		},
		"unlock": func(ctx context.Context, _ *testing.T, f fixture, _ workspace.Lock) error {
			_, err := f.svc.Unlock(ctx, f.ws.ID, holder)

			return err
		},
		"unlock by ID": func(ctx context.Context, _ *testing.T, f fixture, l workspace.Lock) error {
			_, err := f.svc.UnlockLock(ctx, f.ws.ID, l.ID, holder)

			return err
		},
		"force-unlock by the old job": func(ctx context.Context, _ *testing.T, f fixture, l workspace.Lock) error {
			_, _, err := f.svc.ForceUnlockLock(
				ctx,
				f.ws.ID,
				l,
				"alice",
				allow,
				func() error { return nil },
				forceEntry(),
			)

			return err
		},
		"unlock by the old job": func(ctx context.Context, _ *testing.T, f fixture, l workspace.Lock) error {
			_, err := f.svc.UnlockLock(ctx, f.ws.ID, l.ID, "alice")

			return err
		},
		"declare": func(ctx context.Context, _ *testing.T, f fixture, _ workspace.Lock) error {
			_, err := f.svc.BeginStateInCollection(ctx, f.ws.ID, holder, newState("lin", 1, "{}"),
				authority(allow, func(workspace.Override) error { return nil }))

			return err
		},
		"streamed write": func(ctx context.Context, _ *testing.T, f fixture, l workspace.Lock) error {
			_, err := f.svc.WriteState(ctx, f.ws.ID,
				workspace.StreamInput{Holder: holder, LockID: l.ID, MD5: "", ExpectCurrent: nil},
				streamAuthority(allow, func(workspace.Override, int64) error { return nil }),
				strings.NewReader(`{"serial":1,"lineage":"lin"}`))

			return err
		},
	}

	for name, call := range calls {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newFixture(t)
			lock := lockAsRestore(t, f)
			ctx := workspace.WithLockToken(workspace.WithJob(t.Context(), restoreLockJob), "")

			err := call(ctx, t, f, lock)
			if name == "force-unlock by the old job" {
				if !errors.Is(err, workspace.ErrJobWrite) {
					t.Fatalf("forced release = %v, want ErrJobWrite", err)
				}
			} else if !errors.Is(err, workspace.ErrLockedByOther) && !errors.Is(err, workspace.ErrLocked) {
				t.Fatalf("%s = %v, want a refusal that names the lock", name, err)
			}

			requireRestoreLock(t, f, lock)
		})
	}
}

// TestRestoreOfAVersionUnderTheLockOfARestore proves that no caller restores a
// state version under the lock of a restore. The caller has the subject of the lock and
// no job, because an earlier rule refuses each job.
func TestRestoreOfAVersionUnderTheLockOfARestore(t *testing.T) {
	t.Parallel()

	f := newFixture(t)

	mustLock(t, f, "alice")

	first := pushVersion(t, f, 1, "{\"v\":1}")
	pushVersion(t, f, 2, "{\"v\":2}")

	mustUnlock(t, f)

	lock := lockAsRestore(t, f)

	_, err := f.svc.Restore(t.Context(), f.ws.ID, first.ID, workspace.RestoreLockHolder, restoreTemplate(f.ws))
	if !errors.Is(err, workspace.ErrLockedByOther) {
		t.Fatalf("restore = %v, want ErrLockedByOther", err)
	}

	// The check of the binding of the lock refuses this call too, with its own
	// error. The refusal must come from the check of the holder.
	if errors.Is(err, workspace.ErrLockTokenMismatch) {
		t.Fatalf("restore = %v, want the refusal of the holder and not of the binding", err)
	}

	requireRestoreLock(t, f, lock)
}

func requireRestoreLock(t *testing.T, f fixture, want workspace.Lock) {
	t.Helper()

	got, err := f.svc.GetByID(t.Context(), f.ws.ID)
	if err != nil {
		t.Fatalf("get: %v", err)
	}

	if got.Lock.ID != want.ID || !got.Lock.SetByRestore() {
		t.Fatalf("lock = %+v, want the lock %+v", got.Lock, want)
	}
}

// TestForceUnlockEndsTheLockOfARestore proves that a force-unlock ends the lock
// and writes an entry that names its holder.
func TestForceUnlockEndsTheLockOfARestore(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	lockAsRestore(t, f)

	got, _, err := f.svc.ForceUnlock(
		t.Context(), f.ws.ID, "admin", noOverrides(), func() error { return nil }, forceEntry(),
	)
	if err != nil || got.Lock.Locked() {
		t.Fatalf("force unlock = %+v, %v; want a free workspace", got.Lock, err)
	}

	entries := f.store.releaseEntries()
	if len(entries) != 1 {
		t.Fatalf("entries = %+v, want one", entries)
	}

	if holder, _ := changeValue(entries[0], "lock-holder"); holder != workspace.RestoreLockHolder {
		t.Fatalf("entry = %+v, want the holder %s", entries[0], workspace.RestoreLockHolder)
	}
}

// checkRestoreLockOf checks the reason of the lock of cause and its setter.
func checkRestoreLockOf(t *testing.T, cause workspace.RestoreLockCause, want string) {
	t.Helper()

	l := workspace.NewRestoreLockOf(cause, time.UnixMilli(1), "rst-1", restoreLockJob)
	if !strings.Contains(l.Reason, want) || !strings.Contains(l.Reason, "restore rst-1, job job-1") ||
		!l.SetByRestore() {
		t.Errorf("lock = %+v, want the lock of a restore with %q and the job", l, want)
	}
}

// TestLockOfARestoreIsTakenByNobody proves each rule of the lock alone, and that
// two locks of restores never have the same ID.
func TestLockOfARestoreIsTakenByNobody(t *testing.T) {
	t.Parallel()

	a := workspace.NewRestoreLock(time.UnixMilli(1), "rst-1", restoreLockJob)
	b := workspace.NewRestoreLock(time.UnixMilli(1), "", restoreLockJob)

	if a.JobID != "" || a.TokenID != "" {
		t.Errorf("lock = %+v, want no job and no token: only the reason names the job", a)
	}

	if a.ID == "" || a.ID == b.ID {
		t.Fatalf("lock IDs = %q and %q, want two new IDs", a.ID, b.ID)
	}

	if !strings.Contains(a.Reason, "restore rst-1, job job-1") ||
		!strings.Contains(b.Reason, "restore with no record") {
		t.Fatalf("reasons = %q and %q, want the restore and the job", a.Reason, b.Reason)
	}

	if a.TakenBy("", restoreLockJob) || a.TakenBy("", "") {
		t.Error("the lock is taken by a caller, want by nobody")
	}

	for cause, want := range map[workspace.RestoreLockCause]string{
		workspace.RestoreLockLiveChange:  "had begun a change on the live server",
		workspace.RestoreLockLiveUnknown: "the live state of a job could not be read",
	} {
		checkRestoreLockOf(t, cause, want)
	}

	noJob := workspace.NewRestoreLock(time.UnixMilli(1), "rst-1", "")
	if noJob.TakenBy("", "") || !noJob.Bound() {
		t.Error("the lock with no job is free for its subject, want it bound and taken by nobody")
	}
}
