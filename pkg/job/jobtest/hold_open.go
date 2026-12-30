package jobtest

import (
	"errors"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/notify"
)

// openingWorld has a real phase that began a changing step and lost its lease.
type openingWorld struct {
	h      heldHarness
	writer changehold.Opener
	in     changehold.Opening
}

// newOpeningWorld leaves the job with no runner to finish it.
func newOpeningWorld(t *testing.T, h heldHarness, tool string) *openingWorld {
	t.Helper()

	writer, ok := h.Jobs.(changehold.Opener)
	if !ok {
		t.Fatal("the job store cannot open an expired hold")
	}

	f := setUp(t, h.Harness)
	if tool == holdStackTool {
		unit, err := h.Domain.CreateUnit(t.Context(), f.fence, tool, "web/prod")
		if err != nil {
			t.Fatal(err)
		}

		f.unit = unit
	}

	j := dispatched(t, h.Harness, f, plannedJob{unit: "", op: job.OperationRefresh, steps: stepsThatMayFail()})
	a := claimOf(t, h.Harness, runnerOne, time.Minute, runnerKind(&j))
	runSteps(t, h.RecorderHarness, a, noEnd)
	lapse(t, h.Harness, a)

	var first changehold.Key
	rows, err := scanHolds(t, h.Harness, first, 1)
	if err != nil || len(rows) != 1 {
		t.Fatalf("expired hold = %v, %v", rows, err)
	}

	return &openingWorld{h: h, writer: writer, in: changehold.Opening{Candidate: rows[0], Unit: f.unit, Fence: f.fence}}
}

// testHoldOpening runs two workers on the same scan result, then retries it.
func testHoldOpening(t *testing.T, w *openingWorld) {
	t.Helper()

	type result struct {
		err    error
		opened bool
	}
	const workers = 2
	done := make(chan result, workers)
	start := make(chan struct{})
	for range workers {
		go func() {
			<-start
			opened, err := w.writer.OpenExpiredHold(t.Context(), w.in, AllowAll{})
			done <- result{err: err, opened: opened}
		}()
	}
	close(start)

	wins := 0
	for range workers {
		got := <-done
		if got.err != nil {
			t.Errorf("open hold: %v", got.err)
		}
		if got.opened {
			wins++
		}
	}
	if wins != 1 {
		t.Fatalf("got %d openings, want one", wins)
	}

	if opened, err := w.writer.OpenExpiredHold(t.Context(), w.in, AllowAll{}); err != nil || opened {
		t.Fatalf("repeat opening = %t, %v", opened, err)
	}

	w.check(t, 1)
}

// check counts the audit and the notice independently, and checks whether
// another scan would return the same hold.
func (w *openingWorld) check(t *testing.T, want int) {
	t.Helper()

	var first changehold.Key
	rows, err := scanHolds(t, w.h.Harness, first, 1)
	if err != nil || len(rows) != 1-want {
		t.Errorf("remaining holds = %v, %v", rows, err)
	}

	code := ""
	if want == 1 {
		code = string(changehold.OpenLeaseEnded)
	}

	records := openingRecords{unit: w.in.Unit, id: w.in.Candidate.Key.Job, code: code}
	records.check(t, &w.h.Harness)
	w.checkDocument(t, code)
}

// checkDocument reads through the same job store as the authorized GET.
func (w *openingWorld) checkDocument(t *testing.T, code string) {
	t.Helper()

	reader, ok := w.h.Jobs.(changehold.JobReader)
	if !ok {
		t.Fatal("the job store cannot read the opening")
	}

	k := w.in.Candidate.Key
	got, err := reader.JobChangeHold(t.Context(), k.UnitID, k.Job)
	if err != nil || got.AcceptedOutcome != "" || string(got.Reason) != code || got.OpenedAt.IsZero() != (code == "") {
		t.Errorf("job hold = %+v, %v, want %q", got, err, code)
	}

	var none changehold.JobHold
	other, err := reader.JobChangeHold(t.Context(), k.UnitID, "job-other")
	if err != nil || other != none {
		t.Errorf("another job got %+v, %v", other, err)
	}
}

// openingRecords checks one job. Each case uses a single phase.
type openingRecords struct {
	unit identity.Object
	id   string
	code string
}

