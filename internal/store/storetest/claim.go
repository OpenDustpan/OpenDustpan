package storetest

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/trigger"
	"opendustpan.org/opendustpan/pkg/trigger/triggertest"
)

const claimAction = "trigger:claim"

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
	claim := trigger.Claim{Namespace: fence.Namespace, Trigger: "s1", RunAsID: "", Slot: slot}
	entry.Action = claimAction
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
	checkClaimEntry(t, entries[before], entry, slot, "0")

	if repeatErr := store.ClaimDue(ctx, claim, fence, entry); !errors.Is(repeatErr, trigger.ErrNotDue) {
		t.Fatalf("repeat = %v, want ErrNotDue", repeatErr)
	}
	check(slot.Add(time.Hour), 1)
}

func checkClaimEntry(t *testing.T, got, want audit.Entry, slot time.Time, skipped string) {
	t.Helper()

	if got.Namespace != want.Namespace || got.Action != claimAction || got.ObjectID != "b" ||
		got.Object != "opentofu:acme/b" || got.Outcome != audit.OutcomeSuccess || got.Kind != audit.KindChange {
		t.Fatal("wrong claim action, target or outcome")
	}

	checkClaimMetadata(t, got, want)

	changes := []audit.Change{
		{Key: "skipped-periods", Old: nil, New: skipped, Layer: "", TakesEffect: ""},
		{Key: "slot", Old: nil, New: slot.UTC().Format(time.RFC3339), Layer: "", TakesEffect: ""},
		{Key: triggerName, Old: nil, New: "s1", Layer: "", TakesEffect: ""},
	}
	if !slices.Equal(got.Changes, changes) {
		t.Errorf("claim changes = %v, want %v", got.Changes, changes)
	}
}

func checkClaimMetadata(t *testing.T, got, want audit.Entry) {
	t.Helper()

	if got.Subject != want.Subject || !got.At.Equal(want.At) || got.Reason != "" ||
		got.Version != "" || got.ValuePath != "" || got.ValueCount != nil {
		t.Fatal("wrong claim actor, time or metadata")
	}
}

// CheckClaimCounts claims a fixed historical slot, even though later slots
// are due. Only the stored cursor and the selected slot delimit the count.
func CheckClaimCounts(t *testing.T, factory triggertest.Factory, tr trigger.Trigger, entry audit.Entry) {
	t.Helper()

	for _, frequency := range []trigger.Frequency{
		{Preset: "", Cron: "0 * * * *"},
		{Preset: "", Cron: "17 13 29 2 *"},
		{Preset: "hourly", Cron: ""},
		{Preset: "every-6-hours", Cron: ""},
		{Preset: "daily", Cron: ""},
		{Preset: "weekly", Cron: ""},
	} {
		t.Run(string(frequency.Preset)+frequency.Cron, func(t *testing.T) {
			t.Parallel()

			row := tr
			row.Frequency = frequency
			checkCatchUp(t, factory(t, triggertest.NewRecorder()), row, entry)
		})
	}
}

func checkCatchUp(t *testing.T, h triggertest.Harness, tr trigger.Trigger, entry audit.Entry) {
	t.Helper()

	ctx := t.Context()
	fence := h.Namespace(t, "acme")
	if err := h.Store.Put(ctx, tr, fence, entry); err != nil {
		t.Fatal(err)
	}

	next := func(after time.Time) time.Time {
		t.Helper()

		slot, err := trigger.NextSlot(tr, after)
		if err != nil {
			t.Fatal(err)
		}

		return slot
	}

	first := next(time.Unix(0, 0))
	h.SetNextSlot(t, fence.Namespace, tr.ID, first)
	slot := first
	for range 5 {
		slot = next(slot)
	}

	before := h.Audited(t, "acme")
	claim := trigger.Claim{
		Namespace: fence.Namespace, Trigger: tr.ID, RunAsID: tr.RunAsID,
		Slot: slot.In(time.FixedZone("west", -3600)),
	}
	entry.Object, entry.ObjectID = "opentofu:acme/foreign", "foreign"
	entry.Outcome, entry.Kind = audit.OutcomeDenied, audit.KindAccess
	entry.Version, entry.ValuePath, entry.ValueCount = "false-version", "wrong", new(int64(1))
	entry.Reason = "spoof"
	entry.Changes = []audit.Change{
		{Key: triggerName, Old: nil, New: "foreign", Layer: "", TakesEffect: ""},
		{Key: "slot", Old: nil, New: "wrong", Layer: "", TakesEffect: ""},
		{Key: "skipped-periods", Old: nil, New: "99", Layer: "", TakesEffect: ""},
	}

	if err := h.Store.ClaimDue(ctx, claim, fence, entry); err != nil {
		t.Fatal(err)
	}

	checkClaimEntry(t, h.LastAudit(t, "acme"), entry, slot, "5")
	if err := h.Store.ClaimDue(ctx, claim, fence, entry); !errors.Is(err, trigger.ErrNotDue) {
		t.Fatalf("repeat: got %v, want ErrNotDue", err)
	}

	got, err := h.Store.NextSlot(ctx, fence.Namespace, tr.ID)
	if err != nil || !got.Equal(next(slot)) || h.Audited(t, "acme") != before+1 {
		t.Fatalf("wrong cursor or audit count after retry: %v, %v", got, err)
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
	claim := trigger.Claim{Namespace: fence.Namespace, Trigger: "s1", RunAsID: "", Slot: first.Add(time.Hour)}
	entry.Action = claimAction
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
	checkClaimEntry(t, log[before], entry, claim.Slot, "1")
}
