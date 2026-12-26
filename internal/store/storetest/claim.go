package storetest

import (
	"errors"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/trigger"
)

// ClaimFixture controls the audit fault on the hourly schedule s1 for unit b.
type ClaimFixture struct {
	Slot    time.Time
	Entries func() []audit.Entry
	Disarm  func() error
}

// CheckClaimRollback retries the same claim after a database trigger refuses
// the audit insert. Only an insert that sees the moved slot raises the marker.
func CheckClaimRollback(t *testing.T, store trigger.Store, fence namespace.Fence, entry audit.Entry,
	fixture ClaimFixture,
) {
	t.Helper()

	ctx := t.Context()
	slot := fixture.Slot
	claim := trigger.Claim{Namespace: fence.Namespace, Trigger: "s1", Slot: slot}
	entry.Action = "trigger:claim"
	entry.ObjectID = "wrong-unit"
	before := len(fixture.Entries())

	check := func(want time.Time, count int) []audit.Entry {
		t.Helper()

		got, err := store.NextSlot(ctx, claim.Namespace, claim.Trigger)
		if err != nil || !got.Equal(want) {
			t.Fatalf("next slot = %v, %v, want %v", got, err, want)
		}

		entries := fixture.Entries()
		if n := len(entries) - before; n != count {
			t.Fatalf("appended %d audit entries, want %d", n, count)
		}
		return entries
	}

	check(slot, 0)
	err := store.ClaimDue(ctx, claim, fence, entry)
	if err == nil || !strings.Contains(err.Error(), "audit refused after slot move") {
		t.Fatalf("claim = %v, want the audit failure after the move", err)
	}
	check(slot, 0)

	if dropErr := fixture.Disarm(); dropErr != nil {
		t.Fatal(dropErr)
	}
	if retryErr := store.ClaimDue(ctx, claim, fence, entry); retryErr != nil {
		t.Fatalf("retry: %v", retryErr)
	}
	entries := check(slot.Add(time.Hour), 1)
	checkClaimEntry(t, entries[before], entry)

	if repeatErr := store.ClaimDue(ctx, claim, fence, entry); !errors.Is(repeatErr, trigger.ErrNotDue) {
		t.Fatalf("repeat = %v, want ErrNotDue", repeatErr)
	}
	check(slot.Add(time.Hour), 1)
}

func checkClaimEntry(t *testing.T, got, want audit.Entry) {
	t.Helper()
	if got.Namespace != want.Namespace || got.Action != want.Action || got.ObjectID != "b" ||
		got.Subject != want.Subject || got.Reason != want.Reason || got.Outcome != audit.OutcomeSuccess {
		t.Fatal("did not audit the claim of the stored unit")
	}
}

// StoredSlotFixture controls the cursor of the hourly schedule s1 for unit b.
type StoredSlotFixture struct {
	SetSlot func(time.Time)
	Entries func() []audit.Entry
}

// CheckClaimStoredSlot claims 02:00 UTC on the first day of the epoch. Only
// the stored time changes between the refusal and the valid catch-up claim.
func CheckClaimStoredSlot(t *testing.T, store trigger.Store, fence namespace.Fence, entry audit.Entry,
	fixture StoredSlotFixture,
) {
	t.Helper()

	ctx := t.Context()
	first := time.UnixMilli(time.Hour.Milliseconds()).UTC()
	between := first.Add(time.Minute)
	claim := trigger.Claim{Namespace: fence.Namespace, Trigger: "s1", Slot: first.Add(time.Hour)}
	entry.Action = "trigger:claim"
	entry.ObjectID = "wrong-unit"
	before := len(fixture.Entries())

	fixture.SetSlot(between)
	err := store.ClaimDue(ctx, claim, fence, entry)
	if !errors.Is(err, trigger.ErrInvalid) {
		t.Fatalf("claim with a stored time between slots = %v, want ErrInvalid", err)
	}
	if got, readErr := store.NextSlot(ctx, claim.Namespace, claim.Trigger); readErr != nil || !got.Equal(between) {
		t.Fatalf("next slot = %v, %v, want unchanged %v", got, readErr, between)
	}
	if n := len(fixture.Entries()) - before; n != 0 {
		t.Fatalf("refusal appended %d entries, want none", n)
	}

	fixture.SetSlot(first)
	if claimErr := store.ClaimDue(ctx, claim, fence, entry); claimErr != nil {
		t.Fatalf("catch-up claim: %v", claimErr)
	}
	want := claim.Slot.Add(time.Hour)
	if got, readErr := store.NextSlot(ctx, claim.Namespace, claim.Trigger); readErr != nil || !got.Equal(want) {
		t.Fatalf("next slot = %v, %v, want %v", got, readErr, want)
	}
	log := fixture.Entries()
	if n := len(log) - before; n != 1 {
		t.Fatalf("catch-up claim appended %d entries, want one", n)
	}
	checkClaimEntry(t, log[before], entry)
}
