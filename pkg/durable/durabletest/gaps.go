package durabletest

import (
	"context"
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/durable"
)

// gapCases are the cases of an expiry in a database gap: the holder lived
// through the gap, so the expiry is no crash.
func gapCases() []struct {
	name string
	run  func(t *testing.T, h Harness)
} {
	return []struct {
		name string
		run  func(t *testing.T, h Harness)
	}{
		{"an expiry does not count when its holder beat after it", testGapDoesNotCount},
		{"an expiry counts when its holder beat only before it", testBeatBeforeExpiryCounts},
		{"an expiry counts when only another owner beat after it", testBeatOfAnotherOwnerCounts},
		{"a second check takes back an expiry whose holder beat after the takeover", testRecheckTakesBack},
		{"a second check keeps the expiry of a crash", testRecheckKeepsCrash},
		{"a second check keeps the expiry of a holder that beat only before it", testRecheckKeepsBeatBefore},
		{"a second check by a non-holder changes nothing", testRecheckNonHolder},
		{"a second check during a cancel answers the count", testRecheckCanceled},
	}
}

// beatAs writes the heartbeat of owner through the handle s.
func beatAs(t *testing.T, s durable.Store, owner string) {
	t.Helper()

	b, ok := s.(durable.HeartbeatStore)
	if !ok {
		t.Fatalf("store %T does not implement durable.HeartbeatStore", s)
	}

	mustBeat(t, b, owner)
}

// lastBeatOf reads the last heartbeat and the clock of the store of s.
func lastBeatOf(t *testing.T, s durable.Store) durable.Beat {
	t.Helper()

	b, ok := s.(durable.HeartbeatStore)
	if !ok {
		t.Fatalf("store %T does not implement durable.HeartbeatStore", s)
	}

	return mustLastBeat(t, b)
}

// waitClockPast waits until the clock of the store is after the expiry of c, and
// claims nothing.
func waitClockPast(t *testing.T, s durable.Store, c durable.Claim) {
	t.Helper()

	for deadline := time.Now().Add(expiryWait); time.Now().Before(deadline); {
		if lastBeatOf(t, s).Now.After(c.ExpiresAt) {
			return
		}

		pause(t, pollEvery)
	}

	t.Fatalf("the clock of the store did not pass %v within %v", c.ExpiresAt, expiryWait)
}

// checkExpiries fails when op, or its stored row, does not count want
// expiries.
func checkExpiries(t *testing.T, s durable.Store, op durable.Operation, want int) {
	t.Helper()

	if stored := mustGet(t, s, op.ID).Expiries; op.Expiries != want || stored != want {
		t.Fatalf("expiries = %d in the claim and %d in the store, want %d", op.Expiries, stored, want)
	}
}

func mustRecheck(t *testing.T, s durable.Store, c durable.Claim) int {
	t.Helper()

	n, err := s.RecheckExpiries(t.Context(), c)
	if err != nil {
		t.Fatalf("RecheckExpiries: %v", err)
	}

	return n.Expiries
}

func testGapDoesNotCount(t *testing.T, h Harness) {
	t.Helper()

	a, b := h.Open(t, 0), h.Open(t, 0)
	mustStart(t, a, "k", kindA)

	held := mustClaim(t, a, ownerA, shortLease, kindA)
	waitClockPast(t, a, held.Claim)
	beatAs(t, a, ownerA)

	taken := claimWhenExpired(t, b)
	checkExpiries(t, a, taken, 0)

	// The takeover itself does not change: a new token and one more attempt.
	if taken.Claim.Token <= held.Claim.Token || taken.Attempt != 2 {
		t.Fatalf("takeover = %+v, want a token above %d and attempt 2", taken, held.Claim.Token)
	}
}

func testBeatBeforeExpiryCounts(t *testing.T, h Harness) {
	t.Helper()

	a, b := h.Open(t, 0), h.Open(t, 0)
	checkExpiries(t, a, takeAfterBeatBefore(t, a, b), 1)
}

