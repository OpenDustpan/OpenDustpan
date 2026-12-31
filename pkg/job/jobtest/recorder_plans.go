//nolint:exhaustruct_v5 // Optional fields keep their zero values.
package jobtest

import (
	"bytes"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/history"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/secret"
)

// planCases returns the cases of PutPlan that need no state write.
func planCases() []recorderCase {
	return []recorderCase{
		{"plans: a plan phase needs the plan that its steps declare to succeed", testFinishNoPlan},
		{
			"plans: two plan phases get two plan IDs and two sets of part keys, and both plans read back",
			testPlanTwoPhases,
		},
		{"plans: a second plan for the phase is ErrConflict and leaves the first", testPlanTwice},
		{"plans: no part, an unknown kind, a kind twice or no content is ErrInvalid", testPlanInvalidParts},
		{"plans: a phase that is not a plan phase is ErrInvalid and leaves no blob", testPlanWrongPhase},
		{"plans: a plan is stored during a cancel", testPlanCancel},
		{"plans: a plan phase that succeeds during a cancel ends the job", testPlanFinishCancel},
		{"plans: the item key of a plan is of the kind plan", testPlanItemKey},
		{"plans: parallel PutPlan calls give one plan", testPlanParallel},
		{"plans: the store refuses hostile parts and keeps the times of the reserve", testPlanHostileRef},
	}
}

// statePlanCases returns the cases of PutPlan that need a state write.
func statePlanCases() []recorderCase {
	return []recorderCase{
		{"plans: PutPlan stores the plan with the hashes, the state version and the retention", testPlanPut},
		{"plans: a state write after the claim fails the phase with ErrPlanStale", testPutPlanStale},
		{"proxy log: a stale plan ends the phase with one entry", testProxyEntryStalePlan},
		{"plans: a takeover records the state version again, and the plan reads it", testPlanTakeover},
		{
			"plans: a takeover drops the plan of the lost claim, and the new claim stores its own",
			testPlanTakeoverStored,
		},
		{"plans: PutPlan and a state write in parallel agree", testPlanAndStateWrite},
	}
}

// Contents of the plans of the cases.
const (
	displayJSON = `{"changes": 3}`
	applyBinary = "binary plan file"
)

// putPlan stores a plan with the standard contents and fails t on an error.
func putPlan(t *testing.T, h RecorderHarness, a *job.Assignment) job.PlanRef {
	t.Helper()

	p, err := h.Recorder.PutPlan(t.Context(), a.Claim, planParts(displayJSON, applyBinary))
	if err != nil {
		t.Fatalf("PutPlan = %v", err)
	}

	return p
}

// testFinishNoPlan checks that a plan phase whose step declares the outputs of a
// plan does not succeed before the store has that plan with each declared part.
func testFinishNoPlan(t *testing.T, h RecorderHarness) {
	t.Helper()

	f := setUp(t, h.Harness)
	both := []job.OutputKind{job.OutputPlanDisplay, job.OutputPlanApply}

	for i, tc := range []struct {
		name     string
		declared []job.OutputKind
		stored   []job.OutputKind
		want     error
	}{
		{"no plan", both, nil, job.ErrUnprovenSuccess},
		{"no part plan-apply", both, both[:1], job.ErrUnprovenSuccess},
		{"no part plan-display", both, both[1:], job.ErrUnprovenSuccess},
		{"each part", both, both, nil},
		{"no output declared", nil, nil, nil},
	} {
		step := job.Step{
			Name: stepPlan, Role: job.RoleTool, Phase: job.PhasePlan, Args: []string{toolTofu, stepPlan}, Env: nil,
			Dir: "", Timeout: 0, AllowFailure: false, ChangesResources: false, Outputs: nil,
		}
		for _, k := range tc.declared {
			step.Outputs = append(step.Outputs, job.Output{Kind: k, Path: string(k) + ".out", Args: nil})
		}

		j := dispatched(t, h.Harness, f, plannedJob{unit: unitName(i), op: job.OperationPlan, steps: []job.Step{step}})
		a := claimOf(t, h.Harness, runnerOne, longRenew, runnerKind(&j))
		record(t, h.Harness, a, ended(a, step.Name))

		if len(tc.stored) != 0 {
			putPlanKinds(t, h, a, tc.stored)
		}

		err := h.Claimer.Finish(
			t.Context(),
			a.Claim,
			job.Outcome{LeaseLost: false, Succeeded: true, Message: "", ResourcesLeft: nil},
		)
		if !errors.Is(err, tc.want) {
			t.Fatalf("Finish, %s = %v, want %v", tc.name, err, tc.want)
		}

		want := job.StateSucceeded
		if tc.want != nil {
			want = job.StateRunning
		}

		if got := jobOf(t, h.Harness, j.ID); got.State != want {
			t.Fatalf("job, %s = %s, want %s", tc.name, got.State, want)
		}
	}
}

// putPlanKinds stores a plan with one part of each kind for the claim of a.
func putPlanKinds(t *testing.T, h RecorderHarness, a *job.Assignment, kinds []job.OutputKind) {
	t.Helper()

	parts := make([]job.PlanUpload, 0, len(kinds))
	for _, k := range kinds {
		parts = append(parts, job.PlanUpload{Kind: k, Body: strings.NewReader("the " + string(k))})
	}

	if _, err := h.Recorder.PutPlan(t.Context(), a.Claim, parts); err != nil {
		t.Fatalf("PutPlan(%v) = %v", kinds, err)
	}
}

func testPlanPut(t *testing.T, h RecorderHarness) {
	t.Helper()

	f := setUp(t, h.Harness)
	version := writeState(t, h.Harness, f, false)

	a := openPlan(t, h, f, "")
	started := time.Now().Add(-time.Minute)

	p := putPlan(t, h, a)

	if !strings.HasPrefix(p.ID, job.PlanIDPrefix) || p.ItemKey == "" || p.StateVersion != version ||
		len(p.Parts) != planBlobs || p.CreatedAt.Before(started) || !p.RedactedAt.IsZero() ||
		!p.ExpiresAt.Equal(history.ExpiresAt(p.CreatedAt, h.Retention.Plan)) {
		t.Fatalf("PutPlan = %+v, want pln-, an item key, state version %s, two parts, retention", p, version)
	}

	checkPlanParts(t, &p)
	checkPlanRecord(t, h, a, &p)
	h.stored(t, job.PlanItem(historyUnit(a), p.ID), p.ExpiresAt)

	if n := len(blobsUnder(t, h, f.fence.Namespace)); n != planBlobs {
		t.Fatalf("plan blobs = %d, want %d", n, planBlobs)
	}
}

