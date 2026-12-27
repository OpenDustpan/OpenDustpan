package storetest

import (
	"errors"
	"testing"
)

// DueRow mirrors the stored columns so the two adapters can compare the
// complete candidate, including data that a later claim must refuse.
type DueRow struct {
	NamespaceID, TriggerID, SourceUnitID, VersionID, TargetUnitID, RunAsID string
	Outcome, Reason, LimitName                                             string
	LimitValue                                                             int64
	JobID, StartedBy, NewerVersionID                                       string
	PublishedAtMs, EndedAtMs, AttemptCount, NextAttemptMs                  int64
	ClaimID                                                                string
	OutageSinceMs, NotifiedAtMs                                            int64
}

// DeliveryDue runs the generated selection in a write transaction.
type DeliveryDue struct {
	Seed   func(query string, args ...any)
	Select func(string, int64) (DueRow, error)
	NoRows error
}

// DueNow is the selection time in milliseconds.
const DueNow = 100000000

// Check seeds each competing row after checking the previous winner. Each
// new candidate must win by its due time, then trigger and version ID.
func (f DeliveryDue) Check(t *testing.T) {
	t.Helper()
	const (
		published = DueNow - 20
		outage    = published + 1
		notified  = outage + 1
		attempts  = 2
	)
	r := DueRow{
		NamespaceID:    "one",
		TriggerID:      "z",
		SourceUnitID:   sourceUnit,
		VersionID:      "z",
		TargetUnitID:   targetUnit,
		RunAsID:        runAsService,
		Outcome:        deliveryPending,
		Reason:         "unavailable",
		LimitName:      "",
		LimitValue:     0,
		JobID:          "",
		StartedBy:      "",
		NewerVersionID: "",
		PublishedAtMs:  published,
		EndedAtMs:      0,
		AttemptCount:   attempts,
		NextAttemptMs:  DueNow,
		ClaimID:        "previous",
		OutageSinceMs:  outage,
		NotifiedAtMs:   notified,
	}
	f.absent(t, r)
	f.insert(r)
	f.want(t, r)
	f.absent(t, r)
	other := r
	other.NamespaceID = "two"
	other.NextAttemptMs--
	f.insert(other)
	f.want(t, r)
	ended := r
	ended.TriggerID = endedName
	ended.Outcome = "expired"
	ended.NextAttemptMs--
	f.insert(ended)
	f.want(t, r)
	r.VersionID = "a"
	f.insert(r)
	f.want(t, r)
	// An uppercase ID comes before "a" in byte order, but not in the order of
	// a language.
	r.VersionID = "B"
	f.insert(r)
	f.want(t, r)
	r.TriggerID, r.VersionID = "b", "y"
	f.insert(r)
	f.want(t, r)
	r.TriggerID = "C"
	f.insert(r)
	f.want(t, r)
	// An old publication and a malformed row still reach the caller.
	// Age handling and validation belong in the same transaction after selection.
	r.TriggerID = "old"
	r.PublishedAtMs = 1
	r.NextAttemptMs--
	f.insert(r)
	f.want(t, r)
	r.TriggerID = "invalid id"
	r.PublishedAtMs = published
	r.NextAttemptMs--
	r.AttemptCount = -1
	r.RunAsID = ""
	f.insert(r)
	f.want(t, r)
	// Selection alone never consumes a delivery.
	f.want(t, r)
}

func (f DeliveryDue) insert(r DueRow) {
	f.Seed(insertDelivery, r.NamespaceID, r.TriggerID, r.SourceUnitID, r.VersionID,
		r.TargetUnitID, r.RunAsID, r.Outcome, r.Reason, r.LimitName, r.LimitValue, r.JobID,
		r.StartedBy, r.NewerVersionID, r.PublishedAtMs, r.EndedAtMs, r.AttemptCount,
		r.NextAttemptMs, r.ClaimID, r.OutageSinceMs, r.NotifiedAtMs)
}

func (f DeliveryDue) absent(t *testing.T, r DueRow) {
	t.Helper()
	got, err := f.Select(r.NamespaceID, r.NextAttemptMs-1)
	var empty DueRow
	if !errors.Is(err, f.NoRows) || got != empty {
		t.Fatalf("before due time: row or unexpected error: %v", err)
	}
}

func (f DeliveryDue) want(t *testing.T, want DueRow) {
	t.Helper()
	got, err := f.Select(want.NamespaceID, DueNow)
	if err != nil || got != want {
		t.Fatalf("due delivery: got %+v, %v, want %+v", got, err, want)
	}
}
