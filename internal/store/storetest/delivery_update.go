package storetest

import (
	"errors"
	"testing"

	"opendustpan.org/opendustpan/pkg/namespace"
)

// ClaimWrite applies the proposed claim to the selected snapshot.
type ClaimWrite func(fence namespace.Fence, old DueRow, now int64, claim string, next int64) (int64, error)

// ClaimTx locks a due row under DeliveryFence and runs the check on that
// transaction.
type ClaimTx func(func(DueRow, ClaimWrite) error) error

const (
	endedVersion = "v-ended"
	claimNext    = DueNow + 360000
	newClaim     = "second"
)

var errUndoClaim = errors.New("roll back the claim")

// DeliveryFence is the fence of the namespace that holds the delivery.
func DeliveryFence() namespace.Fence {
	return namespace.Fence{Namespace: "team", FailoverVersion: 1}
}

// otherFences returns a stale version and another namespace.
func otherFences() []namespace.Fence {
	stale, foreign := DeliveryFence(), DeliveryFence()
	stale.FailoverVersion++
	foreign.Namespace = "remote"
	return []namespace.Fence{stale, foreign}
}

// CheckClaimWrite uses a retry. The claim must preserve the previous reason,
// limit and notification. Only the claim ID, count and next try can change.
func (f DeliveryDue) CheckClaimWrite(t *testing.T, tx ClaimTx) {
	t.Helper()
	const (
		expiredOutcome = "expired"
		published      = DueNow - 200000
		outage         = DueNow - 180000
		notified       = DueNow - 20000
		limit          = 3
	)
	r := DueRow{
		NamespaceID:    "ns-claim",
		TriggerID:      triggerName,
		SourceUnitID:   sourceUnit,
		VersionID:      "v",
		TargetUnitID:   targetUnit,
		RunAsID:        runAsService,
		Outcome:        deliveryPending,
		Reason:         jobLimit,
		LimitName:      namespaceName,
		LimitValue:     limit,
		JobID:          "",
		StartedBy:      "",
		NewerVersionID: "",
		PublishedAtMs:  published,
		EndedAtMs:      0,
		AttemptCount:   1,
		NextAttemptMs:  DueNow,
		ClaimID:        "first",
		OutageSinceMs:  outage,
		NotifiedAtMs:   notified,
	}
	f.Seed(`INSERT INTO namespaces(name,id,primary_installation,failover_version,created_at_ms)
 VALUES ('team','ns-claim','eu-west',1,1),('remote','ns-remote','eu-west',1,1)`)
	f.insert(r)
	ended := r
	ended.VersionID = endedVersion
	ended.Outcome = expiredOutcome
	ended.EndedAtMs = DueNow
	f.insert(ended)
	err := tx(func(got DueRow, write ClaimWrite) error {
		if got != r {
			t.Fatal("unexpected candidate")
		}
		checkClaimConditions(t, got, write)
		write.take(t, got, "take", 1)
		return errUndoClaim
	})
	if !errors.Is(err, errUndoClaim) {
		t.Fatalf("rollback: %v", err)
	}
	f.want(t, r)
	f.commitClaim(t, tx, r, claimNext)

	// A new delivery has no previous claim ID.
	first := DueRow{
		NamespaceID: r.NamespaceID, TriggerID: r.TriggerID, SourceUnitID: r.SourceUnitID,
		VersionID: "fresh", TargetUnitID: r.TargetUnitID, RunAsID: "",
		Outcome: deliveryPending, Reason: "", LimitName: "", LimitValue: 0,
		JobID: "", StartedBy: "", NewerVersionID: "", PublishedAtMs: DueNow, EndedAtMs: 0,
		AttemptCount: 0, NextAttemptMs: DueNow, ClaimID: "", OutageSinceMs: 0, NotifiedAtMs: 0,
	}
	f.insert(first)
	const firstNext = DueNow + 120000
	f.commitClaim(t, tx, first, firstNext)
}

func (f DeliveryDue) commitClaim(t *testing.T, tx ClaimTx, r DueRow, next int64) {
	t.Helper()
	r = applyClaim(t, tx, r, next)
	f.absent(t, r)
	got, err := f.Select(r.NamespaceID, next)
	if err != nil || got != r {
		t.Fatalf("claimed row = %+v, %v, want %+v", got, err, r)
	}
}

func applyClaim(t *testing.T, tx ClaimTx, r DueRow, next int64) DueRow {
	t.Helper()
	id := "claim-" + r.VersionID
	err := tx(func(got DueRow, write ClaimWrite) error {
		if got != r {
			t.Fatal("unexpected candidate before commit")
		}
		if n, err := write(DeliveryFence(), got, DueNow, id, next); err != nil || n != 1 {
			t.Fatalf("claim changed %d rows, %v, want 1", n, err)
		}
		if n, err := write(DeliveryFence(), got, DueNow, id, next); err != nil || n != 0 {
			t.Fatalf("replay changed %d rows, %v, want 0", n, err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	r.ClaimID = id
	r.AttemptCount++
	r.NextAttemptMs = next
	return r
}

// A claim and a wait compare the same fields before changing a pending row.
func staleDeliveryRows(r DueRow, check func(string, DueRow)) {
	const other = "other"
	cases := []struct {
		name   string
		change func(*DueRow)
	}{
		{"namespace", func(old *DueRow) { old.NamespaceID = remoteNamespace }},
		{"trigger", func(old *DueRow) { old.TriggerID = other }},
		{versionName, func(old *DueRow) { old.VersionID = other }},
		{"nonpending", func(old *DueRow) { old.VersionID = endedVersion }},
		{sourceName, func(old *DueRow) { old.SourceUnitID = other }},
		{targetName, func(old *DueRow) { old.TargetUnitID = other }},
		{serviceName, func(old *DueRow) { old.RunAsID = other }},
		{publicationName, func(old *DueRow) { old.PublishedAtMs-- }},
		{"count", func(old *DueRow) { old.AttemptCount++ }},
		{"next attempt", func(old *DueRow) { old.NextAttemptMs-- }},
		{"old claim", func(old *DueRow) { old.ClaimID = other }},
	}
	for _, tc := range cases {
		old := r
		tc.change(&old)
		check(tc.name, old)
	}
}

func checkClaimConditions(t *testing.T, r DueRow, write ClaimWrite) {
	t.Helper()
	staleDeliveryRows(r, func(name string, old DueRow) {
		write.take(t, old, name, 0)
	})

	for _, tc := range []struct {
		name string
		now  int64
		id   string
		next int64
	}{
		{"not due", DueNow - 1, newClaim, claimNext},
		{"empty claim", DueNow, "", claimNext},
		{"claim reuse", DueNow, r.ClaimID, claimNext},
		{"no wait", DueNow, newClaim, DueNow},
	} {
		if n, err := write(DeliveryFence(), r, tc.now, tc.id, tc.next); err != nil || n != 0 {
			t.Fatalf("%s changed %d rows, %v, want 0", tc.name, n, err)
		}
	}

	// The transaction holds the right fence. The write must refuse another one.
	for _, fence := range otherFences() {
		if n, err := write(fence, r, DueNow, newClaim, claimNext); err != nil || n != 0 {
			t.Fatalf("fence %+v changed %d rows, %v, want 0", fence, n, err)
		}
	}
}

func (write ClaimWrite) take(t *testing.T, old DueRow, name string, want int64) {
	t.Helper()
	if n, err := write(DeliveryFence(), old, DueNow, newClaim, claimNext); err != nil || n != want {
		t.Fatalf("%s changed %d rows, %v, want %d", name, n, err, want)
	}
}
