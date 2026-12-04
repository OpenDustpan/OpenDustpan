package mfa_test

import (
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/mfa"
	"opendustpan.org/opendustpan/pkg/session"
)

func TestNewCompletion(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, time.November, 1, 9, 0, 0, 0, time.UTC)

	var s session.Session
	s.ID = "ses-1"
	s.PrincipalID = "prn-1"
	s.CreatedAt = now

	sd := session.Digest{1, 2, 3}

	var e audit.Entry
	e.Action = "caller:manage-sign-in"
	e.Object = "pending:psi-1"

	t.Run("zero session ID", func(t *testing.T) {
		t.Parallel()
		bad := s
		bad.ID = ""

		if _, err := mfa.NewCompletion(bad, sd, e); !errors.Is(err, mfa.ErrInvalid) {
			t.Fatalf("zero session ID: err = %v, want ErrInvalid", err)
		}
	})

	t.Run("zero digest", func(t *testing.T) {
		t.Parallel()

		if _, err := mfa.NewCompletion(s, session.Digest{}, e); !errors.Is(err, mfa.ErrInvalid) {
			t.Fatalf("zero digest: err = %v, want ErrInvalid", err)
		}
	})

	t.Run("entry with no action", func(t *testing.T) {
		t.Parallel()

		noAction := e
		noAction.Action = ""

		if _, err := mfa.NewCompletion(s, sd, noAction); !errors.Is(err, mfa.ErrInvalid) {
			t.Fatalf("entry with no action: err = %v, want ErrInvalid", err)
		}
	})

	t.Run("valid value gives back its three parts", func(t *testing.T) {
		t.Parallel()

		c, err := mfa.NewCompletion(s, sd, e)
		if err != nil {
			t.Fatalf("new completion: %v", err)
		}

		if got := c.Session(); got != s {
			t.Fatalf("session = %+v, want %+v", got, s)
		}
		if got := c.Digest(); got != sd {
			t.Fatalf("digest = %v, want %v", got, sd)
		}
		if got := c.Entry(); got.Action != e.Action || got.Object != e.Object {
			t.Fatalf("entry = %+v, want action %q and object %q", got, e.Action, e.Object)
		}
	})
}
