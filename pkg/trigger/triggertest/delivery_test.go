package triggertest_test

import (
	"errors"
	"math"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/trigger"
	"opendustpan.org/opendustpan/pkg/trigger/triggertest"
)

func TestDeliveryClaims(t *testing.T) {
	t.Parallel()

	triggertest.RunDeliveryClaims(t, trigger.ID.ClaimDelivery)
}

// maxUnitID is the longest unit ID of a delivery, in bytes.
const maxUnitID = 100

func claimInput() trigger.DeliveryClaimRow {
	return trigger.DeliveryClaimRow{
		NamespaceID: "ns-one", TriggerID: "tr-canary", VersionID: ".Version-canary",
		SourceUnitID: "source-one", TargetUnitID: "target-one", RunAsID: "owner-one",
		Outcome: "pending", PublishedAtMS: 1000, NextAttemptMS: 1000, AttemptCount: 0, ClaimID: "",
	}
}

func TestDeliveryClaimInput(t *testing.T) {
	t.Parallel()

	const bad = "private/canary"
	for name, change := range map[string]func(*trigger.DeliveryClaimRow){
		"namespace":     func(r *trigger.DeliveryClaimRow) { r.NamespaceID = bad },
		"trigger":       func(r *trigger.DeliveryClaimRow) { r.TriggerID = bad },
		"version":       func(r *trigger.DeliveryClaimRow) { r.VersionID = bad },
		"empty version": func(r *trigger.DeliveryClaimRow) { r.VersionID = "" },
		"long version": func(r *trigger.DeliveryClaimRow) {
			r.VersionID = strings.Repeat("x", trigger.MaxVersionBytes+1)
		},
		"long source": func(r *trigger.DeliveryClaimRow) {
			r.SourceUnitID = strings.Repeat("x", maxUnitID+1)
		},
		"long target": func(r *trigger.DeliveryClaimRow) {
			r.TargetUnitID = strings.Repeat("x", maxUnitID+1)
		},
		"end of the last lease": func(r *trigger.DeliveryClaimRow) {
			r.NextAttemptMS = r.PublishedAtMS + (24*time.Hour + time.Minute).Milliseconds()
		},
		"source":             func(r *trigger.DeliveryClaimRow) { r.SourceUnitID = bad },
		"target":             func(r *trigger.DeliveryClaimRow) { r.TargetUnitID = bad },
		"principal":          func(r *trigger.DeliveryClaimRow) { r.RunAsID = bad },
		"publication":        func(r *trigger.DeliveryClaimRow) { r.PublishedAtMS = 0 },
		"before publication": func(r *trigger.DeliveryClaimRow) { r.NextAttemptMS-- },
		"late":               func(r *trigger.DeliveryClaimRow) { r.NextAttemptMS = math.MaxInt64 },
		"negative":           func(r *trigger.DeliveryClaimRow) { r.AttemptCount = -1 },
		"overflow":           func(r *trigger.DeliveryClaimRow) { r.AttemptCount = math.MaxInt64 },
		"unearned claim":     func(r *trigger.DeliveryClaimRow) { r.ClaimID = "previous" },
		"bad previous ID": func(r *trigger.DeliveryClaimRow) {
			r.ClaimID = bad
			r.AttemptCount = 1
		},
		"clock overflow": func(r *trigger.DeliveryClaimRow) {
			r.PublishedAtMS = math.MaxInt64
			r.NextAttemptMS = r.PublishedAtMS
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			row := claimInput()
			change(&row)
			rejectInput(t, row, "fresh")
		})
	}
}

func rejectInput(t *testing.T, row trigger.DeliveryClaimRow, id string) {
	t.Helper()

	got, err := row.TriggerID.ClaimDelivery(row.NamespaceID, row, id, row.NextAttemptMS)
	if got != (trigger.ClaimedDelivery{}) || !exactRefusal(err, trigger.ErrInvalid) {
		t.Fatal("want no claim and only ErrInvalid")
	}
}

