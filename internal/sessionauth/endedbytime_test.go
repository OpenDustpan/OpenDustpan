package sessionauth_test

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"testing"

	"opendustpan.org/opendustpan/internal/sessionauth"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/session"
)

// TestEndedByTime proves that a session that ended by time authenticates nobody,
// and that an owner that no session can act as gets the plain refusal. Only the
// refusal of a dev person calls the audit hook.
func TestEndedByTime(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		subject string
		want    bool
	}{
		{subject: "corp:alice", want: true},
		{subject: "dev:admin", want: false},
		{subject: "housekeeping:token-sweep", want: false},
		{subject: "system:namespace-service:acme", want: false},
	} {
		var refused []string

		sessions := &fakeSessions{
			err: session.EndedByTimeError{
				Subject: tc.subject,
				Status:  session.StatusIdle,
			},
			match: aliceMatch(),
			entry: noEntry(), signOut: false,
			calls: 0,
		}

		c, err := sessionauth.New(sessions, []string{consoleOrigin}, sessionauth.RefuseDevSubjects(),
			sessionauth.OnDevRefused(func(_ context.Context, subject string) { refused = append(refused, subject) }))
		if err != nil {
			t.Fatalf("new checker: %v", err)
		}

		p, caller, err := c.Authenticate(request(t, http.MethodGet, newSecret(t).Reveal(), nil))
		if !errors.Is(err, identity.ErrUnauthenticated) || p.Subject != "" || caller.Match.Session.ID != "" {
			t.Fatalf("%s: principal %q, session %q, %v; want none and ErrUnauthenticated", tc.subject, p.Subject,
				caller.Match.Session.ID, err)
		}

		if got := errors.Is(err, sessionauth.ErrEndedByTime); got != tc.want {
			t.Errorf("%s: ended by time = %t, want %t", tc.subject, got, tc.want)
		}

		var wantRefused []string
		if tc.subject == "dev:admin" {
			wantRefused = []string{tc.subject}
		}

		if !slices.Equal(refused, wantRefused) {
			t.Errorf("%s: calls of the audit hook = %q", tc.subject, refused)
		}
	}
}
