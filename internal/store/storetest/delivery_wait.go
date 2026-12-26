package storetest

import (
	"errors"
	"testing"

	"opendustpan.org/opendustpan/pkg/namespace"
)

// WaitInput is the proposed change after a failed try.
type WaitInput struct {
	Reason, LimitName     string
	LimitValue, Now, Next int64
}

// WaitWrite applies the proposed wait to the claimed snapshot.
type WaitWrite func(namespace.Fence, DueRow, WaitInput) (int64, error)

// WaitTx runs the write in a separate transaction after claim commit.
type WaitTx func(func(WaitWrite) error) error

// DeliveryWait checks the whole row after a commit or rollback.
type DeliveryWait struct {
	DeliveryDue

	Count func(string, ...any) int
}

const (
	waitNow          = DueNow + 1000
	waitNext         = waitNow + 60000
	unitLimit        = "unit"
	namespaceLimit   = "namespace"
	jobLimit         = "job.limit"
	waitInternal     = "internal"
	invalidWaitField = "canary"
	waitUnavailable  = "unavailable"
	unitMax          = 16
	namespaceMax     = 1000
	retryNext        = waitNow + 300000
)

var errUndoWait = errors.New("roll back the wait")

// CheckWaitWrite covers both a first failure and a continuing outage. A retry
// may replace the reason but must keep the original outage and notification.
func (f DeliveryWait) CheckWaitWrite(t *testing.T, claim ClaimTx, wait WaitTx) {
	t.Helper()
	const (
		firstNext = DueNow + 120000
		oldOutage = DueNow - 1800000
		notified  = DueNow - 300000
	)
	r := DueRow{
		NamespaceID:    "ns-wait",
		TriggerID:      "follow",
		SourceUnitID:   "producer",
		VersionID:      "initial",
		TargetUnitID:   "consumer",
		RunAsID:        serviceName,
		Outcome:        deliveryPending,
		Reason:         "",
		LimitName:      "",
		LimitValue:     0,
		JobID:          "",
		StartedBy:      "",
		NewerVersionID: "",
		PublishedAtMs:  DueNow,
		EndedAtMs:      0,
		AttemptCount:   0,
		NextAttemptMs:  DueNow,
		ClaimID:        "",
		OutageSinceMs:  0,
		NotifiedAtMs:   0,
	}
	f.Seed(`INSERT INTO namespaces(name,id,primary_installation,failover_version,created_at_ms)
 VALUES ('team','ns-wait','eu-west',1,1),('remote','ns-remote','eu-west',1,1)`)
	before := f.Count("SELECT count(*) FROM audit_entries")
	f.insert(r)
	r = applyClaim(t, claim, r, firstNext)
	proposed := WaitInput{jobLimit, unitLimit, unitMax, waitNow, waitNext}
	f.checkWaitGuards(t, r, proposed, wait)
	f.commitWait(t, r, proposed, wait)

	r.PublishedAtMs, r.OutageSinceMs, r.NotifiedAtMs = oldOutage, oldOutage, notified
	r.Reason, r.LimitName, r.LimitValue = jobLimit, unitLimit, unitMax
	for _, retry := range []WaitInput{
		{waitUnavailable, "", 0, waitNow, retryNext},
		{waitInternal, "", 0, waitNow, retryNext},
		{jobLimit, namespaceLimit, namespaceMax, waitNow, retryNext},
	} {
		row := r
		row.VersionID, row.ClaimID, row.NextAttemptMs = retry.Reason, "", DueNow
		f.insert(row)
		row = applyClaim(t, claim, row, claimNext)
		f.commitWait(t, row, retry, wait)
	}
	// Near expiry the proposed retry and the fallback can both equal the deadline.
	const capped = DueNow + 90000
	const dayMS = 86400000
	r.PublishedAtMs = capped - dayMS
	r.VersionID, r.ClaimID, r.NextAttemptMs = "capped", "", DueNow
	f.insert(r)
	r = applyClaim(t, claim, r, capped)
	f.commitWait(t, r, WaitInput{waitInternal, "", 0, waitNow, capped}, wait)
	f.checkWaitDeadline(t, r, claim, wait)
	if f.Count("SELECT count(*) FROM audit_entries") != before {
		t.Fatal("wait wrote an audit entry")
	}
}

