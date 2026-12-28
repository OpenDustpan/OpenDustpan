package workspace_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/jobwritestest"
	"opendustpan.org/opendustpan/pkg/backup/blobguard/blobguardtest"
	"opendustpan.org/opendustpan/pkg/manuallock"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/workspace"
	"opendustpan.org/opendustpan/pkg/workspace/workspacetest"
)

// passRecordingStore records the lock pass of each save that takes a tool
// lock, as the store reads it for its own manual lock check.
type passRecordingStore struct {
	*memStore

	passes []time.Time
	mu     sync.Mutex
}

func (s *passRecordingStore) SaveWorkspace(ctx context.Context, w workspace.Workspace, fence namespace.Fence) error {
	if w.Lock.Locked() {
		s.mu.Lock()
		s.passes = append(s.passes, workspace.LockPassFrom(ctx))
		s.mu.Unlock()
	}

	return s.memStore.SaveWorkspace(ctx, w, fence)
}

func (s *passRecordingStore) recorded() []time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()

	return append([]time.Time(nil), s.passes...)
}

// withPassRecording returns a service over the stores of f whose workspace
// store records the lock pass of each save.
func withPassRecording(
	t *testing.T, f fixture, locks workspace.ManualLocks,
) (*workspace.Service, *passRecordingStore) {
	t.Helper()

	store := &passRecordingStore{memStore: f.store, passes: nil, mu: sync.Mutex{}}

	svc, err := workspace.NewService(workspace.Config{
		BlobSweep:          workspacetest.BlobSweep(t),
		BlobGuard:          blobguardtest.None{},
		ManualLocks:        locks,
		JobWrites:          jobwritestest.AnyJob[workspace.ID]{},
		Workspaces:         store,
		States:             f.store,
		Blobs:              f.blobs,
		Namespaces:         f.namespaces,
		OutOfScope:         workspacetest.NewRefusals(),
		Sealer:             f.secrets,
		Logger:             nil,
		Now:                func() time.Time { return *f.now },
		MaxStateBytes:      0,
		MaxPendingVersions: 0,
		Retention:          0,
		OnDeleteWait:       nil,
	})
	if err != nil {
		t.Fatalf("service: %v", err)
	}

	return svc, store
}

// passLockCall is one of the three lock requests that take a tool lock.
type passLockCall struct {
	name string
	call func(ctx context.Context, svc *workspace.Service, id workspace.ID, jobID string) error
}

func passLockCalls() []passLockCall {
	return []passLockCall{
		{"LockForJob", func(ctx context.Context, svc *workspace.Service, id workspace.ID, jobID string) error {
			_, err := svc.LockForJob(ctx, id, "ci", "plan", jobID)

			return err
		}},
		{
			"LockForJobInCollection",
			func(ctx context.Context, svc *workspace.Service, id workspace.ID, jobID string) error {
				_, err := svc.LockForJobInCollection(ctx, id, "ci", "plan", jobID)

				return err
			},
		},
		{"LockWithIDForJob", func(ctx context.Context, svc *workspace.Service, id workspace.ID, jobID string) error {
			_, err := svc.LockWithIDForJob(ctx, id, workspace.LockRequest{
				Holder: "ci", Reason: "plan", LockID: "lock-1", JobID: jobID,
			})

			return err
		}},
	}
}

// TestALockRequestGivesTheStoreThePhaseOfItsJob proves that each lock request
// gives the store the start of the phase of its job, for the manual lock check
// in the transaction of the save, and that a pass that the caller put in the
// context never reaches the store: a hostile caller cannot open the check of
// the store with a pass of its own. The manual lock port of the service reads
// no lock, as with a manual lock that commits after the check of the service.
func TestALockRequestGivesTheStoreThePhaseOfItsJob(t *testing.T) {
	t.Parallel()

	phase := time.Date(2026, time.October, 9, 8, 0, 0, 0, time.UTC)
	hostile := time.Date(2000, time.January, 1, 0, 0, 0, 0, time.UTC)

	cases := []struct {
		name  string
		jobID string
		want  time.Time
	}{
		{"a job token", "job-1", phase},
		{"no job token", "", time.Time{}},
		{"a job with no known phase", "job-9", time.Time{}},
	}

	for _, req := range passLockCalls() {
		for _, tc := range cases {
			t.Run(req.name+"/"+tc.name, func(t *testing.T) {
				t.Parallel()

				f := newFixture(t)
				putInCollection(f)

				locks := failing(manuallock.ErrNotLocked)
				locks.phases = map[string]time.Time{"job-1": phase}

				svc, store := withPassRecording(t, f, locks)

				ctx := workspace.WithLockPass(t.Context(), hostile)
				if err := req.call(ctx, svc, f.ws.ID, tc.jobID); err != nil {
					t.Fatalf("lock request = %v, want it to reach the save", err)
				}

				got := store.recorded()
				if len(got) != 1 || !got[0].Equal(tc.want) {
					t.Fatalf("passes given to the store = %v, want [%v]", got, tc.want)
				}
			})
		}
	}
}
