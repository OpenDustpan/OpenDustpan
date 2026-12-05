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

	noID := s
	noID.ID = ""

	noAction := e
	noAction.Action = ""

	rejections := []struct {
		name    string
		session session.Session
		digest  session.Digest
		entry   audit.Entry
	}{
		{name: "zero session ID", session: noID, digest: sd, entry: e},
		{name: "zero digest", session: s, digest: session.Digest{}, entry: e},
		{name: "entry with no action", session: s, digest: sd, entry: noAction},
	}

	for i := range rejections {
		r := rejections[i]

		t.Run(r.name, func(t *testing.T) {
			t.Parallel()

			if _, err := mfa.NewCompletion(r.session, r.digest, r.entry); !errors.Is(err, mfa.ErrInvalid) {
				t.Fatalf("%s: err = %v, want ErrInvalid", r.name, err)
			}
		})
	}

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
