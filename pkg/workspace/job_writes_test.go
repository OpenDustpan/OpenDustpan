package workspace_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/jobattempt"
	"opendustpan.org/opendustpan/internal/jobwritestest"
	"opendustpan.org/opendustpan/internal/token"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// jobPort is the port that answers whether a job may write a workspace or take its
// lock.
type jobPort interface {
	jobwritestest.Port[workspace.ID]
	jobwritestest.LockPort[workspace.ID]
}

// TestJobWritesConformance runs the suite of the port on the adapter in
// memory.
func TestJobWritesConformance(t *testing.T) {
	t.Parallel()

	type (
		oneJob   = jobwritestest.Job[workspace.ID]
		lockPort = jobwritestest.LockPort[workspace.ID]
	)

	jobwritestest.RunSuite(t, func(_ *testing.T, j oneJob) jobwritestest.Port[workspace.ID] {
		return jobwritestest.Jobs[workspace.ID]{j}
	})
	jobwritestest.RunLockSuite(t, func(_ *testing.T, j oneJob) lockPort {
		return jobwritestest.Jobs[workspace.ID]{j}
	})
}

// errJobStoreDown is the error of a job store that does not answer.
var errJobStoreDown = errors.New("job store down")

// brokenJobs is a job port that cannot read a job.
type brokenJobs struct{}

func (brokenJobs) CheckStateWrite(context.Context, string, workspace.ID) error {
	return errJobStoreDown
}

func (brokenJobs) CheckLock(context.Context, string, workspace.ID) error {
	return errJobStoreDown
}

// jobWriter is the job that writes state in the tests of the port.
const jobWriter = "job-a"

// jobStateWrite is one method of the service that writes state.
type jobStateWrite struct {
	name string
	// never says that no job makes the write, also with the yes of the port.
	never bool
	write func(ctx context.Context, f fixture, svc *workspace.Service, from workspace.StateVersionID) error
}

func jobStateWrites() []jobStateWrite {
	allow := namespace.Overrides{Forced: true, Unlocked: true}
	record := func(workspace.Override) error { return nil }

	return []jobStateWrite{
		{name: "declare", never: false, write: func(
			ctx context.Context, f fixture, svc *workspace.Service, _ workspace.StateVersionID,
		) error {
			_, err := svc.BeginState(ctx, f.ws.ID, "alice", newState("l1", 9, "{}"), authority(allow, record))

			return err
		}},
		{name: "declare in a collection", never: false, write: func(
			ctx context.Context, f fixture, svc *workspace.Service, _ workspace.StateVersionID,
		) error {
			_, err := svc.BeginStateInCollection(
				ctx,
				f.ws.ID,
				"alice",
				newState("l1", 9, "{}"),
				authority(allow, record),
			)

			return err
		}},
		{name: "streamed write", never: false, write: func(
			ctx context.Context, f fixture, svc *workspace.Service, _ workspace.StateVersionID,
		) error {
			w, err := svc.GetByID(ctx, f.ws.ID)
			if err != nil {
				return err
			}

			_, err = svc.WriteState(ctx, f.ws.ID,
				workspace.StreamInput{Holder: "alice", LockID: w.Lock.ID, MD5: "", ExpectCurrent: nil},
				streamAuthority(allow, func(workspace.Override, int64) error { return nil }),
				strings.NewReader(`{"serial":9,"lineage":"l1"}`))

			return err
		}},
		{name: "restore", never: true, write: func(
			ctx context.Context, f fixture, svc *workspace.Service, from workspace.StateVersionID,
		) error {
			_, err := svc.Restore(ctx, f.ws.ID, from, "alice", restoreTemplate(f.ws))

			return err
		}},
		{name: "force-unlock", never: true, write: func(
			ctx context.Context, f fixture, svc *workspace.Service, _ workspace.StateVersionID,
		) error {
			w, err := svc.GetByID(ctx, f.ws.ID)
			if err != nil {
				return err
			}

			_, _, err = svc.ForceUnlockLock(ctx, f.ws.ID, w.Lock, "alice", allow, func() error { return nil },
				restoreTemplate(f.ws))

			return err
		}},
	}
}

