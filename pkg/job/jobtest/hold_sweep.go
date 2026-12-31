package jobtest

import (
	"errors"
	"slices"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/pkg/job"
)

// scanHolds reads one page of the sweep on the database of h.
func scanHolds(
	t *testing.T, h Harness, after changehold.Key, limit int32,
) ([]changehold.Candidate, error) {
	t.Helper()

	scan, ok := h.Jobs.(changehold.Scanner)
	if !ok {
		t.Fatal("the job store has no change hold scanner")
	}

	return scan.ListExpiredHolds(t.Context(), after, limit)
}

// testHoldWithoutPoll proves that a dead runner needs no takeover, reconcile
// or readable job for the scanner to find its hold.
func testHoldWithoutPoll(t *testing.T, h RecorderHarness) {
	t.Helper()

	f := setUp(t, h.Harness)
	ns, err := h.Namespaces.GetNamespace(t.Context(), f.fence.Namespace)
	if err != nil {
		t.Fatal(err)
	}

	j := dispatched(t, h.Harness, f, plannedJob{unit: "", op: job.OperationRefresh, steps: stepsThatMayFail()})
	a := claimOf(t, h.Harness, runnerOne, time.Minute, runnerKind(&j))
	runSteps(t, h, a, noEnd)

	var first changehold.Key

	rows, err := scanHolds(t, h.Harness, first, 1)
	if err != nil || len(rows) != 0 {
		t.Fatalf("live hold = %v, %v, want none", rows, err)
	}

	lapse(t, h.Harness, a)

	want := changehold.Candidate{
		Key: changehold.Key{
			UnitID: f.unit.UnitID(), Cause: changehold.CauseEndNotConfirmed, Job: string(j.ID), Phase: 0,
		},
		NamespaceID: string(ns.ID), Tool: f.unit.Tool(),
	}
	for i := range 2 {
		if i == 1 {
			damage(t, h.Harness, j.ID)
		}

		rows, err = scanHolds(t, h.Harness, first, 1)
		if err != nil || !slices.Equal(rows, []changehold.Candidate{want}) {
			t.Fatalf("expired hold = %v, %v, want %v", rows, err, want)
		}
	}

	rows, err = scanHolds(t, h.Harness, want.Key, 1)
	if err != nil || len(rows) != 0 {
		t.Fatalf("after the expired hold = %v, %v, want none", rows, err)
	}
}

// testHoldScanPages checks pagination through missing operations, across
// phases, jobs and units. Already opened and confirmed rows stay out.
func testHoldScanPages(t *testing.T, h heldHarness) {
	t.Helper()

	h.Exec(t, `INSERT INTO change_holds
 (unit_id,cause,job_id,phase,namespace_id,tool,operation_id,claim_token,started_at_ms,ended_at_ms,end_kind)
 VALUES
 ('ws-b','end-not-confirmed','job-b',0,'ns-1','opentofu','op-missing',1,1,NULL,''),
 ('ws-a','end-not-confirmed','job-b',0,'ns-1','opentofu','op-missing',1,1,NULL,''),
 ('ws-a','end-not-confirmed','job-a',1,'ns-1','opentofu','op-missing',1,1,NULL,''),
 ('ws-a','end-not-confirmed','job-a',0,'ns-1','opentofu','op-missing',1,1,NULL,''),
 ('ws-a','end-not-confirmed','job-ended',0,'ns-1','opentofu','op-missing',1,1,2,'confirmed')`)
	h.Exec(t, openHoldOf("ws-a"))
	var after changehold.Key

	for _, limit := range []int32{0, -1, 1001} {
		if _, err := scanHolds(t, h.Harness, after, limit); !errors.Is(err, changehold.ErrInvalid) {
			t.Fatalf("limit %d = %v, want invalid", limit, err)
		}
	}

	const firstUnit = "ws-a"
	for _, want := range []changehold.Key{
		{UnitID: firstUnit, Cause: changehold.CauseEndNotConfirmed, Job: "job-a", Phase: 0},
		{UnitID: firstUnit, Cause: changehold.CauseEndNotConfirmed, Job: "job-a", Phase: 1},
		{UnitID: firstUnit, Cause: changehold.CauseEndNotConfirmed, Job: "job-b", Phase: 0},
		{UnitID: "ws-b", Cause: changehold.CauseEndNotConfirmed, Job: "job-b", Phase: 0},
	} {
		got, err := scanHolds(t, h.Harness, after, 1)
		if err != nil || len(got) != 1 || got[0].Key != want {
			t.Fatalf("after %v = %v, %v, want %v", after, got, err, want)
		}
		after = got[0].Key
	}

	got, err := scanHolds(t, h.Harness, after, 1)
	if err != nil || len(got) != 0 {
		t.Fatalf("after last hold = %v, %v, want none", got, err)
	}
}

// testReplacedClaim checks that a different live claim of the same operation
// does not keep the original hold out of the scan.
func testReplacedClaim(t *testing.T, h heldHarness) {
	t.Helper()

	f := setUp(t, h.Harness)
	j := dispatched(t, h.Harness, f, plannedJob{unit: "", op: job.OperationRefresh, steps: stepsThatMayFail()})
	a := claimOf(t, h.Harness, runnerOne, time.Minute, runnerKind(&j))
	runSteps(t, h.RecorderHarness, a, noEnd)
	h.Exec(t, "UPDATE durable_operations SET claim_token = claim_token + 1 "+
		"WHERE id IN (SELECT operation_id FROM change_holds)")

	var first changehold.Key
	got, err := scanHolds(t, h.Harness, first, 1)
	if err != nil || len(got) != 1 || got[0].Key.Job != string(j.ID) {
		t.Fatalf("hold of the replaced claim = %v, %v, want the hold of %s", got, err, j.ID)
	}
}