func (r *openingRecords) check(t *testing.T, h *Harness) {
	t.Helper()

	want := 0
	if r.code != "" {
		want = 1
	}

	audits, count := r.audits(t, h), r.notices(t, h)
	if audits != want || count != want {
		t.Errorf("opening %q of %s = %d audits and %d notices, want %d each", r.code, r.id, audits, count, want)
	}
}

// audits checks the service principal and the unit of each recorded opening.
func (r *openingRecords) audits(t *testing.T, h *Harness) int {
	t.Helper()

	entries, err := h.Domain.AuditEntries(t.Context(), r.unit.Namespace())
	if err != nil {
		t.Fatal(err)
	}

	id := r.id
	actor := HousekeepingPrincipal(t, "job-reconcile")
	audits := 0
	for i := range entries {
		e := &entries[i]
		if e.JobID == id && strings.HasPrefix(e.Reason, "change-hold.open:") {
			audits++
			if e.Reason != "change-hold.open: "+r.code || e.PrincipalKind != audit.PrincipalKindService ||
				e.Subject != actor.Subject || e.ObjectID != r.unit.UnitID() || e.Kind != audit.KindChange ||
				e.Action != string(identity.ActionJobReconcile) || e.Outcome != audit.OutcomeSuccess {
				t.Error("opening audit has the wrong actor, action, scope or outcome")
			}
		}
	}

	return audits
}

// notices checks the key and scope of each critical opening event.
func (r *openingRecords) notices(t *testing.T, h *Harness) int {
	t.Helper()

	id := r.id
	actor := HousekeepingPrincipal(t, "job-reconcile")
	all := notices(t, *h, r.unit.Namespace())
	count := 0
	for i := range all {
		n := &all[i]
		if n.Type == notify.JobEndNotConfirmed && n.Attributes["job.id"] == id {
			count++
			if n.Severity != notify.SeverityCritical || n.DedupeKey != id+"/0/end-not-confirmed" ||
				n.Subject != actor.Subject || n.ObjectID != r.unit.UnitID() || n.Attributes["hold.reason"] != r.code ||
				n.Attributes["job.phase"] != "0" {
				t.Error("opening notice has the wrong severity, key, actor, scope or job")
			}
		}
	}
	return count
}

// testOpeningRefusals checks authorization, failover and a stale address.
func testOpeningRefusals(t *testing.T, w *openingWorld) {
	t.Helper()

	ctx := t.Context()
	denied := denyReconciles{AllowAll: AllowAll{}}
	if opened, err := w.writer.OpenExpiredHold(ctx, w.in, denied); opened || !errors.Is(err, identity.ErrDenied) {
		t.Errorf("denied = %t, %v", opened, err)
	}

	stale := w.in
	stale.Fence.FailoverVersion++
	if opened, err := w.writer.OpenExpiredHold(ctx, stale, AllowAll{}); opened || !errors.Is(err, namespace.ErrFenced) {
		t.Errorf("wrong fence = %t, %v", opened, err)
	}

	other := w.in
	other.Candidate.NamespaceID = "ns-other"
	if opened, err := w.writer.OpenExpiredHold(ctx, other, AllowAll{}); opened || err != nil {
		t.Errorf("wrong namespace = %t, %v", opened, err)
	}

	// A competing renewal committed after the scan. Use a far future
	// deadline rather than a short sleep to exercise the locked recheck.
	w.h.Exec(t, "UPDATE durable_operations SET claim_expires_at_ms = 9000000000000 "+
		"WHERE id IN (SELECT operation_id FROM change_holds)")
	if opened, err := w.writer.OpenExpiredHold(ctx, w.in, AllowAll{}); opened || err != nil {
		t.Errorf("renewed claim = %t, %v", opened, err)
	}

	w.h.Exec(t, "UPDATE durable_operations SET claim_expires_at_ms = 1 "+
		"WHERE id IN (SELECT operation_id FROM change_holds)")
	w.check(t, 0)
}

