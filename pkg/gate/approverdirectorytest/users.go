package approverdirectorytest

import (
	"errors"
	"testing"

	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/principal"
)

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
		}{{"alice", principal.KindPerson}, {"deploy-bot", principal.KindService}, {"ci-workload", principal.KindWorkload}} {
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
}
