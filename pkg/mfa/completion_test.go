package mfa_test

import (
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/mfa"
	"opendustpan.org/opendustpan/pkg/session"
)

func completionParts() (session.Session, session.Digest, audit.Entry) {
	now := time.Date(2026, time.November, 25, 9, 0, 0, 0, time.UTC)

	s := session.Session{
		CreatedAt:   now,
		LastSeenAt:  now,
		AuthTime:    now,
		EndedAt:     time.Time{},
		ID:          "ses-1",
		PrincipalID: "prn-1",
		Provider:    "password",
		EndReason:   "",
		SourceIP:    "192.0.2.1",
		UserAgent:   "agent",
		Generation:  0,
	}

	var e audit.Entry

	e.Action = "person:sign-in"
	e.Namespace = audit.ServerScope
	e.Subject = "prn-1"

	return s, session.Digest{1}, e
}

// TestNewCompletion sends the three hostile values to the one constructor of
// a completion, and checks that a valid value gives back its three parts.
func TestNewCompletion(t *testing.T) {
	t.Parallel()

	cases := []struct {
		change func(s *session.Session, d *session.Digest, e *audit.Entry)
		name   string
	}{
		{name: "zero session ID", change: func(s *session.Session, _ *session.Digest, _ *audit.Entry) { s.ID = "" }},
		{
			name:   "zero digest",
			change: func(_ *session.Session, d *session.Digest, _ *audit.Entry) { *d = session.Digest{} },
		},
		{
			name:   "entry with no action",
			change: func(_ *session.Session, _ *session.Digest, e *audit.Entry) { e.Action = "" },
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()

			s, d, e := completionParts()
			c.change(&s, &d, &e)

			got, err := mfa.NewCompletion(s, d, e)
			if !errors.Is(err, mfa.ErrInvalid) {
				t.Fatalf("err = %v, want ErrInvalid", err)
			}

			if got.Session().ID != "" || got.Entry().Action != "" {
				t.Fatalf("a refused value is not the zero completion: %+v", got)
			}
		})
	}

	t.Run("valid value", func(t *testing.T) {
		t.Parallel()

		s, d, e := completionParts()

		c, err := mfa.NewCompletion(s, d, e)
		if err != nil {
			t.Fatalf("a valid completion: %v", err)
		}

		if c.Session().ID != s.ID || c.Session().PrincipalID != s.PrincipalID || c.Digest() != d ||
			c.Entry().Action != e.Action {
			t.Fatalf("the accessors give %+v %v %+v, want %+v %v %+v", c.Session(), c.Digest(), c.Entry(), s, d, e)
		}
	})
}

// TestCompletionValidate checks that Validate refuses the zero value, which
// a store can get without NewCompletion, and accepts a value that
// NewCompletion made. TestNewCompletion reaches each rule of Validate.
func TestCompletionValidate(t *testing.T) {
	t.Parallel()

	if err := (mfa.Completion{}).Validate(); !errors.Is(err, mfa.ErrInvalid) {
		t.Fatalf("the zero completion: err = %v, want ErrInvalid", err)
	}

	s, d, e := completionParts()

	c, err := mfa.NewCompletion(s, d, e)
	if err != nil {
		t.Fatalf("a valid completion: %v", err)
	}

	if err := c.Validate(); err != nil {
		t.Fatalf("a completion of NewCompletion: err = %v, want nil", err)
	}
}
