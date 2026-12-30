package jobstore_test

import (
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/store/jobstore"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/idempotency"
	"opendustpan.org/opendustpan/pkg/job"
)

// errNoticeWrite is the failure of the outbox in these tests.
var errNoticeWrite = errors.New("notice write failed")

// defaultGate returns a default approval gate of a namespace.
func defaultGate() job.Gate {
	return job.Gate{
		Type:       job.GateApproval,
		Name:       string(gate.DefaultRequirement()),
		Approvals:  1,
		Groups:     nil,
		GroupIDs:   nil,
		AllowSelf:  false,
		Timeout:    0,
		BindPlan:   false,
		Users:      nil,
		UserIDs:    nil,
		MachineIDs: nil, HumansOnly: false,
		UnitOwners: false,
		Scope:      gate.Scope{},
		FreshAuth:  gate.NoFreshAuth(),
	}
}

// TestWritePathsFailWithoutTheirNotice proves that each write path that changes
// the state of a job fails when the outbox takes no notification, so its
// transaction rolls back and no change of state goes without its notification.
func TestWritePathsFailWithoutTheirNotice(t *testing.T) {
	t.Parallel()

	clock := time.UnixMilli(testClockMs).UTC()
	unit := testUnit(t)

	for name, write := range map[string]func(*testing.T, *jobstore.Store, *fakeTx) error{
		"Apply": func(t *testing.T, s *jobstore.Store, tx *fakeTx) error {
			t.Helper()

			j := testJob(unit, clock)
			j.ID = "job-apply"
			tx.put(t, &j)

			_, err := s.Apply(t.Context(), changeOf(j.ID, j.Version, job.EventNeedApproval), testFence(), nil)

			return err
		},
		"Create": func(t *testing.T, s *jobstore.Store, _ *fakeTx) error {
			t.Helper()

			j := testJob(unit, clock)
			j.ID = "job-create"
			j.State = job.StateAwaitingApproval

			_, _, err := s.Create(t.Context(), j, nil, testFence(), nil)

			return err
		},
		"RequireDefaults": func(t *testing.T, s *jobstore.Store, tx *fakeTx) error {
			t.Helper()

			j := testJob(unit, clock)
			j.ID = "job-defaults"
			j.Spec.Operation = job.OperationRefresh
			tx.put(t, &j)

			e := startEntry(unit, clock)
			e.JobID, e.ObjectID, e.Reason = string(j.ID), unit.UnitID(), job.ReasonApprovalDefault

			return s.RequireDefaults(t.Context(), &j, []job.Gate{defaultGate()}, testFence(), e)
		},
		"CloseAwaiting": func(t *testing.T, _ *jobstore.Store, tx *fakeTx) error {
			t.Helper()

			j := awaitJob("job-await", unit, clock)
			tx.put(t, &j)

			_, err := jobstore.CloseAwaiting(t.Context(), tx, testNamespace, jobstore.FinalVersion{
				UnitID: unit.UnitID(), VersionID: "sv-1", Commit: "c0ffee", Job: "", At: clock,
			}, nil)

			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			tx := newFakeTx(clock)
			tx.noticeErr = errNoticeWrite

			s := jobstore.New(fakeRunner{tx: tx}, idempotency.JobStartRetention())

			if err := write(t, s, tx); !errors.Is(err, errNoticeWrite) {
				t.Fatalf("%s with a failed notification = %v, want %v", name, err, errNoticeWrite)
			}
		})
	}
}
