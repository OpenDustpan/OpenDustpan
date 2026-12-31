package stack_test

import (
	"context"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/jobwritestest"
	"opendustpan.org/opendustpan/pkg/backup/blobguard/blobguardtest"
	"opendustpan.org/opendustpan/pkg/manuallock"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/secret/secrettest"
	"opendustpan.org/opendustpan/pkg/stack"
	"opendustpan.org/opendustpan/pkg/stack/stacktest"
)

// passRecordingUpdates records the lock pass of each start, as the store reads
// it for its own manual lock check.
type passRecordingUpdates struct {
	stack.UpdateStore

	passes []time.Time
}

func (s *passRecordingUpdates) StartUpdate(
	ctx context.Context, u stack.Update, fence namespace.Fence,
) (stack.Update, error) {
	s.passes = append(s.passes, stack.LockPassFrom(ctx))

	return s.UpdateStore.StartUpdate(ctx, u, fence)
}

// TestAStartGivesTheStoreThePhaseOfItsJob proves that a start gives the store
// the start of the phase of its job, for the manual lock check in the
// transaction of the start, and that a pass that the caller put in the context
// never reaches the store: a hostile caller cannot open the check of the store
// with a pass of its own. The manual lock port reads no lock, as with a manual
// lock that commits after the check of the service.
func TestAStartGivesTheStoreThePhaseOfItsJob(t *testing.T) {
	t.Parallel()

	phase := time.Date(2026, time.October, 9, 8, 0, 0, 0, time.UTC)
	hostile := time.Date(2000, time.January, 1, 0, 0, 0, 0, time.UTC)

	known := func() stack.ManualLocks {
		locks := failing(manuallock.ErrNotLocked)
		locks.phases = map[string]time.Time{"job-1": phase, "": hostile}

		return locks
	}

	cases := []struct {
		name  string
		locks func() stack.ManualLocks
		jobID string
		plan  stack.Plan
		want  time.Time
	}{
		{"a job token", known, "job-1", planOf(stack.KindUpdate, false), phase},
		{"no job token", known, "", planOf(stack.KindUpdate, false), time.Time{}},
		{"a job with no known phase", known, "job-9", planOf(stack.KindUpdate, false), time.Time{}},
		{"a preview", known, "job-1", planOf(stack.KindPreview, false), time.Time{}},
		{
			"no manual lock port", func() stack.ManualLocks { return nil }, "job-1",
			planOf(stack.KindUpdate, false),
			time.Time{},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newUpdates(t)
			store := &passRecordingUpdates{UpdateStore: f.store, passes: nil}
			svc := withUpdateStore(t, f, tc.locks(), store)

			u, err := svc.Create(stack.WithJob(t.Context(), tc.jobID), f.ref, tc.plan)
			if err != nil {
				t.Fatalf("Create: %v", err)
			}

			ctx := stack.WithLockPass(t.Context(), hostile)

			_, err = svc.StartBy(
				ctx,
				f.ref,
				u.ID,
				stack.StartedBy{TokenID: "", JobID: tc.jobID, CLIVersion: "", GateRevision: ""},
				0,
			)
			if err != nil {
				t.Fatalf("start = %v, want it to reach the store", err)
			}

			if len(store.passes) != 1 || !store.passes[0].Equal(tc.want) {
				t.Fatalf("passes given to the store = %v, want [%v]", store.passes, tc.want)
			}
		})
	}
}

// withUpdateStore returns the update service of f with the manual lock port
// locks and the update store updates. The service lets each job write.
func withUpdateStore(
	t *testing.T, f updatesFixture, locks stack.ManualLocks, updates stack.UpdateStore,
) *stack.Updates {
	t.Helper()

	svc, err := stack.NewUpdates(stack.UpdatesConfig{
		SupersededGrace: nil, CheckpointSweep: stacktest.CheckpointSweep(t), Membership: stacktest.PlacedAll(),
		Sealer: secrettest.NewMemorySealer(), BlobGuard: blobguardtest.None{}, ManualLocks: locks,
		JobWrites: jobwritestest.AnyJob[stack.ID]{},
		Updates:   updates, Tokens: nil, Checkpoints: f.store, Events: f.store, Namespaces: f.namespaces,
		Stacks: f.store, Blobs: f.blobs, Refusals: stacktest.NewRefusals(), Now: f.clock.Now, Logger: nil,
		MaxCheckpointBytes: 1024, Journal: nil, Replayer: nil, OnDeleteWait: nil,
	})
	if err != nil {
		t.Fatalf("new updates: %v", err)
	}

	return svc
}