// historyUnit returns the history reference of the unit of the job of a.
func historyUnit(a *job.Assignment) history.Unit {
	u := a.Job.Spec.Unit

	return history.Unit{Namespace: u.Namespace(), Tool: u.Tool(), ID: u.UnitID()}
}

// checkPlanRecord fails t unless the phase of the job of a holds the plan p
// with its state version and its retention, and the binding of the plan has
// both hashes.
func checkPlanRecord(t *testing.T, h RecorderHarness, a *job.Assignment, p *job.PlanRef) {
	t.Helper()

	got := jobOf(t, h.Harness, a.Claim.Job)
	if got.Phases[0].Plan == nil || got.Phases[0].Plan.ID != p.ID || got.Phases[0].StateVersion != p.StateVersion ||
		got.Phases[0].Plan.ExpiresAt.IsZero() {
		t.Fatalf("phase = %+v, want the plan %s with state version %s and its retention", got.Phases[0], p.ID,
			p.StateVersion)
	}

	if b := got.Phases[0].Plan.Binding(); b.Plan != p.ID || b.DisplaySHA256 != hashOf(displayJSON) ||
		b.ApplySHA256 != hashOf(applyBinary) || b.StateVersion != p.StateVersion {
		t.Fatalf("binding = %+v, want the plan, both hashes and the state version", b)
	}
}

// checkPlanParts fails t unless p has the readable part and the apply part with
// the sizes and hashes of their plaintext, and only the apply part is marked
// secret.
func checkPlanParts(t *testing.T, p *job.PlanRef) {
	t.Helper()

	display, apply := p.Part(job.OutputPlanDisplay), p.Part(job.OutputPlanApply)
	if display == nil || apply == nil {
		t.Fatalf("parts = %+v, want a display part and an apply part", p.Parts)
	}

	if display.Size != int64(len(displayJSON)) || display.SHA256 != hashOf(displayJSON) || display.Secret ||
		apply.Size != int64(len(applyBinary)) || apply.SHA256 != hashOf(applyBinary) || !apply.Secret {
		t.Fatalf("parts = %+v, want sizes and hashes of the plaintext, and the apply part marked secret", p.Parts)
	}
}

// testPlanTwoPhases stores a plan in each of two plan phases and checks that
// the plans keep their own ID, their own part keys and their own content.
func testPlanTwoPhases(t *testing.T, h RecorderHarness) {
	t.Helper()

	f := setUp(t, h.Harness)
	first := openPlan(t, h, f, "unit-0")
	second := openPlan(t, h, f, "unit-1")

	one := putPlan(t, h, first)

	two, err := h.Recorder.PutPlan(t.Context(), second.Claim, planParts("other display", "other apply"))
	if err != nil {
		t.Fatalf("PutPlan = %v", err)
	}

	if one.ID == two.ID {
		t.Fatalf("plan IDs = %q and %q, want two IDs", one.ID, two.ID)
	}

	firstKeys := []string{
		planKey(t, first.Claim.Job, one.ID, job.OutputPlanDisplay),
		planKey(t, first.Claim.Job, one.ID, job.OutputPlanApply),
	}

	secondKeys := []string{
		planKey(t, second.Claim.Job, two.ID, job.OutputPlanDisplay),
		planKey(t, second.Claim.Job, two.ID, job.OutputPlanApply),
	}

	for _, key := range firstKeys {
		for _, other := range secondKeys {
			if key == other {
				t.Fatalf("part key %s of both plans, want two sets of keys", key)
			}
		}
	}

	assertPart(t, h, one.ID, job.OutputPlanDisplay, displayJSON)
	assertPart(t, h, one.ID, job.OutputPlanApply, applyBinary)
	assertPart(t, h, two.ID, job.OutputPlanDisplay, "other display")
	assertPart(t, h, two.ID, job.OutputPlanApply, "other apply")
}

func testPlanTwice(t *testing.T, h RecorderHarness) {
	t.Helper()

	f := setUp(t, h.Harness)
	a := openPlan(t, h, f, "")
	first := putPlan(t, h, a)

	_, err := h.Recorder.PutPlan(t.Context(), a.Claim, planParts("other display", "other apply"))
	if !errors.Is(err, job.ErrConflict) {
		t.Fatalf("second PutPlan = %v, want ErrConflict", err)
	}

	got := jobOf(t, h.Harness, a.Claim.Job)
	if got.Phases[0].Plan == nil || got.Phases[0].Plan.ID != first.ID {
		t.Fatalf("plan after a refused second plan = %+v, want %s", got.Phases[0].Plan, first.ID)
	}

	// The blobs of the refused plan are gone. The first plan reads as before.
	if n := len(blobsUnder(t, h, f.fence.Namespace)); n != planBlobs {
		t.Fatalf("plan blobs after a refused plan = %d, want 2", n)
	}

	assertPart(t, h, first.ID, job.OutputPlanDisplay, displayJSON)
}

// assertPart fails t unless the part k of the plan reads as want.
func assertPart(t *testing.T, h RecorderHarness, plan string, k job.OutputKind, want string) {
	t.Helper()

	rc, err := h.Reader.OpenPlanPart(t.Context(), "acme", plan, k)
	if err != nil {
		t.Fatalf("OpenPlanPart(%s, %s) = %v", plan, k, err)
	}

	got, err := readAll(rc)
	if err != nil || string(got) != want {
		t.Fatalf("part %s of %s = %q, %v; want %q", k, plan, got, err, want)
	}
}

func testPlanInvalidParts(t *testing.T, h RecorderHarness) {
	t.Helper()

	f := setUp(t, h.Harness)
	a := openPlan(t, h, f, "")
	cur := versionOf(t, h, a)

	body := func() *bytes.Reader { return bytes.NewReader([]byte("x")) }

	cases := map[string][]job.PlanUpload{
		"no part":         nil,
		"an unknown kind": {{Kind: valueOther, Body: body()}},
		"a kind twice": {
			{Kind: job.OutputPlanDisplay, Body: body()}, {Kind: job.OutputPlanDisplay, Body: body()},
		},
		"no content": {{Kind: job.OutputPlanDisplay, Body: nil}},
	}

	for what, parts := range cases {
		if _, err := h.Recorder.PutPlan(t.Context(), a.Claim, parts); !errors.Is(err, job.ErrInvalid) {
			t.Errorf("PutPlan with %s = %v, want ErrInvalid", what, err)
		}
	}

	if got := versionOf(t, h, a); got != cur {
		t.Fatalf("job version after refused plans = %d, want %d", got, cur)
	}

	if n := len(blobsUnder(t, h, f.fence.Namespace)); n != 0 {
		t.Fatalf("blobs after refused plans = %d, want 0", n)
	}

	// A refused plan does not use the phase: a valid plan still goes in.
	putPlan(t, h, a)
}

