package storetest

import (
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/store/triggerstore"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/trigger"
)

// DeliveryReceiptCheck calls one adapter with a receipt, the worker's snapshot,
// the namespace of the fence, the stored row and the time of the check.
type DeliveryReceiptCheck func(any, trigger.ClaimedDelivery, namespace.ID, trigger.DeliveryClaimRow, int64) error

const (
	receiptNS     namespace.ID = "ns-receipt"
	publicationMS int64        = 1700000000000
	deadlineMS                 = publicationMS + int64(24*time.Hour/time.Millisecond)
	leaseMS                    = int64(time.Minute / time.Millisecond)
	receiptMS                  = deadlineMS - leaseMS - 2
)

// A caller can supply a value with all the methods of a valid claim.
// The adapter must never ask it to check itself.
type foreignProof struct{ trigger.ClaimedDelivery }

func (foreignProof) Check(namespace.ID, trigger.DeliveryClaimRow, int64) error {
	panic("called the receipt of another issuer")
}

// CheckDeliveryReceipt checks an adapter with two independent store instances.
func CheckDeliveryReceipt(t *testing.T, issue func(trigger.ClaimedDelivery) any, check, other DeliveryReceiptCheck) {
	t.Helper()
	d := receiptClaim(t, receiptMS)
	later := receiptClaim(t, receiptMS+1)
	row := d.Row()
	if row != later.Row() || d == later {
		t.Fatal("need different claim times with the same capped row")
	}
	proof := issue(d)
	fake := foreignProof{ClaimedDelivery: d}
	var missing *foreignProof
	cases := []struct {
		name     string
		proof    any
		snapshot trigger.ClaimedDelivery
		check    DeliveryReceiptCheck
	}{
		{"nil", nil, d, check},
		{"typed nil", missing, d, check},
		{"zero snapshot", proof, trigger.ClaimedDelivery{}, check},
		{"domain claim", d, d, check},
		{"foreign type", fake, d, check},
		{"foreign store", proof, d, other},
		{"replaced snapshot", proof, later, check},
		{"replaced receipt", issue(later), d, check},
	}
	for i := range cases {
		tc := &cases[i]
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := tc.check(tc.proof, tc.snapshot, receiptNS, row, receiptMS+1)
			if !errors.Is(err, triggerstore.ErrDeliveryProof) || errors.Is(err, trigger.ErrDeliveryLost) {
				t.Fatal("invalid proof must differ from lease loss")
			}
		})
	}
	t.Run("zero claim", func(t *testing.T) {
		t.Parallel()
		var zero trigger.ClaimedDelivery
		if err := check(issue(zero), zero, "", zero.Row(), 1); !errors.Is(err, triggerstore.ErrDeliveryProof) {
			t.Fatal("want invalid proof for an empty claim")
		}
	})
	t.Run("current row", func(t *testing.T) {
		t.Parallel()
		checkReceiptRow(t, check, d, proof)
	})
	t.Run("lease", func(t *testing.T) {
		t.Parallel()
		check.receiptTime(t, d, proof, receiptMS, nil)
	})
	t.Run("expiry", func(t *testing.T) {
		t.Parallel()
		last := receiptClaim(t, deadlineMS-1)
		receipt := issue(last)
		check.receiptTime(t, last, receipt, deadlineMS-1, trigger.ErrDeliveryExpired)
		err := other(receipt, last, receiptNS, last.Row(), deadlineMS)
		if !errors.Is(err, triggerstore.ErrDeliveryProof) {
			t.Fatal("a foreign store cannot record expiry")
		}
	})
}

// CheckMissingIssuer checks that two nil store pointers never identify an issuer.
func CheckMissingIssuer(t *testing.T, issue func(trigger.ClaimedDelivery) any, check DeliveryReceiptCheck) {
	t.Helper()
	d := receiptClaim(t, receiptMS)
	err := check(issue(d), d, receiptNS, d.Row(), receiptMS)
	if !errors.Is(err, triggerstore.ErrDeliveryProof) {
		t.Fatal("accepted a receipt without an issuer")
	}
}

func receiptClaim(t *testing.T, at int64) trigger.ClaimedDelivery {
	t.Helper()
	r := trigger.DeliveryClaimRow{
		NamespaceID: receiptNS, TriggerID: "follows", VersionID: versionName,
		SourceUnitID: sourceUnit, TargetUnitID: targetUnit, RunAsID: runAsService,
		Outcome: "pending", PublishedAtMS: publicationMS, NextAttemptMS: publicationMS, AttemptCount: 0, ClaimID: "",
	}
	d, err := r.TriggerID.ClaimDelivery(receiptNS, r, "claim", at)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func checkReceiptRow(t *testing.T, check DeliveryReceiptCheck, d trigger.ClaimedDelivery, proof any) {
	t.Helper()
	if err := check(proof, d, "ns-other", d.Row(), receiptMS); !errors.Is(err, trigger.ErrDeliveryLost) {
		t.Fatal("accepted a different namespace")
	}
	const other = "another"
	var empty trigger.DeliveryClaimRow
	for name, change := range map[string]func(*trigger.DeliveryClaimRow){
		"missing":       func(r *trigger.DeliveryClaimRow) { *r = empty },
		namespaceName:   func(r *trigger.DeliveryClaimRow) { r.NamespaceID = "ns-other" },
		triggerName:     func(r *trigger.DeliveryClaimRow) { r.TriggerID = other },
		"version":       func(r *trigger.DeliveryClaimRow) { r.VersionID = other },
		sourceName:      func(r *trigger.DeliveryClaimRow) { r.SourceUnitID = other },
		targetName:      func(r *trigger.DeliveryClaimRow) { r.TargetUnitID = other },
		serviceName:     func(r *trigger.DeliveryClaimRow) { r.RunAsID = other },
		"outcome":       func(r *trigger.DeliveryClaimRow) { r.Outcome = "started" },
		publicationName: func(r *trigger.DeliveryClaimRow) { r.PublishedAtMS++ },
		"wait":          func(r *trigger.DeliveryClaimRow) { r.NextAttemptMS++ },
		"attempt":       func(r *trigger.DeliveryClaimRow) { r.AttemptCount++ },
		"claim":         func(r *trigger.DeliveryClaimRow) { r.ClaimID = other },
	} {
		row := d.Row()
		change(&row)
		if err := check(proof, d, receiptNS, row, receiptMS); !errors.Is(err, trigger.ErrDeliveryLost) {
			t.Errorf("changed %s: want lost delivery", name)
		}
	}
}

func (check DeliveryReceiptCheck) receiptTime(
	t *testing.T,
	d trigger.ClaimedDelivery,
	proof any,
	start int64,
	afterStart error,
) {
	t.Helper()
	for _, tc := range []struct {
		now  int64
		want error
	}{
		{start - 1, trigger.ErrDeliveryLost},
		{start, nil},
		{start + 1, afterStart},
		{start + 2, afterStart},
		{start + leaseMS - 1, afterStart},
		{start + leaseMS, trigger.ErrDeliveryLost},
		{start + leaseMS + 1, trigger.ErrDeliveryLost},
	} {
		if err := check(proof, d, receiptNS, d.Row(), tc.now); !errors.Is(err, tc.want) {
			t.Errorf("at %d: got %v, want %v", tc.now, err, tc.want)
		}
	}
}
