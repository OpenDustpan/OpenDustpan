package job

import (
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/identity"
)

// TestWindowGuardsAlone sends hostile input directly to checkWindows, as if
// checkApprover had not refused it.
func TestWindowGuardsAlone(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC)

	var g Gate
	g.Name, g.Approvals, g.FreshAuth = "default", 1, gate.FreshAuth{Set: true, Seconds: 300}

	for _, tc := range []struct {
		name  string
		names string
		edit  func(*Actor)
		want  error
	}{
		{"a person", "default", func(*Actor) {}, nil},
		{"an agent with the step of a person", "default", func(a *Actor) { a.Agent = "dusty" }, ErrStepWindow},
		{"an access token", "default", func(a *Actor) {
			a.Principal.Credential = identity.CredentialAccessToken
		}, ErrStepWindow},
		{"a token ID", "default", func(a *Actor) { a.Principal.TokenID = "tok-1" }, ErrStepWindow},
		{"a service principal", "default", func(a *Actor) { a.Principal.Kind = identity.KindService }, ErrStepWindow},
		{"an unknown gate", "other", func(*Actor) {}, ErrStepWindow},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var a Actor
			a.Principal.Kind, a.Principal.Credential = identity.KindPerson, identity.CredentialSession
			a.ConfirmAuth, a.AuthAt = ConfirmAuthMFA, now
			tc.edit(&a)

			var ap Approval
			ap.For, ap.At = []string{tc.names}, now

			err := checkWindows(a, &ap, waiting{gates: []Gate{g}, freshRequired: true})
			if !errors.Is(err, tc.want) {
				t.Fatalf("checkWindows = %v, want %v", err, tc.want)
			}
		})
	}
}