// checkJobStateWrite writes state with method from the job job-a, which holds
// the lock, on a service with the port that jobs returns. It fails t unless the
// write gives want, and unless a refused write leaves the current version.
func checkJobStateWrite(
	t *testing.T, method jobStateWrite, jobs func(id workspace.ID) jobPort, want error,
) {
	t.Helper()

	f := newFixture(t)
	putInCollection(f)
	mustLock(t, f, "alice")

	first := pushVersion(t, f, 1, "{\"v\":1}")
	current := pushVersion(t, f, 2, "{\"v\":2}")

	mustUnlock(t, f)

	svc := newServiceWithJobs(t, f, f.blobs, jobs(f.ws.ID))

	// Another service takes the lock, so that only the write can refuse the job.
	locker := newServiceWithJobs(t, f, f.blobs, jobwritestest.AnyJob[workspace.ID]{})

	if _, err := locker.LockForJobInCollection(t.Context(), f.ws.ID, "alice", "apply", jobWriter); err != nil {
		t.Fatalf("lock: %v", err)
	}

	err := method.write(asJob(t.Context(), jobWriter), f, svc, first.ID)
	if want == nil {
		if err != nil {
			t.Fatalf("write = %v, want success", err)
		}

		return
	}

	// Only a refused job is a denial. A port that cannot answer is a fault.
	if !errors.Is(err, want) || errors.Is(err, identity.ErrDenied) != errors.Is(want, identity.ErrDenied) {
		t.Fatalf("write = %v, want %v", err, want)
	}

	locked, readErr := svc.GetByID(t.Context(), f.ws.ID)
	if readErr != nil || !locked.Lock.Locked() || locked.Lock.JobID != jobWriter {
		t.Fatalf("a refused write lost the lock of the job: %v", readErr)
	}
	got, err := svc.Current(t.Context(), f.ws.ID)
	if err != nil || got.ID != current.ID {
		t.Fatalf("current version = %s, %v, want %s: a refused write changed the state", got.ID, err, current.ID)
	}
}

// TestJobWritesStateOnlyWithThePortsAnswer writes state from a job that holds
// the lock of the workspace, with every override on. The service runs alone:
// no adapter and no guard checks the caller first. The service refuses the
// write when the port refuses the job, when the port cannot answer and when it
// has no port. It fails when the service stops asking the port, or when a
// missing port or a read error lets the write pass.
func TestJobWritesStateOnlyWithThePortsAnswer(t *testing.T) {
	t.Parallel()

	jobOf := func(id workspace.ID, passed, ended bool) jobPort {
		return jobwritestest.Jobs[workspace.ID]{
			{ID: jobWriter, Holds: id, PassedApply: passed, Ended: ended, Canceling: false, StepRuns: false},
		}
	}

	tests := []struct {
		name string
		jobs func(id workspace.ID) jobPort
		// want is the error of the write, or nil for a write that passes.
		want error
	}{
		{"an apply phase", func(id workspace.ID) jobPort { return jobOf(id, true, false) }, nil},
		{
			"a plan phase",
			func(id workspace.ID) jobPort { return jobOf(id, false, false) },
			workspace.ErrJobWrite,
		},
		{
			"a job that ended",
			func(id workspace.ID) jobPort { return jobOf(id, true, true) },
			workspace.ErrJobWrite,
		},
		{"a job of another workspace", func(workspace.ID) jobPort {
			return jobOf("ws-other", true, false)
		}, workspace.ErrJobWrite},
		{"no port", func(workspace.ID) jobPort { return nil }, workspace.ErrJobWrite},
		{"a port that cannot answer", func(workspace.ID) jobPort { return brokenJobs{} }, errJobStoreDown},
	}

	for _, method := range jobStateWrites() {
		for _, tc := range tests {
			t.Run(method.name+"/"+tc.name, func(t *testing.T) {
				t.Parallel()

				want := tc.want
				if method.never {
					want = workspace.ErrJobWrite
				}

				checkJobStateWrite(t, method, tc.jobs, want)
			})
		}
	}
}

// TestAWriteWithNoJobNeverAsksThePort proves that a person writes state on a
// service with no port.
func TestAWriteWithNoJobNeverAsksThePort(t *testing.T) {
	t.Parallel()

	for _, method := range jobStateWrites() {
		t.Run(method.name, func(t *testing.T) {
			t.Parallel()

			f := newFixture(t)
			putInCollection(f)
			mustLock(t, f, "alice")

			first := pushVersion(t, f, 1, "{\"v\":1}")
			pushVersion(t, f, 2, "{\"v\":2}")

			if err := method.write(t.Context(), f, newServiceWithJobs(t, f, f.blobs, nil), first.ID); err != nil {
				t.Fatalf("write = %v, want success", err)
			}
		})
	}
}

