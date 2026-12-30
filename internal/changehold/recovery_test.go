package changehold_test

import (
	"errors"
	"testing"

	"opendustpan.org/opendustpan/internal/changehold"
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