// The lease of a claim can cross the publication deadline. A wait at the
// deadline changes nothing. A wait one millisecond before it succeeds.
func (f DeliveryWait) checkWaitDeadline(t *testing.T, r DueRow, claim ClaimTx, tx WaitTx) {
	t.Helper()
	const dayMS = 86400000
	r.PublishedAtMs = waitNow - dayMS
	r.VersionID, r.ClaimID, r.NextAttemptMs = "deadline", "", DueNow
	f.insert(r)
	r = applyClaim(t, claim, r, claimNext)
	late := WaitInput{waitInternal, "", 0, waitNow, waitNext}
	err := tx(func(write WaitWrite) error {
		write.expect(t, r, late, 0, "wait at the deadline")
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	f.wantWaitRow(t, r)
	late.Now--
	f.commitWait(t, r, late, tx)
}

func (f DeliveryWait) commitWait(t *testing.T, r DueRow, p WaitInput, tx WaitTx) {
	t.Helper()
	err := tx(func(write WaitWrite) error {
		write.expect(t, r, p, 1, "wait")
		write.expect(t, r, p, 0, "replay")
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	r.ClaimID, r.NextAttemptMs = "", p.Next
	r.Reason, r.LimitName, r.LimitValue = p.Reason, p.LimitName, p.LimitValue
	if r.OutageSinceMs == 0 {
		r.OutageSinceMs = p.Now
	}
	f.wantWaitRow(t, r)
}

func (f DeliveryWait) wantWaitRow(t *testing.T, r DueRow) {
	t.Helper()
	if f.Count(
		matchDelivery,
		r.NamespaceID,
		r.TriggerID,
		r.SourceUnitID,
		r.VersionID,
		r.TargetUnitID,
		r.RunAsID,
		r.Outcome,
		r.Reason,
		r.LimitName,
		r.LimitValue,
		r.JobID,
		r.StartedBy,
		r.NewerVersionID,
		r.PublishedAtMs,
		r.EndedAtMs,
		r.AttemptCount,
		r.NextAttemptMs,
		r.ClaimID,
		r.OutageSinceMs,
		r.NotifiedAtMs,
	) != 1 {
		t.Fatal("unexpected delivery after wait")
	}
}

func (f DeliveryWait) checkWaitGuards(t *testing.T, r DueRow, p WaitInput, tx WaitTx) {
	t.Helper()
	ended := r
	ended.VersionID, ended.Outcome = endedVersion, expiredCandidate
	f.insert(ended)
	released := r
	released.VersionID, released.ClaimID = "released", ""
	f.insert(released)
	foreign := r
	foreign.NamespaceID = "ns-remote"
	f.insert(foreign)
	err := tx(func(write WaitWrite) error {
		staleDeliveryRows(r, func(name string, old DueRow) {
			write.expect(t, old, p, 0, name)
		})
		write.expect(t, released, p, 0, "released")
		write.expect(t, foreign, p, 0, "outside the fence")
		for _, fence := range otherFences() {
			if n, writeErr := write(fence, r, p); writeErr != nil || n != 0 {
				t.Fatalf("fence %+v changed %d rows, %v, want 0", fence, n, writeErr)
			}
		}
		write.invalidWait(t, r)
		write.expect(t, r, p, 1, "rollback")
		return errUndoWait
	})
	if !errors.Is(err, errUndoWait) {
		t.Fatalf("rollback: %v", err)
	}
	f.wantWaitRow(t, r)
}

func (write WaitWrite) invalidWait(t *testing.T, r DueRow) {
	t.Helper()
	for _, p := range []WaitInput{
		{invalidWaitField, "", 0, waitNow, waitNext},
		{invalidWaitField, unitLimit, 1, waitNow, waitNext},
		{waitUnavailable, unitLimit, 0, waitNow, waitNext},
		{waitInternal, "", 1, waitNow, waitNext},
		{jobLimit, invalidWaitField, 1, waitNow, waitNext},
		{jobLimit, unitLimit, 0, waitNow, waitNext},
		{jobLimit, unitLimit, -1, waitNow, waitNext},
		{waitInternal, "", 0, waitNow, waitNow},
		{waitInternal, "", 0, waitNow, r.NextAttemptMs + 1},
	} {
		write.expect(t, r, p, 0, "invalid proposal")
	}
}

func (write WaitWrite) expect(t *testing.T, r DueRow, p WaitInput, want int64, name string) {
	t.Helper()
	if n, err := write(DeliveryFence(), r, p); err != nil || n != want {
		t.Fatalf("%s changed %d rows, %v, want %d", name, n, err, want)
	}
}
