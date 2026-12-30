package durabletest

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/durable"
)

// livingLease is the lease of a claim whose expiry a case only waits for.
const livingLease = 20 * time.Millisecond

// livingCases are the cases of a step that does not end while the process of
// its holder lives.
func livingCases() []struct {
	name string
	run  func(t *testing.T, h Harness)
} {
	return []struct {
		name string
		run  func(t *testing.T, h Harness)
	}{
		{"an operation runs after 19 living expiries", testLivingBelowLimit},
		{"a runner ends an operation at 20 living expiries", testLivingAtLimit},
		{"a recorded step sets the living expiries to 0", testLivingStepResets},
		{"the record of a failure keeps the living expiries", testLivingStaysAtFailure},
		{"a stopped holder does not change the living expiries", testLivingDeadHolder},
		{"a second check adds a living expiry of the open step only", testRecheckAddsLiving},
		{"the end of a stuck step fails the operation", testFailStuck},
		{"the end of a stuck step refuses a wrong claim and a wrong value", testFailStuckRefuses},
		{"the end of a stuck step during a cancel ends the operation canceled", testFailStuckCanceled},
	}
}

// expireLiving claims the operation n times as ownerA, waits for each expiry,
// and then writes the heartbeat of ownerA. The next claim counts the last one.
func expireLiving(t *testing.T, s durable.Store, n int) {
	t.Helper()

	for range n {
		held := mustClaim(t, s, ownerA, livingLease, kindA)
		waitClockPast(t, s, held.Claim)
		beatAs(t, s, ownerA)
	}
}

// checkLiving fails when op, or its stored row, does not hold want.
func checkLiving(t *testing.T, s durable.Store, op durable.Operation, want durable.ExpiryCounts) {
	t.Helper()

	stored := mustGet(t, s, op.ID)
	inClaim := durable.ExpiryCounts{Expiries: op.Expiries, Living: op.LivingExpiries}
	inStore := durable.ExpiryCounts{Expiries: stored.Expiries, Living: stored.LivingExpiries}

	if inClaim != want || inStore != want {
		t.Fatalf("expiries = %+v in the claim and %+v in the store, want %+v", inClaim, inStore, want)
	}
}

// runAfterLiving runs one operation after n living expiries and returns it.
func runAfterLiving(t *testing.T, h Harness, n int) durable.Operation {
	t.Helper()

	a, b := h.Open(t, 0), h.Open(t, 0)
	op := mustStart(t, a, "k", kindA)

	expireLiving(t, a, n)

	if err := gapRunner(t, b).RunOnce(t.Context()); err != nil {
		t.Fatalf("RunOnce: %v", err)
	}

	return mustGet(t, a, op.ID)
}

func testLivingBelowLimit(t *testing.T, h Harness) {
	t.Helper()

	got := runAfterLiving(t, h, durable.StuckStepLimit-1)
	if got.State != durable.StateSucceeded || got.Expiries != 0 {
		t.Fatalf("operation after 19 living expiries = %+v, want succeeded with no counted expiry", got)
	}
}

func testLivingAtLimit(t *testing.T, h Harness) {
	t.Helper()

	got := runAfterLiving(t, h, durable.StuckStepLimit)
	want := durable.StuckStepError{Step: "one", Expiries: durable.StuckStepLimit}

	if got.State != durable.StateFailed || !strings.Contains(got.LastError, want.Error()) ||
		got.LivingExpiries != durable.StuckStepLimit || len(got.Steps) != 0 {
		t.Fatalf("operation after 20 living expiries = %+v, want failed with %q and no step", got, want)
	}
}

func testLivingStepResets(t *testing.T, h Harness) {
	t.Helper()

	a, b := h.Open(t, 0), h.Open(t, 0)
	mustStart(t, a, "k", kindA)
	expireLiving(t, a, 2)

	held := mustClaim(t, b, ownerA, shortLease, kindA)
	checkLiving(t, a, held, durable.ExpiryCounts{Expiries: 0, Living: 2})

	if err := b.RecordStep(t.Context(), held.Claim.Step("first"), nil); err != nil {
		t.Fatalf("RecordStep: %v", err)
	}

	if got := mustGet(t, a, held.ID); got.LivingExpiries != 0 {
		t.Fatalf("living expiries after a recorded step = %d, want 0", got.LivingExpiries)
	}

	waitClockPast(t, a, held.Claim)
	beatAs(t, a, ownerA)

	checkLiving(t, a, claimWhenExpired(t, b), durable.ExpiryCounts{Expiries: 0, Living: 1})
}

// testLivingStaysAtFailure ends a stuck step with a hook that records the
// failure and one more step, as the end of a restore does.
func testLivingStaysAtFailure(t *testing.T, h Harness) {
	t.Helper()

	a, b := h.Open(t, 0), h.Open(t, 0)
	op := mustStart(t, a, "k", kindA)

	expireLiving(t, a, durable.StuckStepLimit)

	record := func(ctx context.Context, sc durable.StepContext, cause error) error {
		for _, name := range []string{durable.StepFailed, "cleanup"} {
			if err := b.RecordStep(ctx, sc.Operation.Claim.Step(name), nil); err != nil {
				return fmt.Errorf("record %s: %w", name, err)
			}
		}

		return cause
	}

	if err := kindRunner(t, b, record).RunOnce(t.Context()); err != nil {
		t.Fatalf("RunOnce: %v", err)
	}

	got := mustGet(t, a, op.ID)
	if got.State != durable.StateFailed || got.LivingExpiries != durable.StuckStepLimit || len(got.Steps) != 2 {
		t.Fatalf("operation after the record of a failure = %+v, want failed with 20 living expiries and 2 steps", got)
	}
}