func testRecheckKeepsBeatBefore(t *testing.T, h Harness) {
	t.Helper()

	a, b := h.Open(t, 0), h.Open(t, 0)
	taken := takeAfterBeatBefore(t, a, b)

	if n := mustRecheck(t, b, taken.Claim); n != 1 {
		t.Fatalf("RecheckExpiries with only a beat from before the expiry = %d, want 1", n)
	}

	checkExpiries(t, a, taken, 1)
}

// takeAfterBeatBefore returns an operation that b took over from a holder on
// a whose only heartbeat came before the expiry of its claim.
func takeAfterBeatBefore(t *testing.T, a, b durable.Store) durable.Operation {
	t.Helper()

	mustStart(t, a, "k", kindA)

	// The lease is long enough that a slow store beats before the expiry.
	held := mustClaim(t, a, ownerA, liveLease, kindA)
	beatAs(t, a, ownerA)

	if beat := lastBeatOf(t, a); !beat.At.Before(held.Claim.ExpiresAt) {
		t.Fatalf("the store was too slow: the beat at %v is not before the expiry %v", beat.At, held.Claim.ExpiresAt)
	}

	return claimWhenExpired(t, b)
}

func testBeatOfAnotherOwnerCounts(t *testing.T, h Harness) {
	t.Helper()

	a, b := h.Open(t, 0), h.Open(t, 0)
	mustStart(t, a, "k", kindA)

	held := mustClaim(t, a, ownerA, shortLease, kindA)
	waitClockPast(t, a, held.Claim)
	beatAs(t, b, ownerB)

	taken := claimWhenExpired(t, b)
	checkExpiries(t, a, taken, 1)

	if n := mustRecheck(t, b, taken.Claim); n != 1 {
		t.Fatalf("RecheckExpiries with only a beat of another owner = %d, want 1", n)
	}
}

// testRecheckTakesBack proves that the store keeps each counted expiry: the
// first holder crashed, the second one beat only after the takeover.
func testRecheckTakesBack(t *testing.T, h Harness) {
	t.Helper()

	const crashed = "instance-crashed"

	a, b := h.Open(t, 0), h.Open(t, 0)
	mustStart(t, a, "k", kindA)

	first := mustClaim(t, a, ownerA, shortLease, kindA)
	waitClockPast(t, a, first.Claim)

	second := mustClaim(t, a, crashed, shortLease, kindA)
	waitClockPast(t, a, second.Claim)

	taken := claimWhenExpired(t, b)
	checkExpiries(t, a, taken, 2)

	beatAs(t, a, ownerA)

	// A second call finds the expiry gone and takes nothing more.
	for range 2 {
		if n := mustRecheck(t, b, taken.Claim); n != 1 {
			t.Fatalf("RecheckExpiries after a beat of the first holder = %d, want 1", n)
		}
	}

	if got := mustGet(t, a, taken.ID); got.Expiries != 1 || !sameClaim(got.Claim, taken.Claim) {
		t.Fatalf("operation after the second check = %+v, want 1 expiry and the claim %+v", got, taken.Claim)
	}
}

func testRecheckKeepsCrash(t *testing.T, h Harness) {
	t.Helper()

	a, b := h.Open(t, 0), h.Open(t, 0)
	mustStart(t, a, "k", kindA)
	mustClaim(t, a, ownerA, shortLease, kindA)

	taken := claimWhenExpired(t, b)

	if n := mustRecheck(t, b, taken.Claim); n != 1 {
		t.Fatalf("RecheckExpiries after a crash = %d, want 1", n)
	}

	checkExpiries(t, a, taken, 1)
}

func testRecheckNonHolder(t *testing.T, h Harness) {
	t.Helper()

	a, b := h.Open(t, 0), h.Open(t, 0)
	mustStart(t, a, "k", kindA)

	lost := mustClaim(t, a, ownerA, shortLease, kindA)
	taken := claimWhenExpired(t, b)

	beatAs(t, a, ownerA)

	unknown := taken.Claim
	unknown.Operation = "no-such-operation"

	for name, c := range map[string]durable.Claim{"a replaced claim": lost.Claim, "an unknown operation": unknown} {
		if _, err := a.RecheckExpiries(t.Context(), c); !errors.Is(err, durable.ErrClaimLost) {
			t.Fatalf("RecheckExpiries with %s: error = %v, want ErrClaimLost", name, err)
		}
	}

	checkExpiries(t, a, taken, 1)
}

