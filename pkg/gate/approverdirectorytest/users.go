package approverdirectorytest

import (
	"errors"
	"testing"

	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/principal"
)

// serviceSubject is the service principal of the cases.
const serviceSubject = "deploy-bot"

// RunUsers checks the subject lookup used when saving named approvers.
func RunUsers(t *testing.T, newFixture Factory) {
	t.Helper()
	t.Run("resolve approvers by exact subject", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t)
		f.Group(t, "platform")
		for _, tt := range []struct {
			subject string
			kind    principal.Kind
		}{{"alice", principal.KindPerson}, {serviceSubject, principal.KindService}, {"ci-workload", principal.KindWorkload}} {
			id := f.Member(t, "platform", tt.subject, tt.kind, false)
			want := gate.UserRef{ID: id, Name: tt.subject, Person: tt.kind == principal.KindPerson}
			got, err := f.Users.ResolveUser(t.Context(), tt.subject)
			if err != nil || got != want {
				t.Errorf("ResolveUser(%q) = %+v, %v, want %+v", tt.subject, got, err, want)
			}
		}
		f.Member(t, "platform", "disabled", principal.KindPerson, true)
		f.Member(t, "platform", principal.AgentSubject, principal.KindAgent, false)
		for _, name := range []string{"ALICE", "ali", "missing", "disabled", principal.AgentSubject} {
			if _, err := f.Users.ResolveUser(t.Context(), name); !errors.Is(err, gate.ErrNotFound) {
				t.Errorf("ResolveUser(%q) = %v, want ErrNotFound", name, err)
			}
		}
	})
	t.Run("resolve machines by exact ID", func(t *testing.T) {
		t.Parallel()
		runMachines(t, newFixture(t))
	})
}

// runMachines checks the lookup of a machine approver. Only the exact stable ID
// of an enabled person or service principal matches.
func runMachines(t *testing.T, f Fixture) {
	t.Helper()
	f.Group(t, "platform")

	person := f.Member(t, "platform", "alice", principal.KindPerson, false)
	service := f.Member(t, "platform", serviceSubject, principal.KindService, false)

	for _, want := range []gate.UserRef{
		{ID: person, Name: "alice", Person: true},
		{ID: service, Name: serviceSubject, Person: false},
	} {
		got, err := f.Users.ResolveMachine(t.Context(), want.ID)
		if err != nil || got != want {
			t.Errorf("ResolveMachine(%q) = %+v, %v, want %+v", want.ID, got, err, want)
		}
	}

	for name, id := range map[string]string{
		"empty":       "",
		"name":        serviceSubject,
		"unknown":     "prn-doesnotexist00000000",
		"part":        service[:len(service)-1],
		"workload":    f.Member(t, "platform", "ci-workload", principal.KindWorkload, false),
		"agent":       f.Member(t, "platform", principal.AgentSubject, principal.KindAgent, false),
		"disabled":    f.Member(t, "platform", "disabled", principal.KindService, true),
		"SQL text":    "prn-' OR 1=1 --",
		"white space": " " + service,
	} {
		if _, err := f.Users.ResolveMachine(t.Context(), id); !errors.Is(err, gate.ErrNotFound) {
			t.Errorf("ResolveMachine of the %s = %v, want ErrNotFound", name, err)
		}
	}
}
