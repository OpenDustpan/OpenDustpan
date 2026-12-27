package durabletest

import (
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/durable"
)

// avoidCases returns the cases of an operation that goes to another owner
// first.
func avoidCases() []struct {
	name string
	run  func(t *testing.T, h Harness)
} {
	return []struct {
		name string
		run  func(t *testing.T, h Harness)
	}{
		{"a release that avoids owners validates them", testAvoidValidates},
		{"an avoided owner does not get the operation, and another owner does", testAvoidOwners},
		{"an avoided owner gets the operation again after the time", testAvoidEnds},
		{"another end of a claim keeps the avoided owners", testAvoidKept},
		{"a release that avoids no owner clears the avoided owners", testAvoidCleared},
		{"a takeover of an expired claim avoids the owners too", testAvoidTakeover},
		{"a release that avoids owners ends a canceled operation", testAvoidCanceled},
	}
}

// avoiding returns the avoidance of owners for d.
func avoiding(d time.Duration, owners ...string) durable.Avoidance {
	return durable.Avoidance{Owners: owners, For: d}
}

// claimable returns the count of the operations that owner can claim, and
// fails the test when it cannot read it.
func claimable(t *testing.T, s durable.Store, owner string) int64 {
	t.Helper()

	n, err := s.CountClaimable(t.Context(), claimReq(owner, longLease, kindA), 10)
	if err != nil {
		t.Fatalf("CountClaimable of %s: %v", owner, err)
	}

	return n
}

// wantAvoided fails the test when owner can claim an operation.
func wantAvoided(t *testing.T, s durable.Store, owner string) {
	t.Helper()

	if n := claimable(t, s, owner); n != 0 {
		t.Fatalf("CountClaimable of the avoided owner %s = %d, want 0", owner, n)
	}

	if _, err := s.Claim(t.Context(), claimReq(owner, longLease, kindA)); !errors.Is(err, durable.ErrNoWork) {
		t.Fatalf("Claim of the avoided owner %s: error = %v, want ErrNoWork", owner, err)
	}
}

func testAvoidValidates(t *testing.T, h Harness) {
	t.Helper()

	s := h.Open(t, 0)
	mustStart(t, s, "k", kindA)
	held := mustClaim(t, s, ownerA, longLease, kindA)

	for name, a := range map[string]durable.Avoidance{
		"no owner":        avoiding(longLease),
		"an empty owner":  avoiding(longLease, ownerA, ""),
		"too many owners": avoiding(longLease, strings.Split(strings.Repeat("x,", durable.MaxAvoidedOwners)+"x", ",")...),
		"no time":         avoiding(0, ownerA),
		"a negative time": avoiding(-longLease, ownerA),
		"too much time":   avoiding(durable.MaxAvoidTime+time.Millisecond, ownerA),
	} {
		if err := s.ReleaseAvoiding(t.Context(), held.Claim, a); !errors.Is(err, durable.ErrInvalid) {
			t.Errorf("ReleaseAvoiding with %s: error = %v, want ErrInvalid", name, err)
		}
	}

	if got := mustGet(t, s, held.ID); got.State != durable.StateRunning || got.Claim != held.Claim {
		t.Fatalf("operation after the refused releases = %+v, want the claim %+v", got, held.Claim)
	}

	stale := held.Claim
	stale.Token++

	err := s.ReleaseAvoiding(t.Context(), stale, avoiding(longLease, ownerA))
	if !errors.Is(err, durable.ErrClaimLost) {
		t.Fatalf("ReleaseAvoiding with another token: error = %v, want ErrClaimLost", err)
	}
}

func testAvoidOwners(t *testing.T, h Harness) {
	t.Helper()

	// The name of an owner is data: a quote in it matches only itself.
	const quoted = `owner"],["` + ownerB

	s := h.Open(t, 0)
	mustStart(t, s, "k", kindA)
	held := mustClaim(t, s, ownerA, longLease, kindA)

	if err := s.ReleaseAvoiding(t.Context(), held.Claim, avoiding(longLease, ownerA, quoted)); err != nil {
		t.Fatalf("ReleaseAvoiding: %v", err)
	}

	got := mustGet(t, s, held.ID)
	if got.State != durable.StatePending || !noClaim(got.Claim) || got.Failures != 0 {
		t.Fatalf("operation after the release = %+v, want pending with no claim and no failure", got)
	}

	wantAvoided(t, s, ownerA)
	wantAvoided(t, s, quoted)

	if n := claimable(t, s, strings.ToUpper(ownerA)); n != 1 {
		t.Fatalf("CountClaimable of an owner in another letter case = %d, want 1", n)
	}

	if n := claimable(t, s, ownerB); n != 1 {
		t.Fatalf("CountClaimable of the other owner = %d, want 1", n)
	}

	if again := mustClaim(t, s, ownerB, longLease, kindA); again.ID != held.ID || again.Attempt != 2 {
		t.Fatalf("claim of the other owner = %+v, want attempt 2 of %s", again, held.ID)
	}
}