func testPlanWrongPhase(t *testing.T, h RecorderHarness) {
	t.Helper()

	f := setUp(t, h.Harness)
	apply := openApply(t, h, f, "unit-0")

	if _, err := h.Recorder.PutPlan(t.Context(), apply.Claim, planParts("a", "b")); !errors.Is(err, job.ErrInvalid) {
		t.Fatalf("PutPlan in an apply phase = %v, want ErrInvalid", err)
	}

	deliverJob(t, h.Harness, f, "unit-1")
	deliver := claimOf(t, h.Harness, "instance-a", time.Minute, job.KindWriteBack)

	if _, err := h.Recorder.PutPlan(t.Context(), deliver.Claim, planParts("a", "b")); !errors.Is(err, job.ErrInvalid) {
		t.Fatalf("PutPlan in a deliver phase = %v, want ErrInvalid", err)
	}

	if n := len(blobsUnder(t, h, f.fence.Namespace)); n != 0 {
		t.Fatalf("blobs after plans in the wrong phase = %d, want 0", n)
	}
}

func testPutPlanStale(t *testing.T, h RecorderHarness) {
	t.Helper()

	f := setUp(t, h.Harness)
	first := writeState(t, h.Harness, f, false)

	a := openPlan(t, h, f, "")

	// A state write lands during the plan phase.
	second := writeState(t, h.Harness, f, false)

	_, err := h.Recorder.PutPlan(t.Context(), a.Claim, planParts("a", "b"))
	if !errors.Is(err, job.ErrPlanStale) {
		t.Fatalf("PutPlan after a state write = %v, want ErrPlanStale", err)
	}

	got := jobOf(t, h.Harness, a.Claim.Job)
	if got.State != job.StateFailed || got.Phases[0].Plan != nil ||
		!strings.Contains(got.Reason, first) || !strings.Contains(got.Reason, second) {
		t.Fatalf("job = %s, plan %+v, reason %q; want failed, no plan, a reason that names both versions",
			got.State, got.Phases[0].Plan, got.Reason)
	}

	if op := opState(t, h.Harness, a.Claim); op.State != durable.StateFailed {
		t.Fatalf("operation after a stale plan = %s, want failed", op.State)
	}

	if n := len(blobsUnder(t, h, f.fence.Namespace)); n != 0 {
		t.Fatalf("blobs after a stale plan = %d, want 0", n)
	}

	// The phase ended, so the claim is gone.
	if _, err = h.Recorder.PutPlan(t.Context(), a.Claim, planParts("a", "b")); !errors.Is(err, job.ErrClaimLost) {
		t.Fatalf("PutPlan after the failed phase = %v, want ErrClaimLost", err)
	}
}

func testPlanTakeover(t *testing.T, h RecorderHarness) {
	t.Helper()

	f := setUp(t, h.Harness)
	writeState(t, h.Harness, f, false)

	j := dispatched(t, h.Harness, f, plannedJob{unit: "", op: job.OperationPlan, steps: nil})
	first := claimOf(t, h.Harness, runnerOne, longRenew, runnerKind(&j))

	current := writeState(t, h.Harness, f, false)

	lapse(t, h.Harness, first)

	second, err := claimAgainOf(t, h.Harness, runnerTwo, runnerKind(&j))
	if err != nil {
		t.Fatalf("takeover = %v", err)
	}

	// The first claim read the old version and lost its claim.
	if _, err = h.Recorder.PutPlan(t.Context(), first.Claim, planParts("a", "b")); !errors.Is(err, job.ErrClaimLost) {
		t.Fatalf("PutPlan by the replaced claim = %v, want ErrClaimLost", err)
	}

	p := putPlan(t, h, second)
	if p.StateVersion != current {
		t.Fatalf("plan state version = %q, want %q: the takeover read it again", p.StateVersion, current)
	}
}

// testPlanTakeoverStored takes a plan phase again that stored its plan, after its lease
// ended and after its runner gave it back. The plan of the earlier claim never counts as
// the plan of the new one, and the audit log names it.
func testPlanTakeoverStored(t *testing.T, h RecorderHarness) {
	t.Helper()

	f := setUp(t, h.Harness)

	for i, lose := range []func(a *job.Assignment){
		func(a *job.Assignment) { lapse(t, h.Harness, a) },
		func(a *job.Assignment) {
			if err := h.Claimer.Release(t.Context(), a.Claim, job.ReleaseGiveBack); err != nil {
				t.Fatalf("Release = %v", err)
			}
		},
	} {
		j := dispatched(t, h.Harness, f, plannedJob{unit: unitName(i), op: job.OperationPlan, steps: nil})
		first := claimOf(t, h.Harness, runnerOne, longRenew, runnerKind(&j))
		old := putPlan(t, h, first)

		lose(first)

		second, err := claimAgainOf(t, h.Harness, runnerTwo, runnerKind(&j))
		if err != nil {
			t.Fatalf("second claim = %v", err)
		}

		checkDroppedPlan(t, h, f, second, &old)

		// A late write of the earlier claim never brings its plan back.
		_, err = h.Recorder.PutPlan(t.Context(), first.Claim, planParts("a", "b"))
		if !errors.Is(err, job.ErrClaimLost) {
			t.Fatalf("PutPlan by the earlier claim = %v, want ErrClaimLost", err)
		}

		p, err := h.Recorder.PutPlan(t.Context(), second.Claim, planParts("new display", "new apply"))
		if err != nil {
			t.Fatalf("PutPlan by the new claim = %v", err)
		}

		if got := jobOf(t, h.Harness, j.ID).Phases[0].Plan; p.ID == old.ID || got == nil || got.ID != p.ID {
			t.Fatalf("plan of the phase = %+v, want the new plan %s and not %s", got, p.ID, old.ID)
		}

		assertPart(t, h, old.ID, job.OutputPlanApply, applyBinary)
		assertPart(t, h, p.ID, job.OutputPlanApply, "new apply")
	}
}