func testRecheckCanceled(t *testing.T, h Harness) {
	t.Helper()

	a, b := h.Open(t, 0), h.Open(t, 0)
	mustStart(t, a, "k", kindA)
	mustClaim(t, a, ownerA, shortLease, kindA)

	taken := claimWhenExpired(t, b)
	beatAs(t, a, ownerA)

	if err := a.Cancel(t.Context(), taken.ID); err != nil {
		t.Fatalf("Cancel: %v", err)
	}

	if n := mustRecheck(t, b, taken.Claim); n != 0 {
		t.Fatalf("RecheckExpiries during a cancel = %d, want 0", n)
	}

	if got := mustGet(t, a, taken.ID); !got.CancelRequested || got.State != durable.StateRunning {
		t.Fatalf("operation after the second check = %+v, want running with its cancel", got)
	}
}

// RunExpiryInGap runs an operation through more expired claims than the
// expiry limit of a Runner allows. When each holder wrote a heartbeat after its
// claim expired, it lived through a gap, and the operation runs. When the
// holders crashed, the runner ends the operation failed.
func RunExpiryInGap(t *testing.T, newHarness Factory) {
	t.Helper()

	cases := []struct {
		name string
		gap  bool
		want durable.State
	}{
		{"holders that lived through a gap", true, durable.StateSucceeded},
		{"holders that crashed", false, durable.StateFailed},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			h := newHarness(t)
			a, b := h.Open(t, 0), h.Open(t, 0)
			op := mustStart(t, a, "k", kindA)

			after, want := func() {}, durable.DefaultExpiryLimit
			if tc.gap {
				after, want = func() { beatAs(t, a, ownerA) }, 0
			}

			if counted := expireClaimsPastLimit(t, a, after); counted != want {
				t.Fatalf("expiries that the last claim read = %d, want %d", counted, want)
			}

			if err := gapRunner(t, b).RunOnce(t.Context()); err != nil {
				t.Fatalf("RunOnce: %v", err)
			}

			got := mustGet(t, a, op.ID)
			if got.State != tc.want || (got.Expiries == 0) != tc.gap {
				t.Fatalf("operation = %+v, want %s and a count of expiries only after crashes", got, tc.want)
			}
		})
	}
}

// expireClaimsPastLimit lets one more claim expire than the expiry limit
// allows, and calls after when each claim expired. It returns the expiries that
// the last claim of them read.
func expireClaimsPastLimit(t *testing.T, s durable.Store, after func()) int {
	t.Helper()

	counted := 0

	for range durable.DefaultExpiryLimit + 1 {
		held := mustClaim(t, s, ownerA, shortLease, kindA)
		counted = held.Expiries

		waitClockPast(t, s, held.Claim)
		after()
	}

	return counted
}

// gapRunner returns a runner of kindA with one empty step and the default
// limits.
func gapRunner(t *testing.T, s durable.Store) *durable.Runner {
	t.Helper()

	return kindRunner(t, s, nil)
}

// kindRunner is gapRunner with the function that ends a stuck step.
func kindRunner(
	t *testing.T, s durable.Store,
	endStuck func(context.Context, durable.StepContext, error) error,
) *durable.Runner {
	t.Helper()

	none := durable.Backoff{Base: 0, Max: 0}

	r, err := durable.NewRunner(durable.RunnerConfig{
		Store: s, Owner: ownerB, Lease: 0, RenewEvery: 0, PollEvery: 0, MaxAttempts: 0, ExpiryLimit: 0,
		DeadlineReleaseLimit: 0, Backoff: none, ClaimBackoff: none, WriteTimeout: 0, Deferred: nil,
		StopOnRenewalError: false, Logger: nil, Rand: nil,
		Kinds: []durable.KindSpec{{Kind: kindA, Version: 1, MinVersion: 0, Steps: []durable.Step{{
			Name: "one",
			Run:  func(context.Context, durable.StepContext) ([]byte, error) { return nil, nil },
		}}, EndStuck: endStuck}},
	})
	if err != nil {
		t.Fatalf("NewRunner: %v", err)
	}

	return r
}
