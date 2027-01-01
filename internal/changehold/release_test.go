package changehold_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/pkg/audit"
)

func TestReleaseRequest(t *testing.T) {
	t.Parallel()

	const checked = "checked the infrastructure"
	one := []string{jobA}
	u := changehold.Unit{Noun: "Workspace", Namespace: "acme", Name: "network", ID: "unit-1"}
	rows := []changehold.Row{
		{Hold: opened(), Lease: changehold.Lease{Token: 0, Until: time.Time{}}, HasClaim: false, AcceptedOutcome: ""},
	}
	for name, req := range map[string]changehold.ReleaseRequest{
		"missing jobs":         {Jobs: nil, Reason: checked},
		"empty job":            {Jobs: []string{jobA, ""}, Reason: checked},
		"padded job":           {Jobs: []string{" job-a"}, Reason: checked},
		"duplicate job":        {Jobs: []string{jobA, jobA}, Reason: checked},
		"hidden job":           {Jobs: []string{"job-\u200ba"}, Reason: checked},
		"invalid job encoding": {Jobs: []string{"job-\xff"}, Reason: checked},
		"missing reason":       {Jobs: one, Reason: ""},
		"blank reason":         {Jobs: one, Reason: "  "},
		"hidden reason":        {Jobs: one, Reason: "a\u200bb"},
		"long reason":          {Jobs: one, Reason: strings.Repeat("ö", audit.MaxReasonLen+1)},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if err := req.Validate(); !errors.Is(err, changehold.ErrInvalidRelease) {
				t.Fatalf("validate: %v", err)
			}
			if err := req.CheckHolds(rows, u, at(5)); !errors.Is(err, changehold.ErrInvalidRelease) {
				t.Fatalf("check in the transaction: %v", err)
			}
		})
	}

	req := changehold.ReleaseRequest{Jobs: one, Reason: strings.Repeat("ö", audit.MaxReasonLen)}
	if err := req.Validate(); err != nil {
		t.Fatalf("reason at the limit: %v", err)
	}
}

func TestReleaseChecksExactJobs(t *testing.T) {
	t.Parallel()

	const jobB = "job-b"
	u := changehold.Unit{Noun: "Stack", Namespace: "acme", Name: "web/prod", ID: "unit-1"}
	one, both := []string{jobA}, []string{jobB, jobA}
	a := changehold.Row{
		Hold:            opened(),
		Lease:           changehold.Lease{Token: token, Until: at(6)},
		HasClaim:        true,
		AcceptedOutcome: "",
	}
	b, second, damaged, wrongUnit := a, a, a, a
	b.Hold.Job, second.Hold.Phase = jobB, 2
	damaged.Hold.OpenCode, wrongUnit.Hold.UnitID = "unknown", "unit-2"
	live := changehold.Row{Hold: running(), Lease: a.Lease, HasClaim: false, AcceptedOutcome: ""}
	expired, lost, missing, ended := live, live, live, a
	expired.Lease.Until = at(5)
	lost.Lease.Token = token + 1
	missing.Lease = changehold.Lease{Token: 0, Until: time.Time{}}
	ended.Hold = released()

	for _, tc := range []struct {
		name string
		jobs []string
		rows []changehold.Row
		want error
	}{
		{"one", one, []changehold.Row{a}, nil},
		{"reversed", both, []changehold.Row{a, b}, nil},
		{"several phases", one, []changehold.Row{a, second}, nil},
		{"expired at database time", one, []changehold.Row{expired}, nil},
		{"new lease token", one, []changehold.Row{lost}, nil},
		{"missing operation", one, []changehold.Row{missing}, nil},
		{"none", one, nil, changehold.ErrNone},
		{"already released", one, []changehold.Row{ended}, changehold.ErrNone},
		{"unseen hold", one, []changehold.Row{a, b}, changehold.ErrChanged},
		{"gone hold", both, []changehold.Row{a}, changehold.ErrChanged},
		{"different job", one, []changehold.Row{b}, changehold.ErrChanged},
		{"still live", one, []changehold.Row{live}, changehold.ErrJobRuns},
		{"live beside open", []string{jobB}, []changehold.Row{b, live}, changehold.ErrJobRuns},
		{"damaged after live", one, []changehold.Row{live, damaged}, changehold.ErrInvalid},
		{"other unit", one, []changehold.Row{a, wrongUnit}, changehold.ErrInvalid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			req := changehold.ReleaseRequest{Jobs: tc.jobs, Reason: "checked"}
			if err := req.CheckHolds(tc.rows, u, at(5)); !errors.Is(err, tc.want) {
				t.Fatalf("check holds: %v, want %v", err, tc.want)
			}
		})
	}
}