// checkDroppedPlan checks that the phase of the claim a has no plan, and that one entry
// of the claim names the plan old that it dropped.
func checkDroppedPlan(t *testing.T, h RecorderHarness, f fixture, a *job.Assignment, old *job.PlanRef) {
	t.Helper()

	if got := jobOf(t, h.Harness, a.Claim.Job).Phases[0].Plan; a.Job.Phases[0].Plan != nil || got != nil {
		t.Fatalf("plan after the claim = %+v, stored %+v, want none", a.Job.Phases[0].Plan, got)
	}

	named := 0

	entries := claimEntriesOf(t, h.Harness, f)
	for i := range entries {
		e := &entries[i]
		if e.JobID == string(a.Claim.Job) && e.Subject == runnerTwo && e.Outcome == audit.OutcomeSuccess &&
			strings.Contains(e.Reason, old.ID) {
			named++
		}
	}

	if named != 1 {
		t.Fatalf("%d entries name the dropped plan %s, want 1", named, old.ID)
	}
}

func testPlanCancel(t *testing.T, h RecorderHarness) {
	t.Helper()

	f := setUp(t, h.Harness)
	a := openPlan(t, h, f, "")
	mustBegin(t, h, a, stepPlan)
	cancelJob(t, h.Harness, f, a.Claim.Job)

	p := putPlan(t, h, a)

	if got := jobOf(t, h.Harness, a.Claim.Job); got.State != job.StateCanceling || got.Phases[0].Plan == nil ||
		got.Phases[0].Plan.ID != p.ID {
		t.Fatalf("job after a plan during a cancel = %s, plan %+v; want canceling with the plan", got.State,
			got.Phases[0].Plan)
	}

	mustEnd(t, h, a, stepPlan, 0)

	if err := h.Claimer.Finish(t.Context(), a.Claim, succeeded()); err != nil {
		t.Fatalf("Finish during a cancel = %v", err)
	}

	got := jobOf(t, h.Harness, a.Claim.Job)
	if got.State != job.StateCanceled || got.Phases[0].Plan == nil || got.Phases[0].Plan.ID != p.ID {
		t.Fatalf("plan job that succeeded during a cancel = %s, plan %+v; want canceled with the plan",
			got.State, got.Phases[0].Plan)
	}
}

// testPlanFinishCancel checks a plan phase of an apply job that stores its plan
// and succeeds before the executor sees the cancel. The apply phase never
// starts, so nothing approves or applies the plan.
func testPlanFinishCancel(t *testing.T, h RecorderHarness) {
	t.Helper()

	f := setUp(t, h.Harness)
	j := dispatched(t, h.Harness, f, plannedJob{unit: "", op: job.OperationApply, steps: nil})
	a := claimOf(t, h.Harness, runnerOne, longRenew, runnerKind(&j))
	endSteps(t, h.Harness, a)
	cancelJob(t, h.Harness, f, j.ID)
	putPlan(t, h, a)

	err := h.Claimer.Finish(
		t.Context(),
		a.Claim,
		job.Outcome{LeaseLost: false, Succeeded: true, Message: "", ResourcesLeft: nil},
	)
	if err != nil {
		t.Fatalf("Finish during a cancel = %v", err)
	}

	got := jobOf(t, h.Harness, j.ID)
	if got.State != job.StateCanceled || len(got.Phases) != 2 || got.Phases[1].Operation != "" {
		t.Fatalf("job after a plan phase that succeeded during a cancel = %s, phases %+v; want canceled "+
			"with no operation for the apply phase", got.State, got.Phases)
	}
}

func testPlanItemKey(t *testing.T, h RecorderHarness) {
	t.Helper()

	a := openPlan(t, h, setUp(t, h.Harness), "")
	p := putPlan(t, h, a)
	j := jobOf(t, h.Harness, a.Claim.Job)

	k, err := h.ItemKeys.GetItemKey(t.Context(), itemKeyOf(t, &j, secret.ItemKindPlan, p.ID))
	if err != nil || k.ID != p.ItemKey || k.Shredded() {
		t.Fatalf("item key of the plan = %+v, %v; want the live key %s", k, err, p.ItemKey)
	}
}

func testPlanParallel(t *testing.T, h RecorderHarness) {
	t.Helper()

	f := setUp(t, h.Harness)
	a := openPlan(t, h, f, "")

	const writers = 6

	plans := make([]job.PlanRef, writers)
	errs := make([]error, writers)

	var wg sync.WaitGroup

	for i := range writers {
		display := strings.Repeat(string(rune('a'+i)), repeatPlan)
		apply := strings.Repeat(string(rune('A'+i)), repeatPlan)

		wg.Go(func() { plans[i], errs[i] = h.Recorder.PutPlan(t.Context(), a.Claim, planParts(display, apply)) })
	}

	wg.Wait()

	winner := -1

	for i, err := range errs {
		switch {
		case err == nil && winner < 0:
			winner = i
		case err == nil:
			t.Errorf("writers %d and %d both stored a plan", winner, i)
		case !errors.Is(err, job.ErrConflict):
			t.Errorf("writer %d: PutPlan = %v, want nil or ErrConflict", i, err)
		default:
		}
	}

	if winner < 0 {
		t.Fatal("no writer stored a plan")
	}

	got := jobOf(t, h.Harness, a.Claim.Job)
	if got.Phases[0].Plan == nil || got.Phases[0].Plan.ID != plans[winner].ID {
		t.Fatalf("plan of the job = %+v, want the plan of writer %d", got.Phases[0].Plan, winner)
	}

	// Only the blobs of the winner stay, and they read as its content.
	if n := len(blobsUnder(t, h, f.fence.Namespace)); n != planBlobs {
		t.Fatalf("plan blobs = %d, want the 2 of the winner", n)
	}

	assertPart(t, h, plans[winner].ID, job.OutputPlanDisplay, strings.Repeat(string(rune('a'+winner)), repeatPlan))
	assertPart(t, h, plans[winner].ID, job.OutputPlanApply, strings.Repeat(string(rune('A'+winner)), repeatPlan))
}

