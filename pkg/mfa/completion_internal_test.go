package mfa

import (
	"errors"
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/session"
)

// TestCompletionValidateRefusesHostileFields sends each hostile field straight
// to Completion.Validate, as if NewCompletion had not refused it. A store calls
// Validate on each completion, so each case must be ErrInvalid.
func TestCompletionValidateRefusesHostileFields(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name   string
		change func(s *session.Session, d *session.Digest, e *audit.Entry)
	}{
		{name: "no session ID", change: func(s *session.Session, _ *session.Digest, _ *audit.Entry) { s.ID = "" }},
		{
			name:   "zero digest",
			change: func(_ *session.Session, d *session.Digest, _ *audit.Entry) { *d = session.Digest{} },
		},
		{
			name:   "entry with no action",
			change: func(_ *session.Session, _ *session.Digest, e *audit.Entry) { e.Action = "" },
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var (
				s session.Session
				d session.Digest
				e audit.Entry
			)

			s.ID = "ses-1"
			d[0] = 1
			e.Action = "sign_in"
			tc.change(&s, &d, &e)

			c := Completion{session: &s, entry: &e, digest: d}

			if err := c.Validate(); !errors.Is(err, ErrInvalid) {
				t.Fatalf("Validate() = %v, want ErrInvalid", err)
			}
		})
	}
}
