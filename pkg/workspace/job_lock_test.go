package workspace_test

import (
	"context"
	"errors"
	"testing"

	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/workspace"
	"opendustpan.org/opendustpan/pkg/workspace/workspacetest"
)

// jobLock is one method of the service that takes the lock for a job.
type jobLock struct {
	name string
	lock func(ctx context.Context, svc *workspace.Service, id workspace.ID, jobID string) error
}

func jobLocks() []jobLock {
	return []jobLock{
		{"lock", func(ctx context.Context, svc *workspace.Service, id workspace.ID, jobID string) error {
			_, err := svc.LockForJob(ctx, id, "alice", "apply", jobID)

			return err
		}},
		{"lock in a collection", func(
			ctx context.Context, svc *workspace.Service, id workspace.ID, jobID string,
		) error {
			_, err := svc.LockForJobInCollection(ctx, id, "alice", "apply", jobID)

			return err
		}},
		{"lock with an ID", func(ctx context.Context, svc *workspace.Service, id workspace.ID, jobID string) error {
			_, err := svc.LockWithIDForJob(ctx, id, workspace.LockRequest{
				Holder: "alice", Reason: "apply", LockID: "job-lock", JobID: jobID,
			})

			return err
		}},
	}
}

// TestJobTakesALockOnlyWithThePortsAnswer takes the lock for a job on the service
// alone. The service refuses the lock of a canceling job, and it refuses when the
// port cannot answer and when it has no port. A person needs no port.
func TestJobTakesALockOnlyWithThePortsAnswer(t *testing.T) {
	t.Parallel()

	jobOf := func(id workspace.ID, canceling, ended bool) workspace.JobWrites {
		return workspacetest.JobWrites{
			{ID: jobWriter, Holds: id, PassedApply: true, Ended: ended, Canceling: canceling},
		}
	}

	tests := []struct {
		name  string
		jobs  func(id workspace.ID) workspace.JobWrites
		jobID string
		// want is the error of the lock, or nil for a lock that passes.
		want error
	}{
		{"a job that runs", func(id workspace.ID) workspace.JobWrites {
			return jobOf(id, false, false)
		}, jobWriter, nil},
		{"a canceling job", func(id workspace.ID) workspace.JobWrites {
			return jobOf(id, true, false)
		}, jobWriter, workspace.ErrJobLock},
		{"a job that ended", func(id workspace.ID) workspace.JobWrites {
			return jobOf(id, false, true)
		}, jobWriter, workspace.ErrJobLock},
		{"a job of another workspace", func(workspace.ID) workspace.JobWrites {
			return jobOf("ws-other", false, false)
		}, jobWriter, workspace.ErrJobLock},
		{"no port", func(workspace.ID) workspace.JobWrites { return nil }, jobWriter, workspace.ErrJobLock},
		{"a port that cannot answer", func(workspace.ID) workspace.JobWrites {
			return brokenJobs{}
		}, jobWriter, errJobStoreDown},
		{"a person with no port", func(workspace.ID) workspace.JobWrites { return nil }, "", nil},
	}

	for _, method := range jobLocks() {
		for _, tc := range tests {
			t.Run(method.name+"/"+tc.name, func(t *testing.T) {
				t.Parallel()

				f := newFixture(t)
				putInCollection(f)

				svc := newServiceWithJobs(t, f, f.blobs, tc.jobs(f.ws.ID))

				err := method.lock(t.Context(), svc, f.ws.ID, tc.jobID)
				if !errors.Is(err, tc.want) ||
					errors.Is(err, identity.ErrDenied) != errors.Is(tc.want, identity.ErrDenied) {
					t.Fatalf("lock = %v, want %v", err, tc.want)
				}

				got, err := svc.GetByID(t.Context(), f.ws.ID)
				if err != nil || got.Lock.Locked() != (tc.want == nil) {
					t.Fatalf("lock of the workspace = %+v, %v, want locked = %v", got.Lock, err, tc.want == nil)
				}
			})
		}
	}
}
