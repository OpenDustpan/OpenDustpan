package storetest

import (
	"errors"
	"testing"

	"opendustpan.org/opendustpan/internal/store/triggerstore"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/trigger"
)

// CheckDeliveryStoreWait checks the fenced write with a private receipt.
// The fixture supplies the committed claim until the worker can take it.
func (f DeliveryDue) CheckDeliveryStoreWait(
	t *testing.T,
	store triggerstore.DeliveryStore,
	issue func(trigger.ClaimedDelivery) any,
	now int64,
) {
	t.Helper()
	f.Seed(`INSERT INTO namespaces(name,id,primary_installation,failover_version,created_at_ms)
 VALUES ('team','ns-receipt','eu-west',1,1)`)
	d := liveDeliveryClaim(t, now)
	try := triggerstore.DeliveryTry{Claim: d, Proof: issue(d)}
	reason := triggerstore.WaitReason{Code: waitUnavailable, LimitName: "", LimitValue: 0}
	fence := DeliveryFence()
	stale := fence
	stale.FailoverVersion++
	wait := func(attempt triggerstore.DeliveryTry, lock namespace.Fence, want error) {
		t.Helper()
		if got := store.Wait(t.Context(), attempt, reason, lock); !errors.Is(got, want) {
			t.Fatalf("wait: got %v, want %v", got, want)
		}
	}
	wait(try, fence, trigger.ErrDeliveryLost)
	r := d.Row()
	f.seedClaim(r)
	before := f.readClaim(t, r.NextAttemptMS)
	var empty triggerstore.WaitReason
	if err := store.Wait(t.Context(), try, empty, fence); !errors.Is(err, trigger.ErrInvalid) {
		t.Fatalf("empty reason: %v", err)
	}
	bad := try
	bad.Proof = nil
	wait(bad, stale, triggerstore.ErrDeliveryProof)
	wait(try, stale, namespace.ErrFenced)
	bad.Proof = foreignProof{ClaimedDelivery: d}
	wait(bad, fence, triggerstore.ErrDeliveryProof)
	bad.Proof = issue(receiptClaim(t, receiptMS))
	wait(bad, fence, triggerstore.ErrDeliveryProof)
	if f.readClaim(t, r.NextAttemptMS) != before {
		t.Fatal("refusal changed the claim")
	}
	f.Seed("UPDATE follows_deliveries SET claim_id='new'")
	wait(try, fence, trigger.ErrDeliveryLost)
	f.Seed("UPDATE follows_deliveries SET claim_id='live'")
	wait(try, fence, nil)
	after := f.readClaim(t, r.NextAttemptMS)
	before.ClaimID = ""
	before.Reason = waitUnavailable
	before.OutageSinceMs = after.OutageSinceMs
	before.NextAttemptMs = after.OutageSinceMs + leaseMS
	if after.OutageSinceMs < now || after != before {
		t.Fatalf("wait: got %+v, want %+v", after, before)
	}
	wait(try, fence, trigger.ErrDeliveryLost)
	if f.readClaim(t, r.NextAttemptMS) != after {
		t.Fatal("replay changed the wait")
	}
}

func (f DeliveryDue) seedClaim(r trigger.DeliveryClaimRow) {
	f.Seed(insertDelivery, string(r.NamespaceID), string(r.TriggerID), r.SourceUnitID, r.VersionID,
		r.TargetUnitID, r.RunAsID, r.Outcome, "", "", 0, "", "", "", r.PublishedAtMS, 0,
		r.AttemptCount, r.NextAttemptMS, r.ClaimID, 0, 0)
}

func liveDeliveryClaim(t *testing.T, now int64) trigger.ClaimedDelivery {
	t.Helper()
	row := receiptClaim(t, receiptMS).Row()
	row.PublishedAtMS, row.NextAttemptMS, row.AttemptCount, row.ClaimID = now, now, 0, ""
	d, err := row.TriggerID.ClaimDelivery(receiptNS, row, "live", now)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func (f DeliveryDue) readClaim(t *testing.T, due int64) DueRow {
	t.Helper()
	got, readErr := f.Select(string(receiptNS), due)
	if readErr != nil {
		t.Fatal(readErr)
	}
	return got
}