func testAvoidEnds(t *testing.T, h Harness) {
	t.Helper()

	s := h.Open(t, 0)
	mustStart(t, s, "k", kindA)
	held := mustClaim(t, s, ownerA, longLease, kindA)

	if err := s.ReleaseAvoiding(t.Context(), held.Claim, avoiding(shortLease, ownerA)); err != nil {
		t.Fatalf("ReleaseAvoiding: %v", err)
	}

	pause(t, shortLease+4*pollEvery)

	if again := mustClaim(t, s, ownerA, longLease, kindA); again.ID != held.ID {
		t.Fatalf("claim after the time = %+v, want the operation %s", again, held.ID)
	}
}

func testAvoidKept(t *testing.T, h Harness) {
	t.Helper()

	for i, end := range []struct {
		name string
		run  func(s durable.Store, c durable.Claim) error
	}{
		{"Release", func(s durable.Store, c durable.Claim) error { return s.Release(t.Context(), c) }},
		{"GiveBack", func(s durable.Store, c durable.Claim) error { return s.GiveBack(t.Context(), c) }},
		{"ReleaseAtDeadline", func(s durable.Store, c durable.Claim) error {
			return s.ReleaseAtDeadline(t.Context(), c)
		}},
		{"Fail", func(s durable.Store, c durable.Claim) error {
			return s.Fail(t.Context(), c, durable.Failure{Message: "again", Final: false, RetryAfter: 0})
		}},
	} {
		s := h.Open(t, 0)
		mustStart(t, s, "k"+strconv.Itoa(i), kindA)
		first := mustClaim(t, s, ownerA, longLease, kindA)

		if err := s.ReleaseAvoiding(t.Context(), first.Claim, avoiding(longLease, ownerA)); err != nil {
			t.Fatalf("ReleaseAvoiding: %v", err)
		}

		second := mustClaim(t, s, ownerB, longLease, kindA)
		if err := end.run(s, second.Claim); err != nil {
			t.Fatalf("%s of the other owner: %v", end.name, err)
		}

		wantAvoided(t, s, ownerA)

		if third := mustClaim(t, s, ownerB, longLease, kindA); third.ID != first.ID {
			t.Fatalf("claim after %s = %+v, want the operation %s", end.name, third, first.ID)
		}
	}
}

func testAvoidCleared(t *testing.T, h Harness) {
	t.Helper()

	s := h.Open(t, 0)
	mustStart(t, s, "k", kindA)
	first := mustClaim(t, s, ownerA, longLease, kindA)

	if err := s.ReleaseAvoiding(t.Context(), first.Claim, avoiding(longLease, ownerA)); err != nil {
		t.Fatalf("ReleaseAvoiding: %v", err)
	}

	second := mustClaim(t, s, ownerB, longLease, kindA)
	if err := s.ReleaseAvoiding(t.Context(), second.Claim, avoiding(0)); err != nil {
		t.Fatalf("ReleaseAvoiding with no owner: %v", err)
	}

	if again := mustClaim(t, s, ownerA, longLease, kindA); again.ID != first.ID {
		t.Fatalf("claim after a release that avoids no owner = %+v, want the operation %s", again, first.ID)
	}
}

func testAvoidTakeover(t *testing.T, h Harness) {
	t.Helper()

	s := h.Open(t, 0)
	mustStart(t, s, "k", kindA)
	first := mustClaim(t, s, ownerA, longLease, kindA)

	if err := s.ReleaseAvoiding(t.Context(), first.Claim, avoiding(longLease, ownerA)); err != nil {
		t.Fatalf("ReleaseAvoiding: %v", err)
	}

	mustClaim(t, s, ownerB, shortLease, kindA)
	pause(t, shortLease+4*pollEvery)
	wantAvoided(t, s, ownerA)

	if again := mustClaim(t, s, ownerB, longLease, kindA); again.Expiries != 1 {
		t.Fatalf("takeover of the other owner = %+v, want 1 expiry", again)
	}
}

func testAvoidCanceled(t *testing.T, h Harness) {
	t.Helper()

	s := h.Open(t, 0)
	mustStart(t, s, "k", kindA)
	held := mustClaim(t, s, ownerA, longLease, kindA)

	if err := s.Cancel(t.Context(), held.ID); err != nil {
		t.Fatalf("Cancel: %v", err)
	}

	if err := s.ReleaseAvoiding(t.Context(), held.Claim, avoiding(longLease, ownerA)); err != nil {
		t.Fatalf("ReleaseAvoiding of a canceled operation: %v", err)
	}

	if got := mustGet(t, s, held.ID); got.State != durable.StateCanceled || !noClaim(got.Claim) {
		t.Fatalf("operation after the release = %+v, want canceled with no claim", got)
	}
}