func testLivingDeadHolder(t *testing.T, h Harness) {
	t.Helper()

	const crashed = "instance-crashed"

	a, b := h.Open(t, 0), h.Open(t, 0)
	mustStart(t, a, "k", kindA)
	expireLiving(t, a, 2)

	dead := mustClaim(t, a, crashed, livingLease, kindA)
	waitClockPast(t, a, dead.Claim)

	checkLiving(t, a, claimWhenExpired(t, b), durable.ExpiryCounts{Expiries: 1, Living: 2})
}

// testRecheckAddsLiving expires one claim before a recorded step and one after
// it. Both holders beat only after the takeover.
func testRecheckAddsLiving(t *testing.T, h Harness) {
	t.Helper()

	a, b := h.Open(t, 0), h.Open(t, 0)
	mustStart(t, a, "k", kindA)

	before := mustClaim(t, a, ownerA, livingLease, kindA)
	waitClockPast(t, a, before.Claim)

	held := mustClaim(t, a, ownerA, liveLease, kindA)
	if err := a.RecordStep(t.Context(), held.Claim.Step("first"), nil); err != nil {
		t.Fatalf("RecordStep: %v", err)
	}

	taken := claimWhenExpired(t, b)
	checkLiving(t, a, taken, durable.ExpiryCounts{Expiries: 2, Living: 0})

	// A takeover can occur at the exact millisecond of expiry. Only a
	// heartbeat strictly after that expiry proves the holder lived past it.
	waitClockPast(t, a, held.Claim)
	beatAs(t, a, ownerA)

	want := durable.ExpiryCounts{Expiries: 0, Living: 1}

	// A second call finds the expiries gone and adds nothing more.
	for range 2 {
		got, err := b.RecheckExpiries(t.Context(), taken.Claim)
		if err != nil || got != want {
			t.Fatalf("RecheckExpiries = %+v, %v, want %+v", got, err, want)
		}
	}

	checkLiving(t, a, mustGet(t, b, taken.ID), want)
}

// stuckStep is a valid value of FailStuck.
func stuckStep() durable.StuckStepError {
	return durable.StuckStepError{Step: "one", Expiries: durable.StuckStepLimit}
}

func testFailStuck(t *testing.T, h Harness) {
	t.Helper()

	a := h.Open(t, 0)
	mustStart(t, a, "k", kindA)
	held := mustClaim(t, a, ownerA, liveLease, kindA)

	if err := a.FailStuck(t.Context(), held.Claim, stuckStep()); err != nil {
		t.Fatalf("FailStuck: %v", err)
	}

	got := mustGet(t, a, held.ID)
	if got.State != durable.StateFailed || got.LastError != stuckStep().Error() || got.Failures != 1 ||
		!noClaim(got.Claim) {
		t.Fatalf("operation after FailStuck = %+v, want failed with %q and no claim", got, stuckStep())
	}
}

func testFailStuckRefuses(t *testing.T, h Harness) {
	t.Helper()

	a := h.Open(t, 0)
	mustStart(t, a, "k", kindA)
	held := mustClaim(t, a, ownerA, liveLease, kindA)

	lost := held.Claim
	lost.Token--

	if err := a.FailStuck(t.Context(), lost, stuckStep()); !errors.Is(err, durable.ErrClaimLost) {
		t.Errorf("FailStuck with an old token = %v, want ErrClaimLost", err)
	}

	for name, stuck := range map[string]durable.StuckStepError{
		"no step":  {Step: "", Expiries: durable.StuckStepLimit},
		"no count": {Step: "one", Expiries: 0},
	} {
		if err := a.FailStuck(t.Context(), held.Claim, stuck); !errors.Is(err, durable.ErrInvalid) {
			t.Errorf("FailStuck with %s = %v, want ErrInvalid", name, err)
		}
	}

	if got := mustGet(t, a, held.ID); got.State != durable.StateRunning || !sameClaim(got.Claim, held.Claim) {
		t.Fatalf("operation after the refusals = %+v, want running with its claim", got)
	}
}

func testFailStuckCanceled(t *testing.T, h Harness) {
	t.Helper()

	a := h.Open(t, 0)
	mustStart(t, a, "k", kindA)
	held := mustClaim(t, a, ownerA, liveLease, kindA)

	if err := a.Cancel(t.Context(), held.ID); err != nil {
		t.Fatalf("Cancel: %v", err)
	}

	if err := a.FailStuck(t.Context(), held.Claim, stuckStep()); err != nil {
		t.Fatalf("FailStuck: %v", err)
	}

	if got := mustGet(t, a, held.ID); got.State != durable.StateCanceled || got.LastError != "" {
		t.Fatalf("operation after FailStuck during a cancel = %+v, want canceled with no error", got)
	}
}