// TestAJobReleasesOnlyTheLockThatItTook unlocks by lock ID on the service alone.
// The subject is the same in each case: a job acts as the person who started
// it. It fails when the service stops comparing the job of the lock.
func TestAJobReleasesOnlyTheLockThatItTook(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name, holder, caller string
		want                 error
	}{
		{"the lock of the job", jobWriter, jobWriter, nil},
		{"the lock of another job", "job-b", jobWriter, workspace.ErrLockTokenMismatch},
		{"the lock of the person", "", jobWriter, workspace.ErrLockTokenMismatch},
		{"a person and the lock of a job", jobWriter, "", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newFixture(t)
			putInCollection(f)

			w, err := f.svc.LockForJobInCollection(t.Context(), f.ws.ID, "alice", "plan", tc.holder)
			if err != nil {
				t.Fatalf("lock: %v", err)
			}

			_, err = f.svc.UnlockLock(workspace.WithJob(t.Context(), tc.caller), f.ws.ID, w.Lock.ID, "alice")
			if !errors.Is(err, tc.want) {
				t.Fatalf("UnlockLock = %v, want %v", err, tc.want)
			}

			after, err := f.svc.GetByID(t.Context(), f.ws.ID)
			if err != nil || after.Lock.Locked() != (tc.want != nil) {
				t.Fatalf("locked = %t, %v, want %t", after.Lock.Locked(), err, tc.want != nil)
			}
		})
	}
}

// TestTheLockOfTheHTTPBackendRecordsTheJob proves that a lock with an ID that
// the client chose keeps the job of the request, so only that job releases it
// with a job token, and that the lock of a person names no job.
func TestTheLockOfTheHTTPBackendRecordsTheJob(t *testing.T) {
	t.Parallel()

	for _, jobID := range []string{jobWriter, ""} {
		t.Run("job "+jobID, func(t *testing.T) {
			t.Parallel()

			f := newFixture(t)

			w, err := f.svc.LockWithIDForJob(t.Context(), f.ws.ID,
				workspace.LockRequest{Holder: "alice", Reason: "plan", LockID: "client-lock", JobID: jobID})
			if err != nil || w.Lock.JobID != jobID {
				t.Fatalf("lock = %+v, %v, want the job %q", w.Lock, err, jobID)
			}
		})
	}
}

// endingBody is a state body that ends the job while the server reads it.
type endingBody struct {
	io.Reader

	jobs jobwritestest.Jobs[workspace.ID]
}

func (b endingBody) Read(p []byte) (int, error) {
	b.jobs[0].Ended = true

	return keepRead(b.Reader.Read(p))
}

// keepRead returns the result of a read with its error as it is: io.EOF must not be
// wrapped.
func keepRead(n int, err error) (int, error) { return n, err }

// stateSender sends a state body to the service in one of its ways. The context ctx names
// a job, and plain does not.
type stateSender func(ctx, plain context.Context, svc *workspace.Service, id workspace.ID, body io.Reader) error

// bodyState is the state that a stateSender sends.
const bodyState = `{"serial":9,"lineage":"l1"}`

// streamState sends the state in one request.
func streamState(ctx, _ context.Context, svc *workspace.Service, id workspace.ID, body io.Reader) error {
	w, err := svc.GetByID(ctx, id)
	if err != nil {
		return fmt.Errorf("get: %w", err)
	}

	_, err = svc.WriteState(ctx, id,
		workspace.StreamInput{Holder: "alice", LockID: w.Lock.ID, MD5: "", ExpectCurrent: nil},
		streamAuthority(namespace.Overrides{Forced: false, Unlocked: false}, nil), body)

	return err
}

// finishUpload is a method of the service that takes the body of a declared version.
type finishUpload func(
	svc *workspace.Service, ctx context.Context, id workspace.StateVersionID, tok token.Token, body io.Reader,
) (workspace.StateVersion, error)

// uploadState declares the version for the job, and sends the body with no job, as the
// upload URL does. finish is the method of the service that takes the body.
func uploadState(finish finishUpload) stateSender {
	return func(ctx, plain context.Context, svc *workspace.Service, id workspace.ID, body io.Reader) error {
		pending, err := svc.BeginState(ctx, id, "alice", newState("l1", 9, bodyState),
			authority(namespace.Overrides{Forced: false, Unlocked: false}, nil))
		if err != nil {
			return fmt.Errorf("declare: %w", err)
		}

		_, err = finish(svc, plain, pending.Version.ID, pending.Upload, body)

		return err
	}
}