func testPlanAndStateWrite(t *testing.T, h RecorderHarness) {
	t.Helper()

	f := setUp(t, h.Harness)
	first := writeState(t, h.Harness, f, false)

	a := openPlan(t, h, f, "")

	if h.WriteState == nil {
		t.Fatal("the harness gives no state writer")
	}

	var (
		wg       sync.WaitGroup
		planErr  error
		stateErr error
	)

	wg.Go(func() { _, planErr = h.Recorder.PutPlan(t.Context(), a.Claim, planParts("a", "b")) })
	wg.Go(func() { _, stateErr = h.WriteState(t.Context(), f.fence, f.unit, false) })
	wg.Wait()

	if stateErr != nil {
		t.Fatalf("WriteState = %v", stateErr)
	}

	// Either the plan went in before the state write, or the state write came
	// first and the phase failed. Never a plan that read another version, never
	// a phase that failed with a plan stored.
	got := jobOf(t, h.Harness, a.Claim.Job)

	switch {
	case planErr == nil:
		if got.Phases[0].Plan == nil || got.Phases[0].Plan.StateVersion != first ||
			got.State != job.StateRunning {
			t.Fatalf("plan stored: job %s, plan %+v; want running with a plan of state version %s", got.State,
				got.Phases[0].Plan, first)
		}
	case errors.Is(planErr, job.ErrPlanStale):
		if got.State != job.StateFailed || got.Phases[0].Plan != nil {
			t.Fatalf("plan stale: job %s, plan %+v; want failed with no plan", got.State, got.Phases[0].Plan)
		}
	default:
		t.Fatalf("PutPlan = %v, want nil or ErrPlanStale", planErr)
	}
}

// planReadCases returns the cases of the reads of plans that need no state
// write.
func planReadCases() []recorderCase {
	return []recorderCase{
		{"plan reads: both parts read as their content", testPlanReadParts},
		{"plan reads: an unknown plan, part or namespace is ErrNotFound", testPlanReadUnknown},
		{"plan reads: a shredded key is ErrShredded, also with no blob left", testPlanReadShredded},
		{"plan reads: a damaged or moved part blob does not read as content", testPlanReadDamaged},
	}
}

// statePlanReadCases returns the cases of the reads of plans that need a
// state write.
func statePlanReadCases() []recorderCase {
	return []recorderCase{
		{"plan reads: a replan clears the phase and the old plan still reads", testPlanReadAfterReplan},
		{"plans: a finished plan phase runs again after a replan", testPlanRunsAgain},
		{"proxy log: a plan phase that runs again has its own log and entry", testProxyReplan},
		{"plans: a runner that refused the plan phase can plan again after a replan", testReplanAfterRefusal},
		{
			"plan reads: a second plan of the same job after a replan gets its own part keys, and both plans read back",
			testPlanSecondPlanAfterReplan,
		},
	}
}

func testPlanReadParts(t *testing.T, h RecorderHarness) {
	t.Helper()

	a := openPlan(t, h, setUp(t, h.Harness), "")
	p := putPlan(t, h, a)

	assertPart(t, h, p.ID, job.OutputPlanDisplay, displayJSON)
	assertPart(t, h, p.ID, job.OutputPlanApply, applyBinary)
}

func testPlanReadUnknown(t *testing.T, h RecorderHarness) {
	t.Helper()

	a := openPlan(t, h, setUp(t, h.Harness), "")

	one, err := h.Recorder.PutPlan(t.Context(), a.Claim, []job.PlanUpload{
		{Kind: job.OutputPlanDisplay, Body: strings.NewReader("only display")},
	})
	if err != nil {
		t.Fatalf("PutPlan = %v", err)
	}

	_, err = h.Reader.OpenPlanPart(t.Context(), "acme", one.ID, job.OutputPlanApply)
	if !errors.Is(
		err,
		job.ErrNotFound,
	) {
		t.Errorf("OpenPlanPart of a part that the plan has not = %v, want ErrNotFound", err)
	}

	if _, err = h.Reader.OpenPlanPart(t.Context(), "acme", one.ID, valueOther); !errors.Is(err, job.ErrNotFound) {
		t.Errorf("OpenPlanPart of an unknown kind = %v, want ErrNotFound", err)
	}

	for _, id := range []string{"pln-unknown", "", "jlv-x", "../x"} {
		_, err = h.Reader.OpenPlanPart(t.Context(), "acme", id, job.OutputPlanDisplay)
		if !errors.Is(
			err,
			job.ErrNotFound,
		) &&
			!errors.Is(err, job.ErrInvalid) {
			t.Errorf("OpenPlanPart(%q) = %v, want ErrNotFound", id, err)
		}
	}

	if _, err = h.Domain.CreateNamespace(t.Context(), valueOther); err != nil {
		t.Fatalf("CreateNamespace = %v", err)
	}

	_, err = h.Reader.OpenPlanPart(t.Context(), valueOther, one.ID, job.OutputPlanDisplay)
	if !errors.Is(
		err,
		job.ErrNotFound,
	) {
		t.Errorf("OpenPlanPart of a plan of another namespace = %v, want ErrNotFound", err)
	}
}

func testPlanReadShredded(t *testing.T, h RecorderHarness) {
	t.Helper()

	f := setUp(t, h.Harness)
	a := openPlan(t, h, f, "")
	p := putPlan(t, h, a)
	j := jobOf(t, h.Harness, a.Claim.Job)

	_, err := h.ItemKeys.ShredItemKey(t.Context(), itemKeyOf(t, &j, secret.ItemKindPlan, p.ID), time.Now(), f.fence)
	if err != nil {
		t.Fatalf("ShredItemKey = %v", err)
	}

	for _, k := range []job.OutputKind{job.OutputPlanDisplay, job.OutputPlanApply} {
		_, openErr := h.Reader.OpenPlanPart(t.Context(), "acme", p.ID, k)
		if !errors.Is(openErr, secret.ErrShredded) {
			t.Errorf("OpenPlanPart(%s) of a shredded plan = %v, want ErrShredded", k, openErr)
		}
	}

	for _, o := range blobsUnder(t, h, f.fence.Namespace) {
		if delErr := h.Blobs.Delete(t.Context(), o.Key); delErr != nil {
			t.Fatalf("delete blob: %v", delErr)
		}
	}

	_, err = h.Reader.OpenPlanPart(t.Context(), "acme", p.ID, job.OutputPlanDisplay)
	if !errors.Is(
		err,
		secret.ErrShredded,
	) {
		t.Errorf("OpenPlanPart of a shredded plan with no blob = %v, want ErrShredded", err)
	}
}

// planKeys holds the blob keys of the two parts of a plan.
type planKeys struct{ display, apply blob.Key }

