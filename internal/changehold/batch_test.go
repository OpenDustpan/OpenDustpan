package changehold_test

import (
	"errors"
	"slices"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/changehold"
)

func TestPrepareAllOpenPhases(t *testing.T) {
	t.Parallel()

	const person = "user:ann"
	u := changehold.Unit{ID: "unit-1", Noun: "Workspace", Namespace: "acme", Name: "prod"}
	req := changehold.ReleaseRequest{Jobs: []string{"job-b", jobA}, Reason: "checked both jobs"}
	a := changehold.Row{
		Hold: opened(), AcceptedOutcome: "failed", Lease: changehold.Lease{Token: token, Until: at(9)}, HasClaim: false,
	}
	b, second, old, done := a, a, a, a
	b.Hold.Job, b.Hold.OpenCode, b.AcceptedOutcome = "job-b", changehold.OpenRestored, ""
	second.Hold.Phase, second.Hold.OpenedAt = 2, at(5)
	old.Hold, done.Hold = released(), confirmed()
	old.Hold.Phase, done.Hold.Job = 0, "job-c"
	rows := []changehold.Row{old, a, b, done, second}
	before := slices.Clone(rows)

	got, err := req.Prepare(rows, u, person, at(5))
	if err != nil {
		t.Fatal(err)
	}
	want := []changehold.Hold{a.Hold, b.Hold, second.Hold}
	for i := range want {
		want[i].EndedAt, want[i].EndKind = at(5), changehold.EndReleased
		want[i].EndedBy, want[i].EndReason = person, req.Reason
	}
	if !slices.Equal(got, want) {
		t.Fatalf("prepared holds = %+v, want %+v", got, want)
	}
	if !slices.Equal(before, rows) {
		t.Fatal("preparing the release changed the input rows")
	}
}

func TestPrepareReturnsNoPartialRelease(t *testing.T) {
	t.Parallel()

	u := changehold.Unit{ID: "unit-1", Noun: "Stack", Namespace: "acme", Name: "prod"}
	a := changehold.Row{
		Hold: opened(), AcceptedOutcome: "", Lease: changehold.Lease{Token: 0, Until: time.Time{}}, HasClaim: false,
	}
	missing := a
	missing.Hold, missing.Hold.Phase = running(), 2
	expired, replaced, live := missing, missing, missing
	expired.Lease = changehold.Lease{Token: token, Until: at(5)}
	replaced.Lease = changehold.Lease{Token: token + 1, Until: at(6)}
	live.Lease = changehold.Lease{Token: token, Until: at(6)}
	unseen, future, damaged, foreign, ended := a, a, a, a, a
	unseen.Hold.Job, foreign.Hold.UnitID = "job-b", "unit-2"
	future.Hold.Phase, future.Hold.OpenedAt = 2, at(6)
	damaged.Hold.Phase, damaged.Hold.OpenCode = 2, "unknown"
	ended.Hold = released()

	for _, tc := range []struct {
		name string
		rows []changehold.Row
		want error
	}{
		{"expired at database time", []changehold.Row{a, expired}, changehold.ErrOpeningPending},
		{"replaced lease", []changehold.Row{a, replaced}, changehold.ErrOpeningPending},
		{"operation missing", []changehold.Row{a, missing}, changehold.ErrOpeningPending},
		{"live", []changehold.Row{a, live}, changehold.ErrJobRuns},
		{"unseen before pending", []changehold.Row{a, missing, unseen}, changehold.ErrChanged},
		{"damage before pending", []changehold.Row{missing, damaged}, changehold.ErrInvalid},
		{"foreign unit", []changehold.Row{a, foreign}, changehold.ErrInvalid},
		{"later opening", []changehold.Row{a, future}, changehold.ErrInvalidRelease},
		{"none left", []changehold.Row{ended}, changehold.ErrNone},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			req := changehold.ReleaseRequest{Jobs: []string{jobA}, Reason: "checked"}
			before := slices.Clone(tc.rows)
			got, err := req.Prepare(tc.rows, u, "user:ann", at(5))
			if !errors.Is(err, tc.want) || got != nil {
				t.Fatalf("prepared holds = %+v, %v, want no updates and %v", got, err, tc.want)
			}
			if !slices.Equal(before, tc.rows) {
				t.Fatal("a refused release changed the input rows")
			}
		})
	}
}