func TestDeliveryClaimID(t *testing.T) {
	t.Parallel()

	row := claimInput()
	row.AttemptCount = 1
	row.ClaimID = "previous"

	for _, id := range []string{"", "private/canary", row.ClaimID, strings.Repeat("x", trigger.MaxIDBytes+1)} {
		rejectInput(t, row, id)
	}

	row.RunAsID = ""
	row.VersionID = strings.Repeat(".", trigger.MaxVersionBytes)
	row.SourceUnitID, row.TargetUnitID = strings.Repeat("s", maxUnitID), strings.Repeat("t", maxUnitID)
	got, err := row.TriggerID.ClaimDelivery(row.NamespaceID, row, "fresh", row.NextAttemptMS)
	if err != nil || got.Row().RunAsID != "" || got.Row().VersionID != row.VersionID {
		t.Fatal("claim must preserve an empty binding and a valid opaque version")
	}
}

func TestDeliveryClaimChanges(t *testing.T) {
	t.Parallel()

	row := claimInput()
	now := row.NextAttemptMS
	d, err := row.TriggerID.ClaimDelivery(row.NamespaceID, row, "fresh", now)
	if err != nil {
		t.Fatal(err)
	}

	for name, change := range map[string]func(*trigger.DeliveryClaimRow){
		"namespace":   func(r *trigger.DeliveryClaimRow) { r.NamespaceID = "ns-other" },
		"trigger":     func(r *trigger.DeliveryClaimRow) { r.TriggerID = "tr-other" },
		"version":     func(r *trigger.DeliveryClaimRow) { r.VersionID = "Version-other" },
		"source":      func(r *trigger.DeliveryClaimRow) { r.SourceUnitID = "source-other" },
		"target":      func(r *trigger.DeliveryClaimRow) { r.TargetUnitID = "target-other" },
		"principal":   func(r *trigger.DeliveryClaimRow) { r.RunAsID = "owner-other" },
		"outcome":     func(r *trigger.DeliveryClaimRow) { r.Outcome = "started" },
		"publication": func(r *trigger.DeliveryClaimRow) { r.PublishedAtMS-- },
		"due":         func(r *trigger.DeliveryClaimRow) { r.NextAttemptMS++ },
		"attempt":     func(r *trigger.DeliveryClaimRow) { r.AttemptCount++ },
		"claim":       func(r *trigger.DeliveryClaimRow) { r.ClaimID = "other" },
		"released":    func(r *trigger.DeliveryClaimRow) { r.ClaimID = "" },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			current := d.Row()
			change(&current)
			assertLost(t, d, row.NamespaceID, current, now)
		})
	}
}

func assertLost(t *testing.T, d trigger.ClaimedDelivery, ns namespace.ID, row trigger.DeliveryClaimRow, now int64) {
	t.Helper()

	next, err := d.RetryAtMS(ns, row, now)
	check := d.Check(ns, row, now)
	if next != 0 || !exactRefusal(err, trigger.ErrDeliveryLost) || !exactRefusal(check, trigger.ErrDeliveryLost) {
		t.Fatal("want no retry and only ErrDeliveryLost")
	}
}

func TestDeliveryClaimNamespace(t *testing.T) {
	t.Parallel()

	var emptyRow trigger.DeliveryClaimRow

	assertLost(t, trigger.ClaimedDelivery{}, "", emptyRow, 0)

	for _, ns := range []namespace.ID{"ns-one", "ns-other"} {
		row := claimInput()
		if row.NamespaceID == ns {
			row.NamespaceID = "ns-other"
		}

		now := row.NextAttemptMS
		got, err := row.TriggerID.ClaimDelivery(ns, row, "fresh", now)
		if got != (trigger.ClaimedDelivery{}) || !exactRefusal(err, trigger.ErrNotFound) {
			t.Fatal("foreign row must be indistinguishable from an absent row")
		}

		d, claimErr := row.TriggerID.ClaimDelivery(row.NamespaceID, row, "fresh", now)
		if claimErr != nil {
			t.Fatal(claimErr)
		}

		assertLost(t, d, ns, d.Row(), now)
	}
}

func TestDeliveryClaimTrigger(t *testing.T) {
	t.Parallel()

	for _, selected := range []trigger.ID{"tr-canary", "tr-other"} {
		row := claimInput()
		if row.TriggerID == selected {
			row.TriggerID = "tr-other"
		}

		got, err := selected.ClaimDelivery(row.NamespaceID, row, "fresh", row.NextAttemptMS)
		if got != (trigger.ClaimedDelivery{}) || !exactRefusal(err, trigger.ErrNotFound) {
			t.Fatal("wrong trigger must be indistinguishable from an absent row")
		}
	}
}

func exactRefusal(got, want error) bool {
	return got != nil && want != nil && errors.Is(got, want) && got.Error() == want.Error()
}