// planBlobKeys returns the blob keys of the display part and of the apply part
// of the one plan in the namespace ns.
func planBlobKeys(t *testing.T, h RecorderHarness, ns namespace.Name) planKeys {
	t.Helper()

	var keys planKeys

	objects := blobsUnder(t, h, ns)
	for _, o := range objects {
		switch {
		case strings.HasSuffix(o.Key.String(), "/"+string(job.OutputPlanDisplay)):
			keys.display = o.Key
		case strings.HasSuffix(o.Key.String(), "/"+string(job.OutputPlanApply)):
			keys.apply = o.Key
		default:
		}
	}

	if keys.display == "" || keys.apply == "" {
		t.Fatalf("plan blobs = %v, want a display and an apply part", objects)
	}

	return keys
}

func testPlanReadDamaged(t *testing.T, h RecorderHarness) {
	t.Helper()

	f := setUp(t, h.Harness)
	a := openPlan(t, h, f, "")
	p := putPlan(t, h, a)

	keys := planBlobKeys(t, h, f.fence.Namespace)
	dKey, aKey := keys.display, keys.apply
	goodDisplay, goodApply := rawBlob(t, h, dKey), rawBlob(t, h, aKey)

	flipped := bytes.Clone(goodDisplay)
	flipped[len(flipped)-1] ^= 0x01

	cases := []struct {
		name    string
		display []byte
		apply   []byte
	}{
		{"a flipped byte", flipped, goodApply},
		{"parts swapped", goodApply, goodDisplay},
		{"a cut part", goodDisplay[:len(goodDisplay)-4], goodApply},
	}

	for _, tc := range cases {
		replaceRaw(t, h, dKey, tc.display)
		replaceRaw(t, h, aKey, tc.apply)

		rc, err := h.Reader.OpenPlanPart(t.Context(), "acme", p.ID, job.OutputPlanDisplay)
		if err == nil {
			_, err = readAll(rc)
		}

		if !errors.Is(err, secret.ErrDecrypt) {
			t.Errorf("read of the display part with %s = %v, want ErrDecrypt", tc.name, err)
		}
	}
}

func testPlanReadAfterReplan(t *testing.T, h RecorderHarness) {
	t.Helper()

	f := setUp(t, h.Harness)
	writeState(t, h.Harness, f, false)

	j := dispatched(t, h.Harness, f, plannedJob{unit: "", op: job.OperationApply, steps: nil})
	a := claimOf(t, h.Harness, runnerOne, time.Minute, runnerKind(&j))
	p := putPlan(t, h, a)

	endSteps(t, h.Harness, a)

	if err := h.Claimer.Finish(t.Context(), a.Claim, succeeded()); err != nil {
		t.Fatalf("Finish = %v", err)
	}

	writeState(t, h.Harness, f, false)

	cur := jobOf(t, h.Harness, j.ID)
	c := dispatch(&cur)
	c.PlanNotBefore = time.Now().Add(-job.DefaultMaxPlanAge)

	if _, err := h.Jobs.Apply(t.Context(), c, f.fence, nil); !errors.Is(err, job.ErrPlanStale) {
		t.Fatalf("dispatch of the apply phase after a state write = %v, want ErrPlanStale", err)
	}

	back := apply(t, h.Harness, f, change(&cur, job.EventReplan))
	if back.Phases[0].Plan != nil {
		t.Fatalf("plan after a replan = %+v, want none", back.Phases[0].Plan)
	}

	// The old plan stays a history item until its retention ends.
	assertPart(t, h, p.ID, job.OutputPlanDisplay, displayJSON)
}

// testReplanAfterRefusal lets a runner refuse the plan phase and another runner plan
// it, and then lets the job plan again. The runner that refused gets the next plan at
// once: the refusals of the run before do not count for the next one.
//
// Removal test: keep the avoided runners when the operation starts again, and the runner
// gets no work.
func testReplanAfterRefusal(t *testing.T, h RecorderHarness) {
	t.Helper()

	h.Harness = withOthers(t, h.Harness, &fixedOthers{found: true, err: nil, mu: sync.Mutex{}, refused: nil})
	f := setUp(t, h.Harness)
	writeState(t, h.Harness, f, false)

	steps := changeSteps()
	steps[0].Phase = job.PhasePlan

	j := dispatched(t, h.Harness, f, plannedJob{unit: "", op: job.OperationApply, steps: steps})
	refuse(t, h.Harness, &j, runnerOne, job.ReleaseImagePullFailed)
	noWork(t, h.Harness, runnerOne, runnerKind(&j), "of a phase that it refused")
	planOnce(t, h, runnerTwo, &j)

	writeState(t, h.Harness, f, false)

	cur := jobOf(t, h.Harness, j.ID)
	if _, err := h.Jobs.Apply(t.Context(), freshDispatch(&cur), f.fence, nil); !errors.Is(err, job.ErrPlanStale) {
		t.Fatalf("dispatch of the apply phase after a state write = %v, want ErrPlanStale", err)
	}

	replan := change(&cur, job.EventReplan)
	replan.Reason = staleReason

	back := apply(t, h.Harness, f, replan)
	if n := len(back.Phases[0].Refusals); n != 0 {
		t.Fatalf("refusals after a replan = %d, want none", n)
	}

	again := apply(t, h.Harness, f, dispatch(&back))
	planOnce(t, h, runnerOne, &again)
}

