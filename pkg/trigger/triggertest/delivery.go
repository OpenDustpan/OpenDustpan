package triggertest

import (
	"errors"
	"strconv"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/trigger"
)

type deliveryClaim func(
	trigger.ID, namespace.ID, trigger.DeliveryClaimRow, string, int64,
) (trigger.ClaimedDelivery, error)

// RunDeliveryClaims checks single-row transitions. Each call to claim starts
// with the supplied row. The cases can run in parallel.
// Supply the selected trigger and namespace, the row, a fresh ID and store time.
// A refusal must be the plain sentinel, with no added text, because the text of
// a damaged row can hold a private value.
func RunDeliveryClaims(t *testing.T,
	claim func(trigger.ID, namespace.ID, trigger.DeliveryClaimRow, string, int64) (trigger.ClaimedDelivery, error),
) {
	t.Helper()

	t.Run("waits", func(t *testing.T) {
		t.Parallel()
		checkWaits(t, claim)
	})
	t.Run("stopped worker", func(t *testing.T) {
		t.Parallel()
		checkStoppedWorker(t, claim)
	})
	t.Run("expiry", func(t *testing.T) {
		t.Parallel()
		checkExpiry(t, claim)
	})
	t.Run("pending only", func(t *testing.T) {
		t.Parallel()

		for _, outcome := range []string{"started", "refused", "canceled", "superseded", "expired"} {
			row := dueDelivery()
			row.Outcome = outcome
			refuseClaim(t, claim, row, row.PublishedAtMS, trigger.ErrNotFound)
		}
	})
	t.Run("foreign row", func(t *testing.T) {
		t.Parallel()
		checkForeignRow(t, claim)
	})
	t.Run("damaged row", func(t *testing.T) {
		t.Parallel()
		checkDamagedRow(t, claim)
	})
}

// checkForeignRow requires that a claim uses the selected namespace and
// trigger, and not the values of the row.
func checkForeignRow(t *testing.T, claim deliveryClaim) {
	t.Helper()

	row := dueDelivery()
	got, err := claim(row.TriggerID, "ns-other", row, newClaimID, row.PublishedAtMS)
	if got != (trigger.ClaimedDelivery{}) || !exactRefusal(err, trigger.ErrNotFound) {
		t.Error("a row of another namespace must look absent")
	}

	got, err = claim("trigger-other", deliveryNS, row, newClaimID, row.PublishedAtMS)
	if got != (trigger.ClaimedDelivery{}) || !exactRefusal(err, trigger.ErrNotFound) {
		t.Error("a row of another trigger must look absent")
	}
}

// checkDamagedRow requires that a claim refuses a damaged row and does not
// repair it.
func checkDamagedRow(t *testing.T, claim deliveryClaim) {
	t.Helper()

	const bad = "private/canary"

	for _, change := range []func(*trigger.DeliveryClaimRow){
		func(r *trigger.DeliveryClaimRow) { r.RunAsID = bad },
		func(r *trigger.DeliveryClaimRow) { r.VersionID = bad },
		func(r *trigger.DeliveryClaimRow) { r.SourceUnitID = bad },
		func(r *trigger.DeliveryClaimRow) { r.TargetUnitID = bad },
		func(r *trigger.DeliveryClaimRow) { r.AttemptCount = -1 },
		func(r *trigger.DeliveryClaimRow) { r.NextAttemptMS = r.PublishedAtMS - 1 },
	} {
		row := dueDelivery()
		change(&row)
		refuseClaim(t, claim, row, row.PublishedAtMS, trigger.ErrInvalid)
	}
}

const (
	deliveryNS namespace.ID = "ns-canary"
	newClaimID              = "claim-next"
	minuteMS                = int64(time.Minute / time.Millisecond)
	dayMS                   = int64(24 * time.Hour / time.Millisecond)
)

func dueDelivery() trigger.DeliveryClaimRow {
	const published = 1_700_000_000_123

	return trigger.DeliveryClaimRow{
		NamespaceID: deliveryNS, TriggerID: "trigger-canary", VersionID: ".Version_A-1",
		SourceUnitID: "source-canary", TargetUnitID: "target-canary", RunAsID: "actor-canary",
		Outcome: "pending", PublishedAtMS: published, NextAttemptMS: published, AttemptCount: 0, ClaimID: "",
	}
}

