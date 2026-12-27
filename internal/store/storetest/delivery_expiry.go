package storetest

import (
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/trigger"
)

const (
	expiryPublished = DueNow - int64(24*time.Hour/time.Millisecond)
	notTried        = "not-tried"
)

// UnresolvedExpiry is for the transaction fixture only. It has no trigger
// or principal records, so the dispatcher fallback names no delivery data.
func UnresolvedExpiry(scope namespace.Name, now int64, reason string) audit.Entry {
	var e audit.Entry
	e.Namespace = scope
	e.At = time.UnixMilli(now).UTC()
	e.Subject = "system"
	e.Action = string(trigger.StartAction)
	e.Object = scope.String()
	e.Channel = audit.ChannelAPI
	e.Kind = audit.KindChange
	e.Outcome = audit.OutcomeDenied
	e.Reason = reason
	return e
}

func expiryCandidate() DueRow {
	return DueRow{
		NamespaceID: corruptNamespace, TriggerID: "follow", SourceUnitID: "expiry-source", VersionID: "v",
		TargetUnitID: "expiry-target", RunAsID: "missing-service", Outcome: deliveryPending, Reason: jobLimit,
		LimitName: unitLimit, LimitValue: unitMax, JobID: "", StartedBy: "", NewerVersionID: "",
		PublishedAtMs: expiryPublished, EndedAtMs: 0, AttemptCount: 1, NextAttemptMs: DueNow,
		ClaimID: "", OutageSinceMs: expiryPublished, NotifiedAtMs: expiryPublished + 1,
	}
}

// CheckDueExpiry exercises the terminal statement under the audit lock.
// Stale snapshots enter after selection to isolate each write guard.
func (f DeliveryTerminal) CheckDueExpiry(t *testing.T) {
	t.Helper()
	f.Seed(`INSERT INTO namespaces(name,id,primary_installation,failover_version,created_at_ms)
 VALUES ('team','ns-one','eu-west',1,1),('remote-team','ns-two','eu-west',1,1)`)
	before := f.Count("SELECT count(*) FROM audit_entries")
	fence := namespace.Fence{Namespace: corruptScope, FailoverVersion: 1}
	r := expiryCandidate()
	f.insert(r)
	foreign := r
	foreign.NamespaceID = otherNamespace
	f.insert(foreign)
	f.rejectStale(t, fence, r)
	f.checkExpiryGuards(t, fence, r)
	f.rollback(t, fence, r, before)
	f.expireOnce(t, fence, r, DueNow)
	f.want(t, foreign)
	f.checkAudit(t, before, jobLimit)
	f.checkDueTimes(t, fence)
	f.checkExpiryReasons(t, fence)
	f.rejectBadHistory(t, fence)
}

func (f DeliveryTerminal) expireOnce(t *testing.T, fence namespace.Fence, r DueRow, now int64) {
	t.Helper()
	before := f.Count("SELECT count(*) FROM audit_entries")
	if err := f.End(fence, fence, nil, now); err != nil {
		t.Fatalf("expire due row: %v", err)
	}
	if err := f.End(fence, fence, &r, now); !errors.Is(err, trigger.ErrNotFound) {
		t.Fatal("expiry replay did not lose the row")
	}
	reason := r.Reason
	if reason == "" {
		reason = notTried
	}
	if f.Count(
		matchDelivery,
		r.NamespaceID,
		r.TriggerID,
		r.SourceUnitID,
		r.VersionID,
		r.TargetUnitID,
		r.RunAsID,
		expiredCandidate,
		reason,
		r.LimitName,
		r.LimitValue,
		"",
		"",
		"",
		r.PublishedAtMs,
		now,
		r.AttemptCount,
		0,
		"",
		0,
		0,
	) != 1 {
		t.Fatal("wrong expired row")
	}
	events, err := f.Audit.List(t.Context(), fence.Namespace, audit.Page{Size: 1, Before: 0})
	if err != nil || len(events.Entries) != 1 || events.Entries[0].Reason != reason ||
		f.Count("SELECT count(*) FROM audit_entries") != before+1 {
		t.Fatal("want one audit entry with the expiry reason")
	}
}

func (f DeliveryTerminal) checkDueTimes(t *testing.T, fence namespace.Fence) {
	t.Helper()
	r := expiryCandidate()
	r.VersionID = "first"
	r.ClaimID, r.AttemptCount = "", 0
	r.NextAttemptMs = r.PublishedAtMs
	r.Reason, r.LimitName, r.LimitValue = "", "", 0
	r.OutageSinceMs, r.NotifiedAtMs = 0, 0
	f.insert(r)
	f.rejectExpiry(t, fence, r, DueNow-1)
	f.expireOnce(t, fence, r, DueNow)

	// A worker claimed the row just before the deadline. The next selection
	// cannot end that row until the lease has elapsed.
	r.VersionID = "stopped"
	r.ClaimID, r.AttemptCount = "last", 1
	r.NextAttemptMs = DueNow + 1
	f.insert(r)
	f.rejectExpiry(t, fence, r, DueNow)
	f.expireOnce(t, fence, r, DueNow+1)
}