// testPlanRunsAgain finishes a plan phase, changes the state, and lets the job
// plan again. The next dispatch must give the ended plan phase to a runner:
// the claim gets a larger token, the first claim stays dead, the records of
// both runs stay, and the apply phase follows the second plan.
func testPlanRunsAgain(t *testing.T, h RecorderHarness) {
	t.Helper()

	f := setUp(t, h.Harness)
	writeState(t, h.Harness, f, false)

	steps := changeSteps()
	steps[0].Phase = job.PhasePlan

	j := dispatched(t, h.Harness, f, plannedJob{unit: "", op: job.OperationApply, steps: steps})
	first := planRun(t, h, runnerOne, &j)

	const replans = 2

	for range replans {
		writeState(t, h.Harness, f, false)

		cur := jobOf(t, h.Harness, j.ID)
		if _, err := h.Jobs.Apply(t.Context(), freshDispatch(&cur), f.fence, nil); !errors.Is(err, job.ErrPlanStale) {
			t.Fatalf("dispatch of the apply phase after a state write = %v, want ErrPlanStale", err)
		}

		replan := change(&cur, job.EventReplan)
		replan.Reason = staleReason

		back := apply(t, h.Harness, f, replan)
		if p := back.Phases[0]; len(p.Refusals) != 0 || !p.StartedAt.IsZero() || !p.FinishedAt.IsZero() {
			t.Fatalf("plan phase after a replan = %+v, want no refusal, no start and no end", p)
		}

		again := apply(t, h.Harness, f, dispatch(&back))
		if again.Phases[0].Operation != string(first.Claim.Claim.Operation) {
			t.Fatalf("operation = %s, want %s: a phase has one operation", again.Phases[0].Operation,
				first.Claim.Claim.Operation)
		}

		next := planRun(t, h, runnerTwo, &again)
		if next.Claim.Claim.Token <= first.Claim.Claim.Token {
			t.Fatalf("token of the next run = %d, want more than %d", next.Claim.Claim.Token, first.Claim.Claim.Token)
		}

		if err := h.Recorder.BeginStep(t.Context(), first.Claim, stepPrepare); !errors.Is(err, job.ErrClaimLost) {
			t.Fatalf("BeginStep of the run before = %v, want ErrClaimLost", err)
		}

		first = next
	}

	checkAttempts(t, h, j.ID, replans)

	cur := jobOf(t, h.Harness, j.ID)
	if n := len(cur.Phases[0].Steps); n != replans+1 {
		t.Fatalf("records of the plan phase = %d, want one of each run", n)
	}

	cur = allowPlan(t, h.Harness, f, &cur)

	moved := apply(t, h.Harness, f, freshDispatch(&cur))
	if moved.State != job.StateDispatched || moved.Current != 1 {
		t.Fatalf("job = %s at phase %d, want the apply phase dispatched", moved.State, moved.Current)
	}
}

// checkAttempts checks that the plan phase of the job id keeps the record of each of
// the want attempts that a replan ended, and that each record names its own
// plan, which still reads.
func checkAttempts(t *testing.T, h RecorderHarness, id job.ID, want int) {
	t.Helper()

	cur := jobOf(t, h.Harness, id)

	p := cur.Phases[0]
	if len(p.Earlier) != want {
		t.Fatalf("earlier attempts = %d, want %d", len(p.Earlier), want)
	}

	seen := map[string]bool{p.Plan.ID: true}

	for i := range p.Earlier {
		a := &p.Earlier[i]
		checkAttempt(t, a, i+1, p.Earlier[0].Claims)

		if seen[a.Plan] {
			t.Fatalf("attempt %d names the plan %q of another attempt", i, a.Plan)
		}

		seen[a.Plan] = true

		assertPart(t, h, a.Plan, job.OutputPlanDisplay, displayJSON)
	}

	if p.StartedAt.Before(p.Earlier[want-1].ReplacedAt) {
		t.Fatalf("start of the attempt that goes on = %v, want a time after the replan", p.StartedAt)
	}
}

// checkAttempt checks the record a of the attempt with the number n, from 1. Each
// attempt has the same number of claims and one step record.
func checkAttempt(t *testing.T, a *job.PhaseAttempt, n, claims int) {
	t.Helper()

	if a.Claims != n*claims || a.Steps != n || a.Executor == "" || a.StateVersion == "" || a.Reason != staleReason {
		t.Fatalf("attempt %d = %+v, want its own claims, steps, runner, state version and reason", n, *a)
	}

	if a.StartedAt.IsZero() || a.FinishedAt.Before(a.StartedAt) || a.ReplacedAt.Before(a.FinishedAt) {
		t.Fatalf("times of attempt %d = %+v, want the start, the end and the replan in order", n, *a)
	}
}

// staleReason is the reason of each replan of testPlanRunsAgain.
const staleReason = "the state of the unit changed"

// freshDispatch returns the dispatch of j with the default plan age.
func freshDispatch(j *job.Job) job.Change {
	c := dispatch(j)
	c.PlanNotBefore = time.Now().Add(-job.DefaultMaxPlanAge)

	return c
}

// planRun refuses the plan phase of j, claims it for owner, records a step, stores a plan
// and finishes the phase.
func planRun(t *testing.T, h RecorderHarness, owner string, j *job.Job) *job.Assignment {
	t.Helper()

	// One refusal in each run: the refusals of all runs together would fail the
	// phase.
	refused := claimOf(t, h.Harness, owner, longRenew, runnerKind(j))
	if err := h.Claimer.Release(t.Context(), refused.Claim, job.ReleaseStepUserRefused); err != nil {
		t.Fatalf("Release = %v", err)
	}

	return planOnce(t, h, owner, j)
}

// planOnce claims the plan phase of j for owner, stores a plan and finishes the phase.
func planOnce(t *testing.T, h RecorderHarness, owner string, j *job.Job) *job.Assignment {
	t.Helper()

	a := claimOf(t, h.Harness, owner, longRenew, runnerKind(j))

	mustBegin(t, h, a, stepPrepare)
	mustEnd(t, h, a, stepPrepare, 0)
	putPlan(t, h, a)

	if err := h.Claimer.Finish(t.Context(), a.Claim, succeeded()); err != nil {
		t.Fatalf("Finish = %v", err)
	}

	return a
}

