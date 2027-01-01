package jobtest

import (
	"context"
	"errors"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// holdStore is the write of a wait that the suite requires
// from each adapter.
type holdStore interface {
	Hold(ctx context.Context, expected *job.Job, h job.WaitHold, fence namespace.Fence, e audit.Entry) error
}

// holdCases returns the cases of the approval default wait.
func holdCases() []suiteCase {
	return []suiteCase{
		{"a hold shows the approval default wait with its denied entry", testHoldDefaults},
		{"a hold refuses a stale or moved job", testHoldConflicts},
		{"a hold refuses an entry that is not the denial of the job", testHoldEntries},
		{"a hold refuses a stale fence", testHoldFence},
		{"a hold rolls back the wait if the audit fails", testHoldAuditFailure},
	}
}

// holdRig is a queued refresh job as the store reads it, with its fixture,
// the store and the denied entry of the recheck.
type holdRig struct {
	f     fixture
	store holdStore
	q     job.Job
	e     audit.Entry
}

// holdFixture stores a queued refresh job and returns its rig.
func holdFixture(t *testing.T, h Harness) holdRig {
	t.Helper()

	f := setUp(t, h)

	store, ok := h.Jobs.(holdStore)
	if !ok {
		t.Fatal("missing hold store")
	}

	made := create(t, h, f, newJob(f.unit, job.OperationRefresh, ""), nil)

	q, err := h.Jobs.Get(t.Context(), made.ID)
	if err != nil {
		t.Fatal(err)
	}

	e := entry(f.unit, identity.ActionJobReconcile)
	e.JobID, e.ObjectID = string(q.ID), f.unit.UnitID()
	e.Outcome, e.Reason = audit.OutcomeDenied, job.ReconcileName+": cannot verify the approval defaults"

	return holdRig{f: f, store: store, q: q, e: e}
}

// defaultsHold returns the wait of a job whose approval defaults cannot be read.
func defaultsHold() job.WaitHold {
	return job.WaitHold{Reason: job.WaitApprovalDefaults, For: ""}
}

func testHoldDefaults(t *testing.T, h Harness) {
	t.Helper()

	x := holdFixture(t, h)
	f, store, q, e := x.f, x.store, x.q, x.e

	if err := store.Hold(t.Context(), &q, defaultsHold(), f.fence, e); err != nil {
		t.Fatalf("Hold = %v", err)
	}

	got, err := h.Jobs.Get(t.Context(), q.ID)
	if err != nil || got.Version != q.Version+1 || got.State != job.StateQueued ||
		got.Wait != job.WaitApprovalDefaults || got.Reason != q.Reason || len(got.Phases[0].Gates) != 0 ||
		len(got.Phases[0].Approvals) != 0 || got.Phases[0].Operation != "" {
		t.Fatalf("held job = version %d, state %s, wait %q, %v; want version %d, queued, %q",
			got.Version, got.State, got.Wait, err, q.Version+1, job.WaitApprovalDefaults)
	}

	checkHoldDenials(t, h, f, q.ID, 1)

	// The same copy is stale now: the second hold changes nothing.
	if err = store.Hold(t.Context(), &q, defaultsHold(), f.fence, e); !errors.Is(err, job.ErrConflict) {
		t.Fatalf("replay = %v, want ErrConflict", err)
	}

	checkHoldDenials(t, h, f, q.ID, 1)
}

func testHoldConflicts(t *testing.T, h Harness) {
	t.Helper()

	x := holdFixture(t, h)
	f, store, q, e := x.f, x.store, x.q, x.e

	for _, tc := range []struct {
		name string
		edit func(*job.Job)
		want error
	}{
		{"version", func(x *job.Job) { x.Version++ }, job.ErrConflict},
		{"starter", func(x *job.Job) { x.StartedBy = recheckOther }, job.ErrConflict},
		{"phase", func(x *job.Job) { x.Current++ }, job.ErrConflict},
		{"namespace", func(x *job.Job) { x.NamespaceID = recheckOther }, job.ErrConflict},
		{"operation", func(x *job.Job) { x.Spec.Operation = job.OperationApply }, job.ErrConflict},
		{"unknown job", func(x *job.Job) { x.ID = "job-unknown" }, job.ErrNotFound},
	} {
		x := q
		tc.edit(&x)

		y := e
		y.JobID = string(x.ID)

		err := store.Hold(t.Context(), &x, defaultsHold(), f.fence, y)
		if !errors.Is(err, tc.want) {
			t.Fatalf("%s: got %v, want %v", tc.name, err, tc.want)
		}
	}

	// A job that left the queue is not held.
	moved := apply(t, h, f, change(&q, job.EventNeedApproval))

	err := store.Hold(t.Context(), &moved, defaultsHold(), f.fence, e)
	if !errors.Is(err, job.ErrConflict) {
		t.Fatalf("awaiting approval: got %v, want ErrConflict", err)
	}

	got, err := h.Jobs.Get(t.Context(), q.ID)
	if err != nil || got.Version != moved.Version || got.Wait != job.WaitNone {
		t.Fatalf("changed after a refusal: version %d, wait %q, %v", got.Version, got.Wait, err)
	}

	checkHoldDenials(t, h, f, q.ID, 0)
}

// testHoldEntries sends an entry that does not describe the denial of the job
// directly to the store. The store refuses it with no change.
func testHoldEntries(t *testing.T, h Harness) {
	t.Helper()

	x := holdFixture(t, h)
	f, store, q, e := x.f, x.store, x.q, x.e

	for _, tc := range []struct {
		name string
		edit func(*audit.Entry)
	}{
		{"job", func(x *audit.Entry) { x.JobID = recheckOther }},
		{"object", func(x *audit.Entry) { x.Object = recheckOther }},
		{"object ID", func(x *audit.Entry) { x.ObjectID = recheckOther }},
		{"success", func(x *audit.Entry) { x.Outcome = audit.OutcomeSuccess }},
		{"no reason", func(x *audit.Entry) { x.Reason = "" }},
	} {
		x := e
		tc.edit(&x)

		err := store.Hold(t.Context(), &q, defaultsHold(), f.fence, x)
		if !errors.Is(err, job.ErrInvalid) {
			t.Fatalf("entry %s: got %v, want ErrInvalid", tc.name, err)
		}
	}

	err := store.Hold(t.Context(), nil, defaultsHold(), f.fence, e)
	if !errors.Is(err, job.ErrInvalid) {
		t.Fatalf("no job: got %v, want ErrInvalid", err)
	}

	// An entry of another namespace never goes into the audit log of the
	// fence.
	other := e
	other.Namespace = f.fence.Namespace + "-other"

	err = store.Hold(t.Context(), &q, defaultsHold(), f.fence, other)
	if !errors.Is(err, audit.ErrInvalidEntry) {
		t.Fatalf("entry of another namespace: got %v, want ErrInvalidEntry", err)
	}

	checkHoldUnchanged(t, h, &q)
	checkHoldDenials(t, h, f, q.ID, 0)
}

func testHoldFence(t *testing.T, h Harness) {
	t.Helper()

	x := holdFixture(t, h)
	f, store, q, e := x.f, x.store, x.q, x.e

	if _, err := h.Domain.BumpFence(t.Context(), f.fence); err != nil {
		t.Fatal(err)
	}

	err := store.Hold(t.Context(), &q, defaultsHold(), f.fence, e)
	if !errors.Is(err, namespace.ErrFenced) {
		t.Fatalf("stale fence: got %v, want ErrFenced", err)
	}

	checkHoldUnchanged(t, h, &q)
}

func testHoldAuditFailure(t *testing.T, h Harness) {
	t.Helper()

	if h.FailAudit == nil {
		return
	}

	x := holdFixture(t, h)
	f, store, q, e := x.f, x.store, x.q, x.e

	h.FailAudit(t)

	err := store.Hold(t.Context(), &q, defaultsHold(), f.fence, e)
	if err == nil {
		t.Fatal("Hold with a failed audit = nil, want an error")
	}

	checkHoldUnchanged(t, h, &q)
}

func checkHoldUnchanged(t *testing.T, h Harness, q *job.Job) {
	t.Helper()

	got, err := h.Jobs.Get(t.Context(), q.ID)
	if err != nil || got.Version != q.Version || got.State != job.StateQueued || got.Wait != q.Wait {
		t.Fatalf("changed after a refusal: version %d, state %s, wait %q, %v", got.Version, got.State, got.Wait,
			err)
	}
}

// checkHoldDenials fails t unless the audit log holds want denied entries of
// the recheck of the job id.
func checkHoldDenials(t *testing.T, h Harness, f fixture, id job.ID, want int) {
	t.Helper()

	entries, err := h.Domain.AuditEntries(t.Context(), f.fence.Namespace)
	if err != nil {
		t.Fatal(err)
	}

	n := 0

	for i := range entries {
		if entries[i].JobID == string(id) && entries[i].Outcome == audit.OutcomeDenied {
			n++
		}
	}

	if n != want {
		t.Fatalf("denied entries = %d, want %d", n, want)
	}
}

// testHoldHostile checks that the store refuses a wait that is not one of the wait
// reasons, and a holder that is text.
func testHoldHostile(t *testing.T, h Harness) {
	t.Helper()

	const tooLong = 129

	x := holdFixture(t, h)

	for name, w := range map[string]job.WaitHold{
		"no wait":                    {Reason: job.WaitNone, For: ""},
		"unknown reason":             {Reason: "coffee", For: ""},
		"a wait of a dispatched job": {Reason: job.WaitGitHostBudget, For: ""},
		"a wait for the gates":       {Reason: job.WaitGatesUnread, For: ""},
		"a line break":               {Reason: job.WaitUnitBusy, For: "job-1\nlevel=error"},
		"markup":                     {Reason: job.WaitUnitBusy, For: "<b>job-1</b>"},
		"a long holder":              {Reason: job.WaitUnitBusy, For: strings.Repeat("a", tooLong)},
	} {
		if err := x.store.Hold(t.Context(), &x.q, w, x.f.fence, x.e); !errors.Is(err, job.ErrInvalid) {
			t.Fatalf("Hold with %s = %v, want ErrInvalid", name, err)
		}
	}

	if got := jobOf(t, h, x.q.ID); got.Version != x.q.Version || got.Wait != x.q.Wait || got.WaitsFor != "" {
		t.Fatalf("job after refused holds = version %d, waits at %q for %q; want it unchanged", got.Version, got.Wait,
			got.WaitsFor)
	}

	checkHoldDenials(t, h, x.f, x.q.ID, 0)
}
