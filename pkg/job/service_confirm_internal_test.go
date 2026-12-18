package job

import (
	"errors"
	"testing"
	"time"
)

// TestCheckConfirmationRefusesAnotherPerson sends a confirmation of a person
// who did not start the job directly to checkConfirmation, as if Confirm did
// not check the requester first. Each other check of the confirmation passes:
// the policy counts every subject, the step is fresh and the job has no plan
// phase before the gate.
func TestCheckConfirmationRefusesAnotherPerson(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		subject   string
		startedBy string
	}{
		{"another person", "carol", "alice"},
		{"no starter", "carol", ""},
		{"no starter and a caller with no subject", "", ""},
	}

	now := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			s := new(service)

			var j Job
			j.StartedBy = tc.startedBy

			var a Actor
			a.Principal.Subject = tc.subject
			a.ConfirmAuth = ConfirmAuthMFA
			a.AuthAt = now.Add(-time.Minute)

			var ap Approval
			ap.At = now

			var plan PlanBinding

			err := s.checkConfirmation(&j, a, &ap, plan)
			if !errors.Is(err, ErrNotRequester) {
				t.Fatalf("checkConfirmation = %v, want ErrNotRequester", err)
			}
		})
	}
}
