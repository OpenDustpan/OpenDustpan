package storetest

import (
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/trigger"
)

// DeliveryTerminal exercises the terminal write after classification. An
// optional replacement tests the write alone with a stale snapshot.
type DeliveryTerminal struct {
	DeliveryDue

	End        func(namespace.Fence, namespace.Fence, *DueRow, int64) error
	Audit      audit.Store
	Count      func(string, ...any) int
	FailUpdate func() func()
	FailAudit  func() func()
}

const (
	expiredCandidate = "expired"
	oldID            = "stale"
	corruptScope     = "team"
	corruptNamespace = "ns-one"
	otherNamespace   = "ns-two"
	otherScope       = "remote-team"
	corruptReason    = "trigger.delivery-corrupt"
)

func corruptCandidate() DueRow {
	const (
		limit    = 42
		attempts = 3
		outage   = 4
		notified = 5
	)
	return DueRow{
		NamespaceID: corruptNamespace, TriggerID: "bad canary", SourceUnitID: "src-canary", VersionID: "version-canary",
		TargetUnitID: "target-canary", RunAsID: "actor-canary", Outcome: deliveryPending, Reason: "reason-canary",
		LimitName: "limit-canary", LimitValue: limit, JobID: "", StartedBy: "starter-canary", NewerVersionID: "",
		PublishedAtMs: 1, EndedAtMs: 0, AttemptCount: attempts, NextAttemptMs: DueNow, ClaimID: "claim-canary",
		OutageSinceMs: outage, NotifiedAtMs: notified,
	}
}

// CheckCorruption verifies a refusal in the transaction that locked the bad row.
// No trigger, unit, principal or job exists in this fixture.
func (f DeliveryTerminal) CheckCorruption(t *testing.T) {
	t.Helper()
	before := f.Count("SELECT count(*) FROM audit_entries")
	f.Seed(`INSERT INTO namespaces(name,id,primary_installation,failover_version,created_at_ms)
 VALUES ('team','ns-one','eu-west',1,1),('remote-team','ns-two','eu-west',1,1)`)
	fence := namespace.Fence{Namespace: corruptScope, FailoverVersion: 1}
	bad := corruptCandidate()
	f.insert(bad)
	foreign := bad
	foreign.NamespaceID = otherNamespace
	f.insert(foreign)
	next := bad
	next.TriggerID = "second"
	next.SourceUnitID = "next-source"
	f.insert(next)
	ended := bad
	ended.TriggerID = endedName
	ended.SourceUnitID = "ended-source"
	ended.Outcome = expiredCandidate
	f.insert(ended)
	ended.Outcome = deliveryPending
	if err := f.End(fence, fence, &ended, DueNow); !errors.Is(err, trigger.ErrNotFound) {
		t.Fatal("already ended row changed")
	}
	f.rejectStale(t, fence, bad)
	// An entry that the audit log cannot hold stops before the row changes.
	nameless := namespace.Fence{Namespace: "", FailoverVersion: 1}
	if err := f.End(fence, nameless, &bad, DueNow); !errors.Is(err, namespace.ErrUnavailable) {
		t.Fatal("an invalid audit entry reached the write")
	}
	f.want(t, bad)
	f.rollback(t, fence, bad, before)
	if err := f.End(fence, fence, nil, DueNow); err != nil {
		t.Fatalf("refuse selected delivery: %v", err)
	}
	f.want(t, next)
	f.want(t, foreign)
	if err := f.End(fence, fence, &bad, DueNow); !errors.Is(err, trigger.ErrNotFound) {
		t.Fatal("replayed refusal did not lose the row")
	}
	f.want(t, next)
	f.checkTerminal(t, bad)
	f.checkAudit(t, before, corruptReason)
}

// CheckNeedsLock calls refuse for a bad row with a transaction that does not hold
// the audit lock of fence. refuse commits that transaction also after an error,
// so an unchanged row shows that the check comes before the write.
func (f DeliveryTerminal) CheckNeedsLock(t *testing.T, refuse func(fence, other namespace.Fence, bad DueRow) error) {
	t.Helper()
	before := f.Count("SELECT count(*) FROM audit_entries")
	f.Seed(`INSERT INTO namespaces(name,id,primary_installation,failover_version,created_at_ms)
 VALUES ('team','ns-one','eu-west',1,1),('remote-team','ns-two','eu-west',1,1)`)
	bad := corruptCandidate()
	f.insert(bad)
	fence := namespace.Fence{Namespace: corruptScope, FailoverVersion: 1}
	other := namespace.Fence{Namespace: otherScope, FailoverVersion: 1}
	if err := refuse(fence, other, bad); !errors.Is(err, namespace.ErrUnavailable) {
		t.Errorf("refusal without the lock = %v, want ErrUnavailable", err)
	}
	f.want(t, bad)
	if n := f.Count("SELECT count(*) FROM audit_entries"); n != before {
		t.Errorf("refusal without the lock left %d audit entries", n-before)
	}
}

