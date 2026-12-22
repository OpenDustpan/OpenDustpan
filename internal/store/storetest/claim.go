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
		got.Outcome != audit.OutcomeSuccess {
		t.Fatal("retry did not audit the claim of the stored unit")
	}
}
