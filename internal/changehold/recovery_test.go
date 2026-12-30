package changehold_test

import (
	"errors"
	"testing"

	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/pkg/workspace"
)

func TestReleaseOpaqueOpening(t *testing.T) {
	t.Parallel()
	in := releaseInput(t)
	var a changehold.Row
	a.Hold = opened()
	a.Hold.OpenCode = "future-code"
	rows := []changehold.Row{a}
	if err := a.Hold.Validate(); !errors.Is(err, changehold.ErrInvalid) {
		t.Fatalf("ordinary read: %v", err)
	}
	ends, _, err := in.Prepare(rows, in.Fence, at(5))
	if err != nil || len(ends) != 1 {
		t.Fatalf("release: %v", err)
	}
	end := ends[0]
	if end.OpenCode != a.Hold.OpenCode || end.EndedBy != in.Principal.Subject || end.Validate() != nil ||
		end.ValidateRelease() != nil {
		t.Fatalf("invalid recovered history: %+v", end)
	}
	end.EndedBy = "bad\u200bactor"
	if end.Validate() == nil {
		t.Fatal("read an invalid recovered release")
	}
}

func TestRefuseOpaqueOpening(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(*changehold.Row){
		"job":             func(r *changehold.Row) { r.Hold.Job = "job-../x" },
		"other operation": func(r *changehold.Row) { r.Hold.Operation = "wrong" },
		"operation":       func(r *changehold.Row) { r.Hold.Operation = "" },
		"unit":            func(r *changehold.Row) { r.Hold.UnitID = "unit-other" },
		"claim":           func(r *changehold.Row) { r.HasClaim = true },
		"cause":           func(r *changehold.Row) { r.Hold.Cause = "another-cause" },
		"missing token":   func(r *changehold.Row) { r.Hold.Token = 0 },
		"future":          func(r *changehold.Row) { r.Hold.OpenedAt = at(6) },
		"before start":    func(r *changehold.Row) { r.Hold.StartedAt = at(4) },
		"partial end":     func(r *changehold.Row) { r.Hold.EndedBy = "user:other" },
		"hidden":          func(r *changehold.Row) { r.Hold.OpenCode = "bad\u200bcode" },
		"result":          func(r *changehold.Row) { r.AcceptedOutcome = "invented" },
		"new writer":      func(r *changehold.Row) { r.Lease.Token = token + 1; r.Lease.Until = at(6) },
		"partial lease":   func(r *changehold.Row) { r.Lease.Until = at(6) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			in := releaseInput(t)
			var row changehold.Row
			row.Hold = opened()
			row.Hold.OpenCode = "future-code"
			change(&row)
			in.Request.Jobs = []string{row.Hold.Job}
			ends, _, err := in.Prepare([]changehold.Row{row}, in.Fence, at(5))
			if err == nil || len(ends) != 0 {
				t.Fatalf("unsafe recovery: %+v %v", ends, err)
			}
		})
	}
}

func TestOpaqueOpeningWithUnopenedSibling(t *testing.T) {
	t.Parallel()
	var opaque, pending changehold.Row
	opaque.Hold = opened()
	opaque.Hold.OpenCode = "future-code"
	pending.Hold = running()
	pending.Hold.Phase, pending.Hold.Operation = 2, "op-2"
	expired, replaced, live := pending, pending, pending
	expired.Lease = changehold.Lease{Token: token, Until: at(5)}
	replaced.Lease = changehold.Lease{Token: token + 1, Until: at(6)}
	live.Lease = changehold.Lease{Token: token, Until: at(6)}
	live.Hold.Job = "job-b"
	bad, unseen := opaque, pending
	bad.Hold.Token = 0
	unseen.Hold.Job = "job-b"

	for _, tc := range []struct {
		name string
		rows []changehold.Row
		want error
	}{
		{"live outside preview", []changehold.Row{opaque, live}, changehold.ErrJobRuns},
		{"live first", []changehold.Row{live, opaque}, changehold.ErrJobRuns},
		{"expired", []changehold.Row{opaque, expired}, changehold.ErrOpeningPending},
		{"replaced", []changehold.Row{replaced, opaque}, changehold.ErrOpeningPending},
		{"missing", []changehold.Row{opaque, pending}, changehold.ErrOpeningPending},
		{"unseen before pending", []changehold.Row{opaque, unseen}, changehold.ErrChanged},
		{"corrupt after live", []changehold.Row{live, bad}, changehold.ErrInvalid},
		{"corrupt after pending", []changehold.Row{pending, bad}, changehold.ErrInvalid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			in := releaseInput(t)
			var w workspace.Workspace
			w.ID = workspace.ID(in.Unit.UnitID())
			if err := in.Request.CheckWorkspaceLock(&w, tc.rows, at(5)); !errors.Is(err, tc.want) {
				t.Fatalf("workspace preflight: %v, want %v", err, tc.want)
			}
			ends, entry, err := in.Prepare(tc.rows, in.Fence, at(5))
			if !errors.Is(err, tc.want) || ends != nil || entry.Action != "" {
				t.Fatalf("release returned %v, %q, %v, want no release and %v", ends, entry.Action, err, tc.want)
			}
		})
	}
}