// testPlanSecondPlanAfterReplan stores a plan in a plan phase, replans the
// job and stores a second plan in the same phase of the same job. The phase
// runs again under a second claim of its operation, so that both plans
// belong to one job. The two plans must keep their own part keys, and both
// must read back.
func testPlanSecondPlanAfterReplan(t *testing.T, h RecorderHarness) {
	t.Helper()

	f := setUp(t, h.Harness)
	writeState(t, h.Harness, f, false)

	j := dispatched(t, h.Harness, f, plannedJob{unit: "", op: job.OperationApply, steps: nil})
	a := claimOf(t, h.Harness, runnerOne, longRenew, runnerKind(&j))
	p := putPlan(t, h, a)

	// The phase ends without ending its operation: the replan below gives
	// the phase back to a new claim of that operation, and a completed
	// operation cannot be claimed again.
	cur := jobOf(t, h.Harness, j.ID)
	cur = apply(t, h.Harness, f, change(&cur, job.EventPhaseDone))

	writeState(t, h.Harness, f, false)

	c := dispatch(&cur)
	c.PlanNotBefore = time.Now().Add(-job.DefaultMaxPlanAge)

	if _, err := h.Jobs.Apply(t.Context(), c, f.fence, nil); !errors.Is(err, job.ErrPlanStale) {
		t.Fatalf("dispatch of the apply phase after a state write = %v, want ErrPlanStale", err)
	}

	back := apply(t, h.Harness, f, change(&cur, job.EventReplan))
	if back.Phases[0].Plan != nil {
		t.Fatalf("plan after a replan = %+v, want none", back.Phases[0].Plan)
	}

	lapse(t, h.Harness, a)

	again := apply(t, h.Harness, f, dispatch(&back))
	second := claimOf(t, h.Harness, runnerTwo, time.Minute, runnerKind(&again))

	two, err := h.Recorder.PutPlan(t.Context(), second.Claim, planParts("other display", "other apply"))
	if err != nil {
		t.Fatalf("PutPlan = %v", err)
	}

	if a.Claim.Job != second.Claim.Job {
		t.Fatalf("plan jobs = %s and %s, want one job", a.Claim.Job, second.Claim.Job)
	}

	if p.ID == two.ID {
		t.Fatalf("plan IDs = %q and %q, want two IDs", p.ID, two.ID)
	}

	// No part key of one plan equals a part key of the other, because the
	// key carries the plan ID.
	kinds := []job.OutputKind{job.OutputPlanDisplay, job.OutputPlanApply}

	for _, one := range kinds {
		for _, other := range kinds {
			firstKey := planKey(t, a.Claim.Job, p.ID, one)
			secondKey := planKey(t, second.Claim.Job, two.ID, other)
			if firstKey == secondKey {
				t.Fatalf("part key %s of both plans of one job, want two sets of keys", firstKey)
			}
		}
	}

	assertPart(t, h, p.ID, job.OutputPlanDisplay, displayJSON)
	assertPart(t, h, p.ID, job.OutputPlanApply, applyBinary)
	assertPart(t, h, two.ID, job.OutputPlanDisplay, "other display")
	assertPart(t, h, two.ID, job.OutputPlanApply, "other apply")
}

// hostilePart returns a valid part of kind k, which the cases change.
func hostilePart(k job.OutputKind) job.PlanPart {
	return job.PlanPart{
		Kind: k, Size: 1, SHA256: emptySHA256, Secret: k == job.OutputPlanApply, StoredSize: 0, StoredMD5: "",
	}
}

// hostilePartCases returns the lists of parts that the store refuses, by what
// is wrong with each.
func hostilePartCases() map[string][]job.PlanPart {
	upper := hostilePart(job.OutputPlanDisplay)
	upper.SHA256 = strings.ToUpper(emptySHA256)

	short := hostilePart(job.OutputPlanDisplay)
	short.SHA256 = emptySHA256[:10]

	negative := hostilePart(job.OutputPlanDisplay)
	negative.Size = -1

	huge := hostilePart(job.OutputPlanDisplay)
	huge.Size = job.MaxPlanPart + 1

	unknown := hostilePart(valueOther)

	notSecret := hostilePart(job.OutputPlanApply)
	notSecret.Secret = false

	secretDisplay := hostilePart(job.OutputPlanDisplay)
	secretDisplay.Secret = true

	cases := map[string][]job.PlanPart{
		"no part": nil,
		"three parts": {
			hostilePart(job.OutputPlanDisplay),
			hostilePart(job.OutputPlanApply),
			hostilePart(job.OutputPlanApply),
		},
		"an unknown kind":                  {unknown},
		"a kind twice":                     {hostilePart(job.OutputPlanApply), hostilePart(job.OutputPlanApply)},
		"a hash in capitals":               {upper},
		"a short hash":                     {short},
		"a negative size":                  {negative},
		"a size above the limit":           {huge},
		"an apply part that is not secret": {notSecret},
		"a display part that is secret":    {secretDisplay},
	}

	return cases
}

// testPlanHostileRef sends a hostile PlanRef directly to the store, as if the
// recorder had not checked its uploads.
//
// Defense in depth: the recorder checks the uploads and builds the parts
// itself. The store checks the parts again, and takes the times from the
// reserve, so a caller of the store cannot skip either layer.
func testPlanHostileRef(t *testing.T, h RecorderHarness) {
	t.Helper()

	f := setUp(t, h.Harness)
	a := openPlan(t, h, f, "")
	np := newPlanFor(t, h, a)

	reserved, err := h.Records.ReservePlan(t.Context(), a.Claim, np)
	if err != nil {
		t.Fatalf("ReservePlan = %v", err)
	}

	cases := hostilePartCases()

	for what, parts := range cases {
		hostile := reserved
		hostile.Parts = parts

		if _, putErr := h.Records.PutPlan(t.Context(), a.Claim, hostile); !errors.Is(putErr, job.ErrInvalid) {
			t.Errorf("PutPlan with %s = %v, want ErrInvalid", what, putErr)
		}
	}

	if _, readErr := h.Records.Plan(t.Context(), f.fence.Namespace, reserved.ID); !errors.Is(readErr, job.ErrNotFound) {
		t.Fatalf("Plan after the refused parts = %v, want ErrNotFound: it still has no part", readErr)
	}

	// Valid parts with the times of the caller: the store keeps the times of
	// the reserve.
	hostile := reserved
	hostile.Parts = []job.PlanPart{hostilePart(job.OutputPlanDisplay)}
	hostile.CreatedAt = time.Date(1999, 1, 1, 0, 0, 0, 0, time.UTC)
	hostile.ExpiresAt = time.Date(2999, 1, 1, 0, 0, 0, 0, time.UTC)
	hostile.RedactedAt = time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)

	out, err := h.Records.PutPlan(t.Context(), a.Claim, hostile)
	if err != nil {
		t.Fatalf("PutPlan with valid parts = %v", err)
	}

	if !out.CreatedAt.Equal(reserved.CreatedAt) || !out.ExpiresAt.Equal(reserved.ExpiresAt) ||
		!out.RedactedAt.IsZero() ||
		len(out.Parts) != 1 {
		t.Fatalf("PutPlan = %+v, want the times of the reserve %+v and one part", out, reserved)
	}

	checkStoredTimes(t, h, f.fence.Namespace, &reserved)
}

// checkStoredTimes fails t unless the stored plan has the times of reserved and
// no redaction.
func checkStoredTimes(t *testing.T, h RecorderHarness, ns namespace.Name, reserved *job.PlanRef) {
	t.Helper()

	rec, err := h.Records.Plan(t.Context(), ns, reserved.ID)
	if err != nil || rec.Plan == nil || !rec.Plan.CreatedAt.Equal(reserved.CreatedAt) ||
		!rec.Plan.ExpiresAt.Equal(reserved.ExpiresAt) || !rec.Plan.RedactedAt.IsZero() {
		t.Fatalf("stored plan = %+v, %v; want the times of the reserve", rec.Plan, err)
	}
}