// TestAJobThatEndsDuringTheBodyWritesNoState proves that a slow body gives a job no
// more time: the job may write when the request starts, and may not when the body ends.
func TestAJobThatEndsDuringTheBodyWritesNoState(t *testing.T) {
	t.Parallel()

	for name, write := range map[string]stateSender{
		"streamed write": streamState,
		"upload":         uploadState((*workspace.Service).Upload),
		"merge upload":   uploadState((*workspace.Service).MergeStateUpload),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newFixture(t)
			putInCollection(f)

			jobs := jobwritestest.Jobs[workspace.ID]{
				{ID: jobWriter, Holds: f.ws.ID, PassedApply: true, Ended: false, Canceling: false, StepRuns: false},
			}
			svc := newServiceWithJobs(t, f, f.blobs, jobs)

			if _, err := svc.LockForJobInCollection(t.Context(), f.ws.ID, "alice", "apply", jobWriter); err != nil {
				t.Fatalf("lock: %v", err)
			}

			ctx := asJob(t.Context(), jobWriter)

			err := write(ctx, t.Context(), svc, f.ws.ID, endingBody{Reader: strings.NewReader(bodyState), jobs: jobs})
			if !errors.Is(err, workspace.ErrJobWrite) {
				t.Fatalf("write = %v, want ErrJobWrite", err)
			}

			if got, curErr := svc.Current(t.Context(), f.ws.ID); !errors.Is(curErr, workspace.ErrNoState) {
				t.Fatalf("current = %s, %v, want no state", got.ID, curErr)
			}

			jobs[0].Ended = false

			if err = write(ctx, t.Context(), svc, f.ws.ID, strings.NewReader(bodyState)); err != nil {
				t.Fatalf("write of a live job = %v, want success", err)
			}
		})
	}
}

// TestAnUploadOfAnEndedJobStoresNothing proves that the upload URL of a job is of no use
// after the job ended: the server does not read the body.
func TestAnUploadOfAnEndedJobStoresNothing(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	putInCollection(f)

	jobs := jobwritestest.Jobs[workspace.ID]{
		{ID: jobWriter, Holds: f.ws.ID, PassedApply: true, Ended: false, Canceling: false, StepRuns: false},
	}
	svc := newServiceWithJobs(t, f, f.blobs, jobs)

	if _, err := svc.LockForJobInCollection(t.Context(), f.ws.ID, "alice", "apply", jobWriter); err != nil {
		t.Fatalf("lock: %v", err)
	}

	const state = `{"serial":9,"lineage":"l1"}`

	pending, err := svc.BeginState(asJob(t.Context(), jobWriter), f.ws.ID, "alice",
		newState("l1", 9, state), authority(namespace.Overrides{Forced: false, Unlocked: false}, nil))
	if err != nil {
		t.Fatalf("declare: %v", err)
	}

	jobs[0].Ended = true
	body := strings.NewReader(state)

	_, err = svc.Upload(t.Context(), pending.Version.ID, pending.Upload, body)
	if !errors.Is(err, workspace.ErrJobWrite) {
		t.Fatalf("upload = %v, want ErrJobWrite", err)
	}

	if body.Len() != len(state) {
		t.Errorf("the server read %d bytes of the body, want 0", len(state)-body.Len())
	}
}

// TestAJobRepeatsOnlyItsOwnLock sends a lock request with the ID and the holder of the
// lock that the workspace holds, and another job. The request is no repeat: it gets
// ErrLocked, and the lock stays.
func TestAJobRepeatsOnlyItsOwnLock(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name, held, asks string
		want             error
	}{
		{"a job on the lock of the person", "", jobWriter, workspace.ErrLocked},
		{"a person on the lock of the job", jobWriter, "", workspace.ErrLocked},
		{"a job on the lock of another job", "job-b", jobWriter, workspace.ErrLocked},
		{"a job on its lock", jobWriter, jobWriter, nil},
		{"a person on their lock", "", "", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newFixture(t)
			svc := newServiceWithJobs(t, f, f.blobs, jobwritestest.AnyJob[workspace.ID]{})
			req := workspace.LockRequest{Holder: "alice", Reason: "", LockID: "lock-a", JobID: tc.held}

			if _, err := svc.LockWithIDForJob(t.Context(), f.ws.ID, req); err != nil {
				t.Fatalf("first lock: %v", err)
			}

			req.JobID = tc.asks

			if _, err := svc.LockWithIDForJob(t.Context(), f.ws.ID, req); !errors.Is(err, tc.want) {
				t.Fatalf("second lock = %v, want %v", err, tc.want)
			}

			if w, err := svc.GetByID(t.Context(), f.ws.ID); err != nil || w.Lock.JobID != tc.held {
				t.Fatalf("lock of the job %q, %v, want %q", w.Lock.JobID, err, tc.held)
			}
		})
	}
}