func (f DeliveryTerminal) rejectExpiry(t *testing.T, fence namespace.Fence, r DueRow, now int64) {
	t.Helper()
	if err := f.End(fence, fence, &r, now); !errors.Is(err, trigger.ErrNotFound) {
		t.Fatal("unexpected expiry")
	}
}

func (f DeliveryTerminal) checkExpiryGuards(t *testing.T, fence namespace.Fence, r DueRow) {
	t.Helper()
	for _, change := range []func(*DueRow){
		func(old *DueRow) { old.Reason = waitInternal },
		func(old *DueRow) { old.LimitName = namespaceLimit },
		func(old *DueRow) { old.LimitValue++ },
	} {
		old := r
		change(&old)
		f.rejectExpiry(t, fence, old, DueNow)
	}
}

func (f DeliveryTerminal) checkExpiryReasons(t *testing.T, fence namespace.Fence) {
	t.Helper()
	r := expiryCandidate()
	r.LimitName, r.LimitValue = namespaceLimit, namespaceMax
	r.VersionID = "full"
	f.insert(r)
	f.expireOnce(t, fence, r, DueNow)
	r.LimitName, r.LimitValue = "", 0
	for _, reason := range []string{"", waitInternal, waitUnavailable} {
		r.VersionID, r.Reason = "wait-"+reason, reason
		f.insert(r)
		f.expireOnce(t, fence, r, DueNow)
	}
}

// badHistories returns a change for each history that no wait can write.
func badHistories() map[string]func(*DueRow) {
	return map[string]func(*DueRow){
		"unknown":     func(r *DueRow) { r.Reason, r.LimitName, r.LimitValue = invalidWaitField, "", 0 },
		"no-limit":    func(r *DueRow) { r.LimitValue = 0 },
		"wrong-limit": func(r *DueRow) { r.LimitName = invalidWaitField },
		"extra-name":  func(r *DueRow) { r.Reason, r.LimitValue = waitInternal, 0 },
		"extra-count": func(r *DueRow) { r.Reason, r.LimitName = waitUnavailable, "" },
		"success":     func(r *DueRow) { r.StartedBy = invalidWaitField },
		"time":        func(r *DueRow) { r.EndedAtMs = 1 },
	}
}

// rejectBadHistory sends each bad row to the statement alone. The statement
// must not rely on the check that runs before it.
func (f DeliveryTerminal) rejectBadHistory(t *testing.T, fence namespace.Fence) {
	t.Helper()
	before := f.Count("SELECT count(*) FROM audit_entries")
	changes := badHistories()
	changes["closed"] = func(r *DueRow) { r.Outcome = expiredCandidate }
	changes["publication"] = func(r *DueRow) { r.PublishedAtMs = 0 }
	for name, change := range changes {
		r := expiryCandidate()
		r.VersionID = name
		change(&r)
		f.insert(r)
		r.Outcome = deliveryPending
		f.rejectExpiry(t, fence, r, DueNow)
	}
	if f.Count("SELECT count(*) FROM audit_entries") != before {
		t.Fatal("invalid history wrote an audit entry")
	}
}

// CheckBadHistory puts a valid aged row behind each bad one. The bad row must
// end with one denial, so that the next selection reaches the valid row.
func (f DeliveryTerminal) CheckBadHistory(t *testing.T) {
	t.Helper()
	f.Seed(`INSERT INTO namespaces(name,id,primary_installation,failover_version,created_at_ms)
 VALUES ('team','ns-one','eu-west',1,1)`)
	fence := namespace.Fence{Namespace: corruptScope, FailoverVersion: 1}
	for name, change := range badHistories() {
		bad, good := expiryCandidate(), expiryCandidate()
		bad.VersionID, good.VersionID = "bad-"+name, "good-"+name
		change(&bad)
		f.insert(bad)
		f.insert(good)
		f.want(t, bad)
		before := f.Count("SELECT count(*) FROM audit_entries")
		f.rollback(t, fence, bad, before)
		if err := f.End(fence, fence, nil, DueNow); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		f.checkTerminal(t, bad)
		events, err := f.Audit.List(t.Context(), fence.Namespace, audit.Page{Size: 1, Before: 0})
		if err != nil || len(events.Entries) != 1 || events.Entries[0].Reason != corruptReason ||
			f.Count("SELECT count(*) FROM audit_entries") != before+1 {
			t.Fatalf("%s: want one denial of the damaged row", name)
		}
		f.want(t, good)
		f.expireOnce(t, fence, good, DueNow)
	}
	f.checkExpiryReasons(t, fence)
}
