package jobstore_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/store/jobstore"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/idempotency"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// movedUnitTx is a jobstore.Tx that keeps rows and whose units are in the
// namespace that ns names.
type movedUnitTx struct {
	*fakeTx

	ns *namespace.Name
}

// CountOpen implements jobstore.Tx: no job is open.
func (movedUnitTx) CountOpen(context.Context, namespace.Name, string) (int, error) { return 0, nil }

// UnitNamespace implements jobstore.Tx.
func (m movedUnitTx) UnitNamespace(context.Context, string) (namespace.Name, bool, error) {
	return *m.ns, true, nil
}

// FinishCompletion implements jobstore.Tx: the write has no Completion.
func (movedUnitTx) FinishCompletion(context.Context, any) error { return nil }

// TestQueuedWriteRefusesUnitOutsideFence sends the hold of a queued job whose
// unit is a unit of another namespace now. The write changes nothing.
func TestQueuedWriteRefusesUnitOutsideFence(t *testing.T) {
	t.Parallel()

	now := time.UnixMilli(testClockMs).UTC()
	ns := testNamespace
	tx := movedUnitTx{fakeTx: newFakeTx(now), ns: &ns}
	s := jobstore.New(changingRunner{tx: tx, beforeWrite: func() {}}, idempotency.JobStartRetention())

	made, _, err := s.Create(t.Context(), testJob(testUnit(t), now), nil, testFence(), nil)
	if err != nil {
		t.Fatalf("Create = %v", err)
	}

	q, err := s.Get(t.Context(), made.ID)
	if err != nil {
		t.Fatalf("Get = %v", err)
	}

	var e audit.Entry

	e.Namespace, e.Kind, e.Subject = testNamespace, audit.KindChange, "@server"
	e.Action, e.Object, e.ObjectID = string(identity.ActionJobReconcile), q.Spec.Unit.String(), q.Spec.Unit.UnitID()
	e.JobID, e.Outcome, e.Reason = string(q.ID), audit.OutcomeDenied, "the defaults cannot be read"
	e.At, e.Channel, e.PrincipalKind = now, audit.ChannelAPI, audit.PrincipalKindService
	h := job.WaitHold{Reason: job.WaitApprovalDefaults, For: ""}
	ns = "beta"

	if err := s.Hold(t.Context(), &q, h, testFence(), e); !errors.Is(err, job.ErrUnitOutsideFence) {
		t.Fatalf("Hold = %v, want ErrUnitOutsideFence", err)
	}

	if got, err := s.Get(t.Context(), q.ID); err != nil || got.Version != q.Version || got.Wait != q.Wait {
		t.Fatalf("job = version %d, wait %q, %v; want no change", got.Version, got.Wait, err)
	}

	ns = testNamespace

	if err := s.Hold(t.Context(), &q, h, testFence(), e); err != nil {
		t.Fatalf("Hold of a unit of the namespace = %v", err)
	}
}
