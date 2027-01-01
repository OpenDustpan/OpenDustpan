package sessionauth_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/recheck"
	"opendustpan.org/opendustpan/internal/sessionauth"
	"opendustpan.org/opendustpan/pkg/session"
)

// endingSessions lets each request pass and answers err to its second check.
type endingSessions struct {
	*fakeSessions

	err   error
	again int
}

func (s *endingSessions) AuthenticateAgain(context.Context, session.Secret) (session.Match, error) {
	s.again++

	return s.match, s.err
}

// secondCheck runs the two checks of one request, whose second one answers end. It
// returns the sessions, the refusals and the error of the read of the body.
func secondCheck(t *testing.T, end error) (*endingSessions, []recheck.Refusal, error) {
	t.Helper()

	first := &fakeSessions{err: nil, match: glassMatch(true), entry: noEntry(), signOut: false, calls: 0}
	f := &endingSessions{fakeSessions: first, err: end, again: 0}

	c, err := sessionauth.New(f, nil)
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	var refusals []recheck.Refusal

	r := request(t, http.MethodGet, newSecret(t).Reveal(), nil)
	r.Body = io.NopCloser(strings.NewReader("body"))
	r, _ = recheck.Start(r, recheck.Hooks{
		Answer:  func(context.Context, http.ResponseWriter, error) {},
		Refused: func(_ context.Context, refusal recheck.Refusal) { refusals = append(refusals, refusal) },
	})

	if _, _, err = c.Authenticate(r); err != nil {
		t.Fatalf("Authenticate() = %v", err)
	}

	if _, err = io.ReadAll(r.Body); err != nil {
		return f, refusals, fmt.Errorf("read the body: %w", err)
	}

	return f, refusals, nil
}

// TestSecondCheckWritesNoRequestEntry proves that the check after the body asks the
// session service for the check with no entry, so that one request of a break-glass
// session has one entry.
func TestSecondCheckWritesNoRequestEntry(t *testing.T) {
	t.Parallel()

	f, refusals, err := secondCheck(t, nil)
	if err != nil || f.calls != 1 || f.again != 1 || len(refusals) != 0 {
		t.Errorf("read = %v with %d first and %d second checks, refusals %+v; want one of each and no refusal",
			err, f.calls, f.again, refusals)
	}
}

// TestSecondCheckOfAnEndedSession proves that a session that ended is an EndedError.
func TestSecondCheckOfAnEndedSession(t *testing.T) {
	t.Parallel()

	_, refusals, err := secondCheck(t, session.ErrUnauthenticated)
	if !errors.Is(err, recheck.ErrRefused) || len(refusals) != 1 ||
		refusals[0].Check.Action != session.ActionAuthenticate {
		t.Fatalf("read = %v, refusals = %+v, want one of the session", err, refusals)
	}

	if _, ok := errors.AsType[*sessionauth.EndedError](refusals[0].Cause); !ok {
		t.Errorf("cause = %v, want an EndedError", refusals[0].Cause)
	}
}