// testOpeningRollback makes either insert fail. The hold and both records must
// roll back together. The same candidate can then be opened once.
func testOpeningRollback(t *testing.T, w *openingWorld, table string) {
	t.Helper()

	w.h.Exec(t, "ALTER TABLE "+table+" RENAME TO opening_fault")
	opened, err := w.writer.OpenExpiredHold(t.Context(), w.in, AllowAll{})
	w.h.Exec(t, "ALTER TABLE opening_fault RENAME TO "+table)
	if opened || err == nil {
		t.Fatalf("opening with no %s = %t, %v", table, opened, err)
	}

	w.check(t, 0)
	testHoldOpening(t, w)
}

// testPhaseOpening retries a phase end after a failed append. The sweep
// already read this candidate. Only the transaction that opens it emits.
func testPhaseOpening(t *testing.T, w *openingWorld, table string) {
	t.Helper()

	ctx := t.Context()
	before := jobOf(t, w.h.Harness, job.ID(w.in.Candidate.Key.Job))
	end := change(&before, job.EventPhaseFailed)
	applyEnd := func() error {
		_, err := w.h.Jobs.Apply(ctx, end, w.in.Fence, nil)

		return err
	}

	if table == "" {
		testHoldOpening(t, w)
		if err := applyEnd(); err != nil {
			t.Fatalf("phase end after sweep: %v", err)
		}

		w.check(t, 1)
		return
	}

	w.h.Exec(t, "ALTER TABLE "+table+" RENAME TO opening_fault")
	err := applyEnd()
	w.h.Exec(t, "ALTER TABLE opening_fault RENAME TO "+table)
	if err == nil {
		t.Fatalf("phase end succeeded without %s", table)
	}
	if after := jobOf(t, w.h.Harness, before.ID); after.Version != before.Version || after.State != before.State {
		t.Fatal("the failed opening changed the job")
	}

	w.check(t, 0)
	if err := applyEnd(); err != nil {
		t.Fatalf("retry phase end: %v", err)
	}

	if opened, err := w.writer.OpenExpiredHold(ctx, w.in, AllowAll{}); opened || err != nil {
		t.Fatalf("stale sweep after phase end = %t, %v", opened, err)
	}

	records := openingRecords{unit: w.in.Unit, id: string(before.ID), code: string(changehold.OpenReconciled)}
	records.check(t, &w.h.Harness)
}

// runOpeningCases checks the mutation separately from the scanner.
func runOpeningCases(t *testing.T, newHarness func(*testing.T) heldHarness) {
	t.Helper()

	const openingWorkspaceTool = "opentofu"

	runHoldResults(t, newHarness)
	t.Run("unproven success reports lease loss", func(t *testing.T) {
		t.Parallel()
		testUnprovenLoss(t, newHarness(t))
	})
	t.Run("lease loss needs the same live attempt", func(t *testing.T) {
		t.Parallel()
		testWrongLossAttempt(t, newHarness(t))
	})

	t.Run("concurrent opening", func(t *testing.T) {
		t.Parallel()
		testHoldOpening(t, newOpeningWorld(t, newHarness(t), openingWorkspaceTool))
	})
	for _, tool := range []string{openingWorkspaceTool, holdStackTool} {
		t.Run("opening with a damaged job/"+tool, func(t *testing.T) {
			t.Parallel()
			w := newOpeningWorld(t, newHarness(t), tool)
			damage(t, w.h.Harness, job.ID(w.in.Candidate.Key.Job))
			testHoldOpening(t, w)
		})
	}
	t.Run("opening rechecks the grant and fence", func(t *testing.T) {
		t.Parallel()
		testOpeningRefusals(t, newOpeningWorld(t, newHarness(t), openingWorkspaceTool))
	})
	t.Run("phase end after the sweep", func(t *testing.T) {
		t.Parallel()
		testPhaseOpening(t, newOpeningWorld(t, newHarness(t), openingWorkspaceTool), "")
	})
	for _, table := range []string{"notifications", "audit_entries"} {
		t.Run("phase opening rolls back without "+table, func(t *testing.T) {
			t.Parallel()
			testPhaseOpening(t, newOpeningWorld(t, newHarness(t), openingWorkspaceTool), table)
		})
		t.Run("opening rolls back without "+table, func(t *testing.T) {
			t.Parallel()
			testOpeningRollback(t, newOpeningWorld(t, newHarness(t), openingWorkspaceTool), table)
		})
	}
}
