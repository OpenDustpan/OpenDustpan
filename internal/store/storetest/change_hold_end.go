package storetest

import (
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/changehold"
)

// Timestamps match the rows of OpenHoldsForRelease and CheckReleasedHolds.
const (
	secondStartMs = 2
	firstOpenMs   = 3
	secondOpenMs  = 4
	releaseMs     = 9
)

// OpenHoldsForRelease provides two openings and an unrecorded opening.
const OpenHoldsForRelease = `INSERT INTO change_holds
(unit_id, cause, job_id, phase, namespace_id, tool, operation_id, claim_token, started_at_ms,
 opened_at_ms, open_code, accepted_outcome) VALUES
('ws-a', 'end-not-confirmed', 'job-a', 1, 'ns-a', 'opentofu', 'op-a', 7, 1, 3, 'restored', 'failed'),
('ws-a', 'end-not-confirmed', 'job-a', 2, 'ns-a', 'opentofu', 'op-b', 8, 2, 4, 'lease-ended', ''),
('ws-a', 'end-not-confirmed', 'job-a', 3, 'ns-a', 'opentofu', 'op-c', 9, 3, NULL, '', '')`

// CheckReleasedHolds counts both intended ends with the original opening
// and accepted result intact. The third row must remain untouched.
const CheckReleasedHolds = `SELECT COUNT(*) FROM change_holds WHERE
 (ended_at_ms = 9 AND end_kind = 'released' AND ended_by = 'user:ann' AND end_reason = 'checked'
 AND ((phase = 1 AND opened_at_ms = 3 AND open_code = 'restored' AND accepted_outcome = 'failed')
 OR (phase = 2 AND opened_at_ms = 4 AND open_code = 'lease-ended' AND accepted_outcome = '')))
 OR (phase = 3 AND opened_at_ms IS NULL AND ended_at_ms IS NULL)`

// CheckEndOpenHold exercises the private writer through one transaction per call.
func CheckEndOpenHold(t *testing.T, end func(holds ...*changehold.Hold) error) {
	t.Helper()

	var a changehold.Hold
	a.UnitID, a.Cause, a.Job, a.Phase = "ws-a", changehold.CauseEndNotConfirmed, "job-a", 1
	a.Operation, a.Token, a.StartedAt = "op-a", 7, time.UnixMilli(1)
	a.OpenedAt, a.OpenCode = time.UnixMilli(firstOpenMs), changehold.OpenRestored
	a, err := a.Release("user:ann", "checked", time.UnixMilli(releaseMs))
	if err != nil {
		t.Fatal(err)
	}
	b := a
	b.Phase, b.Operation, b.Token, b.StartedAt = 2, "op-b", 8, time.UnixMilli(secondStartMs)
	b.OpenedAt, b.OpenCode = time.UnixMilli(secondOpenMs), changehold.OpenLeaseEnded
	checkStaleOpening(t, &a, end)

	// If the first write escapes the rollback, the valid retry will fail.
	stale := b
	stale.Token++
	if err := end(&a, &stale); !errors.Is(err, changehold.ErrChanged) {
		t.Fatalf("stale second hold: %v", err)
	}
	if err := end(&a, &b); err != nil {
		t.Fatalf("release after rollback: %v", err)
	}
	a.EndReason = "changed after release"
	if err := end(&a); !errors.Is(err, changehold.ErrChanged) {
		t.Fatalf("prior end: %v", err)
	}
}

func checkStaleOpening(t *testing.T, a *changehold.Hold, end func(holds ...*changehold.Hold) error) {
	t.Helper()
	for name, alter := range map[string]func(*changehold.Hold){
		"other unit":        func(h *changehold.Hold) { h.UnitID = "ws-b" },
		"job":               func(h *changehold.Hold) { h.Job = "job-b" },
		"phase":             func(h *changehold.Hold) { h.Phase++ },
		"operation":         func(h *changehold.Hold) { h.Operation = "op-b" },
		"other claim token": func(h *changehold.Hold) { h.Token++ },
		"start":             func(h *changehold.Hold) { h.StartedAt = time.UnixMilli(secondStartMs) },
		"opening":           func(h *changehold.Hold) { h.OpenedAt = time.UnixMilli(secondOpenMs) },
		"code":              func(h *changehold.Hold) { h.OpenCode = changehold.OpenLeaseEnded },
		"not opened": func(h *changehold.Hold) {
			h.Phase, h.Operation, h.Token, h.StartedAt = 3, "op-c", 9, time.UnixMilli(firstOpenMs)
		},
	} {
		h := *a
		alter(&h)
		if err := end(&h); !errors.Is(err, changehold.ErrChanged) {
			t.Fatalf("%s: %v", name, err)
		}
	}
	invalid := *a
	invalid.EndKind = changehold.EndConfirmed
	if err := end(&invalid); !errors.Is(err, changehold.ErrInvalidRelease) {
		t.Fatalf("confirmation: %v", err)
	}
	invalid = *a
	invalid.EndedAt = time.UnixMilli(secondStartMs)
	if err := end(&invalid); !errors.Is(err, changehold.ErrInvalidRelease) {
		t.Fatalf("end before opening: %v", err)
	}
}