func (f DeliveryTerminal) rejectStale(t *testing.T, fence namespace.Fence, bad DueRow) {
	t.Helper()
	stale := fence
	stale.FailoverVersion++
	if err := f.End(stale, stale, nil, DueNow); !errors.Is(err, namespace.ErrFenced) {
		t.Fatal("a stale fence did not stop the terminal write")
	}
	// Hold the lock of the namespace that the call names, which is not the one of
	// the row. Then supply a different version after taking the correct lock.
	other := fence
	other.Namespace = otherScope
	if err := f.End(other, other, &bad, DueNow); !errors.Is(err, trigger.ErrNotFound) {
		t.Fatal("different fence namespace reached the write")
	}
	if err := f.End(fence, stale, &bad, DueNow); !errors.Is(err, trigger.ErrNotFound) {
		t.Fatal("stale fence version reached the write")
	}
	cases := []struct {
		name   string
		change func(*DueRow)
	}{
		{"namespace ID", func(r *DueRow) { r.NamespaceID = otherNamespace }},
		{"outcome", func(r *DueRow) { r.Outcome = expiredCandidate }},
		{"trigger ID", func(r *DueRow) { r.TriggerID = oldID }},
		{sourceName, func(r *DueRow) { r.SourceUnitID = oldID }},
		{"version", func(r *DueRow) { r.VersionID = oldID }},
		{targetName, func(r *DueRow) { r.TargetUnitID = oldID }},
		{"actor", func(r *DueRow) { r.RunAsID = oldID }},
		{publicationName, func(r *DueRow) { r.PublishedAtMs++ }},
		{"attempt", func(r *DueRow) { r.AttemptCount++ }},
		{"claim", func(r *DueRow) { r.ClaimID = oldID }},
		{"next", func(r *DueRow) { r.NextAttemptMs-- }},
	}
	for _, tc := range cases {
		old := bad
		tc.change(&old)
		if err := f.End(fence, fence, &old, DueNow); !errors.Is(err, trigger.ErrNotFound) {
			t.Fatalf("stale %s did not lose the row", tc.name)
		}
	}
	if err := f.End(fence, fence, &bad, bad.NextAttemptMs-1); !errors.Is(err, trigger.ErrNotFound) {
		t.Fatal("not yet due")
	}
	f.want(t, bad)
}

func (f DeliveryTerminal) rollback(t *testing.T, fence namespace.Fence, bad DueRow, before int) {
	t.Helper()
	for _, inject := range []func() func(){f.FailUpdate, f.FailAudit} {
		restore := inject()
		err := f.End(fence, fence, nil, DueNow)
		restore()
		if !errors.Is(err, namespace.ErrUnavailable) || strings.Contains(err.Error(), "canary") {
			t.Fatal("expected a sanitized write failure")
		}
		f.want(t, bad)
		if n := f.Count("SELECT count(*) FROM audit_entries"); n != before {
			t.Fatal("failed terminal write left an audit entry")
		}
	}
}

func (f DeliveryTerminal) checkTerminal(t *testing.T, r DueRow) {
	t.Helper()
	if f.Count(matchDelivery, r.NamespaceID, r.TriggerID, r.SourceUnitID, r.VersionID, r.TargetUnitID, r.RunAsID,
		"refused", corruptReason, "", 0, "", "", "", r.PublishedAtMs, DueNow, r.AttemptCount, 0, "", 0, 0) != 1 {
		t.Fatal("expected exactly one terminal row without claim, retry or success metadata")
	}
}

func (f DeliveryTerminal) checkAudit(t *testing.T, before int, reason string) {
	t.Helper()
	events, err := f.Audit.List(t.Context(), corruptScope, audit.Page{Size: audit.MaxPageSize, Before: 0})
	if err != nil || events.More || len(events.Entries) != 1 ||
		f.Count("SELECT count(*) FROM audit_entries") != before+1 {
		t.Fatal("expected one audit entry in the fenced namespace only")
	}
	got := events.Entries[0]
	if got.Hash == "" {
		t.Fatal("expected a chained denial")
	}
	var want audit.Entry
	want.At = time.UnixMilli(DueNow).UTC()
	want.Namespace = corruptScope
	want.Subject = "system"
	want.Action = string(trigger.StartAction)
	want.Object = corruptScope
	want.Kind = audit.KindChange
	want.Channel = audit.ChannelAPI
	want.Outcome = audit.OutcomeDenied
	want.Reason = reason
	want.FenceVersion = 1
	want.Sequence = 1
	want.Hash = got.Hash
	if !reflect.DeepEqual(got, want) {
		t.Fatal("wrong audit fields or delivery data exposed")
	}
}
