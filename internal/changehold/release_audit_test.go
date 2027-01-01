package changehold_test

import (
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
)

func releaseInput(t *testing.T) changehold.Release {
	t.Helper()

	unit, err := identity.UnitObject("opentofu", "acme", "network")
	if err != nil {
		t.Fatal(err)
	}
	var args audit.OriginArgs
	args.BreakGlass = true
	origin, err := audit.NewOrigin(args)
	if err != nil {
		t.Fatal(err)
	}
	var p identity.Principal
	p.Kind, p.Subject, p.TokenID = identity.KindPerson, "user:al", "tok-1"
	var by audit.Entry
	by.SourceIP, by.UserAgent, by.RequestID = "192.0.2.1", "client", "req-1"
	by.Channel, by.Origin = audit.ChannelAPI, origin

	return changehold.Release{
		Unit: unit.WithUnitID("unit-1"), Fence: namespace.Fence{Namespace: "acme", FailoverVersion: 7},
		Principal: p, Request: changehold.ReleaseRequest{Jobs: []string{jobA}, Reason: "checked resources"}, By: by,
	}
}

func TestReleaseAuditForAllPhases(t *testing.T) {
	t.Parallel()

	in := releaseInput(t)
	in.Request.Jobs = []string{"job-b", jobA}
	// Only the request facts of By can reach the success entry.
	in.By.Subject, in.By.JobID, in.By.ObjectID, in.By.TokenID = "other", "job-c", "unit-2", "tok-2"
	in.By.Action, in.By.Outcome, in.By.Reason, in.By.Hash = "wrong", audit.OutcomeDenied, "wrong", "old"
	in.By.Sequence, in.By.FenceVersion, in.By.PrevHash = 99, 99, "old"
	in.By.Changes = []audit.Change{{Key: "wrong", Old: nil, New: "wrong", Layer: "", TakesEffect: ""}}
	a := changehold.Row{
		Hold:            opened(),
		AcceptedOutcome: "",
		Lease:           changehold.Lease{Token: 0, Until: time.Time{}},
		HasClaim:        false,
	}
	b, second, old := a, a, a
	b.Hold.Job, second.Hold.Phase = "job-b", 2
	old.Hold = released()
	old.Hold.Job = "job-c"

	ends, entry, err := in.Prepare([]changehold.Row{b, old, a, second}, in.Fence, at(5))
	if err != nil {
		t.Fatal(err)
	}
	if len(ends) != 3 {
		t.Fatalf("got %d ends, want 3", len(ends))
	}
	var want audit.Entry
	want.At, want.Namespace, want.Subject, want.TokenID = at(5), "acme", "user:al", "tok-1"
	want.PrincipalKind, want.Action = audit.PrincipalKindPerson, string(identity.ActionUnitWriteForced)
	want.Object, want.ObjectID = "opentofu:acme/network", "unit-1"
	want.Outcome, want.Kind, want.Reason = audit.OutcomeSuccess, audit.KindChange, "checked resources"
	want.SourceIP, want.UserAgent, want.RequestID = "192.0.2.1", "client", "req-1"
	want.Channel, want.Origin = audit.ChannelAPI, in.By.Origin
	want.Changes = []audit.Change{
		{Key: "changeHold", Old: nil, New: "released", Layer: "", TakesEffect: ""},
		{Key: "jobs", Old: nil, New: `["job-a","job-b"]`, Layer: "", TakesEffect: ""},
		{Key: "recoveryFiles", Old: nil, New: "[]", Layer: "", TakesEffect: ""},
	}
	if !reflect.DeepEqual(entry, want) || !slices.Equal(in.Request.Jobs, []string{"job-b", jobA}) {
		t.Fatalf("entry = %+v, want %+v with the request unchanged", entry, want)
	}
	for i := range ends {
		h := &ends[i]
		if h.EndedBy != entry.Subject || h.EndReason != entry.Reason || !h.EndedAt.Equal(entry.At) {
			t.Fatalf("end %d differs from its audit entry", i)
		}
	}
}

func TestReleaseAuditRefusalReturnsNothing(t *testing.T) {
	t.Parallel()

	other, err := identity.UnitObject("opentofu", "other", "network")
	if err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name   string
		change func(r *changehold.Release)
		want   error
	}{
		{"missing subject", func(r *changehold.Release) { r.Principal.Subject = "" }, identity.ErrUnauthenticated},
		{"job", func(r *changehold.Release) { r.Principal.JobID = "job-1" }, identity.ErrDenied},
		{"agent", func(r *changehold.Release) { r.By.Channel = audit.ChannelAgent }, identity.ErrDenied},
		{"other namespace", func(r *changehold.Release) {
			r.Unit = other.WithUnitID("unit-1")
		}, identity.ErrInvalidObject},
		{"different unit", func(r *changehold.Release) { r.Unit = r.Unit.WithUnitID("unit-2") }, changehold.ErrInvalid},
		{"missing ID", func(r *changehold.Release) { r.Unit = r.Unit.WithUnitID("") }, identity.ErrInvalidObject},
		{"stale fence", func(r *changehold.Release) { r.Fence.FailoverVersion-- }, namespace.ErrFenced},
		{"other jobs", func(r *changehold.Release) { r.Request.Jobs[0] = "job-b" }, changehold.ErrChanged},
		{"bad reason", func(r *changehold.Release) { r.Request.Reason = " " }, changehold.ErrInvalidRelease},
		{"invalid entry", func(r *changehold.Release) {
			r.By.UserAgent = strings.Repeat("x", audit.MaxUserAgentLen+1)
		}, audit.ErrInvalidEntry},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			in := releaseInput(t)
			current := in.Fence
			tc.change(&in)
			var row changehold.Row
			row.Hold = opened()
			var none audit.Entry
			ends, entry, err := in.Prepare([]changehold.Row{row}, current, at(5))
			if !errors.Is(err, tc.want) || ends != nil || !reflect.DeepEqual(entry, none) {
				t.Fatalf("release = %+v, %+v, %v, want only %v", ends, entry, err, tc.want)
			}
		})
	}
}