func (claim deliveryClaim) takeDelivery(t *testing.T, row trigger.DeliveryClaimRow, id string,
	now, next int64,
) trigger.ClaimedDelivery {
	t.Helper()

	got, err := claim(row.TriggerID, deliveryNS, row, id, now)
	row.AttemptCount++
	row.ClaimID = id
	row.NextAttemptMS = next

	if err != nil || got.Row() != row {
		t.Fatal("claim failed or changed the wrong columns")
	}

	return got
}

func refuseClaim(t *testing.T, claim deliveryClaim, row trigger.DeliveryClaimRow, now int64, want error) {
	t.Helper()

	got, err := claim(row.TriggerID, deliveryNS, row, newClaimID, now)
	if got != (trigger.ClaimedDelivery{}) || !exactRefusal(err, want) {
		t.Fatalf("want zero claim and only %v", want)
	}
}

func checkWaits(t *testing.T, claim deliveryClaim) {
	t.Helper()

	const (
		failureOffset = 30 * time.Second
		second        = 5
		third         = 15
		hour          = 60
	)
	row := dueDelivery()

	for i, minutes := range []int64{1, second, third, hour, hour, hour} {
		now := row.NextAttemptMS
		delay := minutes * minuteMS
		d := claim.takeDelivery(t, row, strconv.Itoa(i), now, now+minuteMS+delay)
		row = d.Row()
		failed := now + failureOffset.Milliseconds()

		next, err := d.RetryAtMS(deliveryNS, row, failed)
		if err != nil || next != failed+delay {
			t.Fatalf("wrong wait after attempt %d", i+1)
		}

		row.NextAttemptMS = next
		row.ClaimID = ""
		refuseClaim(t, claim, row, next-1, trigger.ErrNotFound)
	}
}

func checkStoppedWorker(t *testing.T, claim deliveryClaim) {
	t.Helper()

	row := dueDelivery()
	now := row.PublishedAtMS
	d := claim.takeDelivery(t, row, "first", now, now+minuteMS+minuteMS)
	current := d.Row()

	if d.Check(deliveryNS, current, now) != nil || d.Check(deliveryNS, current, now+minuteMS-1) != nil {
		t.Fatal("claim should be live")
	}

	checkLoss(t, d, current, now-1, trigger.ErrDeliveryLost)
	checkLoss(t, d, current, now+minuteMS, trigger.ErrDeliveryLost)
	due := current.NextAttemptMS
	refuseClaim(t, claim, current, due-1, trigger.ErrNotFound)

	const secondDelay = 5 * minuteMS
	replacement := claim.takeDelivery(t, current, newClaimID, due, due+minuteMS+secondDelay)
	checkLoss(t, d, replacement.Row(), due, trigger.ErrDeliveryLost)

	current.ClaimID = newClaimID
	checkLoss(t, d, current, now, trigger.ErrDeliveryLost)
}

func checkLoss(t *testing.T, d trigger.ClaimedDelivery, row trigger.DeliveryClaimRow, now int64, want error) {
	t.Helper()

	err := d.Check(deliveryNS, row, now)
	next, retryErr := d.RetryAtMS(deliveryNS, row, now)
	if !exactRefusal(err, want) ||
		next != 0 || !exactRefusal(retryErr, want) {
		t.Fatalf("want no retry and only %v", want)
	}
}

func checkExpiry(t *testing.T, claim deliveryClaim) {
	t.Helper()

	row := dueDelivery()
	end := row.PublishedAtMS + dayMS
	refuseClaim(t, claim, row, end, trigger.ErrDeliveryExpired)
	refuseClaim(t, claim, row, end+1, trigger.ErrDeliveryExpired)

	d := claim.takeDelivery(t, row, "capped", end-minuteMS-1, end)
	next, err := d.RetryAtMS(deliveryNS, d.Row(), end-minuteMS+1)
	if err != nil || next != end {
		t.Fatal("wait must end at publication plus one day")
	}

	leaseEnd := end - 1 + minuteMS
	last := claim.takeDelivery(t, row, "last", end-1, leaseEnd)
	checkLoss(t, last, last.Row(), end, trigger.ErrDeliveryExpired)
	checkLoss(t, last, last.Row(), leaseEnd, trigger.ErrDeliveryLost)
	refuseClaim(t, claim, last.Row(), leaseEnd-1, trigger.ErrNotFound)
	refuseClaim(t, claim, last.Row(), leaseEnd, trigger.ErrDeliveryExpired)
}

func exactRefusal(got, want error) bool {
	return got != nil && want != nil && errors.Is(got, want) && got.Error() == want.Error()
}
