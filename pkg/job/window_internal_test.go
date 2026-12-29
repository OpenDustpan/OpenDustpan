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
		agent AgentRef
		names string
		want  error
	}{
		{"a person", "", "default", nil},
		{"an agent with the step of a person", "dusty", "default", ErrStepWindow},
		{"an unknown gate", "", "other", ErrStepWindow},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var a Actor
			a.Principal.Kind, a.Principal.Credential = identity.KindPerson, identity.CredentialSession
			a.Agent, a.ConfirmAuth, a.AuthAt = tc.agent, ConfirmAuthMFA, now

			var ap Approval
			ap.For, ap.At = []string{tc.names}, now

			err := checkWindows(a, &ap, waiting{gates: []Gate{g}, freshRequired: true})
			if !errors.Is(err, tc.want) {
				t.Fatalf("checkWindows = %v, want %v", err, tc.want)
			}
		})
	}
}