// TestAJobWithNoAttemptWritesNoState proves that a request that names a job, and that
// no job token of this job authenticated, writes no state. The port allows the job, so
// the check of the attempt is the only one that can refuse.
func TestAJobWithNoAttemptWritesNoState(t *testing.T) {
	t.Parallel()

	for name, request := range map[string]func(ctx context.Context) context.Context{
		"no place for the attempt": func(ctx context.Context) context.Context { return ctx },
		"no attempt":               jobattempt.WithRequest,
		"the attempt of another job": func(ctx context.Context) context.Context {
			return asJob(ctx, "job-b")
		},
		"an attempt with no name": func(ctx context.Context) context.Context {
			return asAttempt(ctx, jobWriter, identity.StoredJobAttempt(""))
		},
	} {
		for _, method := range jobStateWrites() {
			t.Run(method.name+"/"+name, func(t *testing.T) {
				t.Parallel()

				f := newFixture(t)
				putInCollection(f)
				mustLock(t, f, "alice")

				first := pushVersion(t, f, 1, "{\"v\":1}")
				current := pushVersion(t, f, 2, "{\"v\":2}")

				setJobLock(f, jobWriter)
				err := method.write(workspace.WithJob(request(t.Context()), jobWriter), f, f.svc, first.ID)
				method.checkUnboundWrite(t, err)

				if got, err := f.svc.Current(t.Context(), f.ws.ID); err != nil || got.ID != current.ID {
					t.Fatalf("current version = %s, %v, want %s", got.ID, err, current.ID)
				}
			})
		}
	}
}

func (method jobStateWrite) checkUnboundWrite(t *testing.T, err error) {
	t.Helper()
	// Restore refuses every job before it asks about an attempt.
	if !errors.Is(err, workspace.ErrJobWrite) {
		t.Fatalf("write = %v, want ErrJobWrite", err)
	}
	if !method.never && !errors.Is(err, jobattempt.ErrNotBound) {
		t.Fatalf("write = %v, want ErrJobWrite with ErrNotBound", err)
	}
}

// TestJobForcesNoReleaseOfAFreeWorkspace sends the repeat of a force-unlock from a
// job. A person gets a success with no change for such a repeat. A job is refused
// before the service reads the workspace.
func TestJobForcesNoReleaseOfAFreeWorkspace(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	svc := newServiceWithJobs(t, f, f.blobs, jobwritestest.AnyJob[workspace.ID]{})

	var expect workspace.Lock

	allow := namespace.Overrides{Forced: true, Unlocked: true}

	_, _, err := svc.ForceUnlockLock(workspace.WithJob(t.Context(), jobWriter), f.ws.ID, expect, "alice", allow,
		func() error { return nil }, restoreTemplate(f.ws))
	if !errors.Is(err, workspace.ErrJobWrite) {
		t.Fatalf("force-unlock = %v, want ErrJobWrite", err)
	}
}

// TestJobUnlockChecksTheJobFirst gives the caller both a matching access
// token and a wrong lock ID. Neither takes precedence over the job check.
func TestJobUnlockChecksTheJobFirst(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	putInCollection(f)
	owner := workspace.WithLockToken(t.Context(), "tok-a")

	w, err := f.svc.LockForJobInCollection(owner, f.ws.ID, "alice", "plan", "")
	if err != nil || w.Lock.TokenID != "tok-a" {
		t.Fatalf("lock = %+v, %v", w.Lock, err)
	}

	for _, holder := range []string{"alice", "bob"} {
		for _, id := range []string{w.Lock.ID, "wrong"} {
			_, err = f.svc.UnlockLock(workspace.WithJob(owner, jobWriter), f.ws.ID, id, holder)
			lock, ok := workspace.RefusingLock(err)
			if !errors.Is(err, workspace.ErrLockTokenMismatch) || !ok || lock.ID != w.Lock.ID {
				t.Fatalf("unlock %q by %q = %v, want the job refusal", id, holder, err)
			}
		}
	}
	after, err := f.svc.GetByID(t.Context(), w.ID)
	if err != nil || after.Lock.ID != w.Lock.ID {
		t.Fatalf("after refusal: %+v, %v", after.Lock, err)
	}
}
