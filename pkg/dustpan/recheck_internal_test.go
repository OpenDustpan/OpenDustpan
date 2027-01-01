package dustpan

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/recheck"
	"opendustpan.org/opendustpan/internal/sessionauth"
	"opendustpan.org/opendustpan/pkg/identity"
)

// errNoAnswer is the failure of a store.
var errNoAnswer = errors.New("the store does not answer")

// changingAuthn gives a site administrator at the first lookup, and then what
// change makes of it.
type changingAuthn struct {
	change func(*identity.Principal) error
	calls  int
}

func (a *changingAuthn) AuthenticateToken(context.Context, string) (identity.Principal, error) {
	var p identity.Principal

	p.Subject, p.Admin, p.TemporaryAdministrator = "alice", true, true
	a.calls++

	if a.calls == 1 {
		return p, nil
	}

	err := a.change(&p)

	return p, err
}

// TestTokenRightsThatChangeRefuseTheBody proves that a token that lost a right
// during the body, or that the server cannot look up again, ends the body with a
// refusal.
func TestTokenRightsThatChangeRefuseTheBody(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		change func(*identity.Principal) error
		want   error
	}{
		"nothing": {change: func(*identity.Principal) error { return nil }, want: nil},
		"administrator": {
			change: func(p *identity.Principal) error { p.Admin = false; return nil },
			want:   identity.ErrUnauthenticated,
		},
		"temporary administrator": {
			change: func(p *identity.Principal) error { p.TemporaryAdministrator = false; return nil },
			want:   identity.ErrUnauthenticated,
		},
		"subject": {
			change: func(p *identity.Principal) error { p.Subject = "bob"; return nil },
			want:   identity.ErrUnauthenticated,
		},
		"store error": {change: func(*identity.Principal) error { return errNoAnswer }, want: errNoAnswer},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			c := requestCaller{
				acceptsBasic: nil, authn: &changingAuthn{change: tc.change, calls: 0},
				allow: newTestGate(t, nil), late: noLateRefusalAudit(), jobRoutes: noJobRoutes(),
			}
			r, _ := recheck.Start(
				httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", strings.NewReader("{}")),
				c.recheckHooks(c.late.logger),
			)
			r.Header.Set("Authorization", "Bearer secret")

			if _, err := c.callerForRequest(r.Context(), r); err != nil {
				t.Fatalf("first lookup: %v", err)
			}

			if _, err := io.ReadAll(r.Body); !refusesFor(err, tc.want) {
				t.Errorf("read = %v, want %v", err, tc.want)
			}
		})
	}
}

// TestRefusedSessionEntryIsCounted proves that an entry that the server cannot
// write counts as a failure of the audit log, and that another refusal writes
// no entry here.
func TestRefusedSessionEntryIsCounted(t *testing.T) {
	t.Parallel()

	failures := 0
	a := noLateRefusalAudit()
	a.onFailure = func() { failures++ }

	var check recheck.Check

	a.write(t.Context(), recheck.Refusal{Cause: new(sessionauth.EndedError), Check: check, Failed: false})

	if failures != 1 {
		t.Errorf("failures = %d, want 1", failures)
	}
}

// refusesFor reports whether err is the refusal of a body for want, or nil for a nil
// want.
func refusesFor(err, want error) bool {
	if want == nil {
		return err == nil
	}

	refusal, ok := errors.AsType[*recheck.RefusedError](err)

	return ok && errors.Is(refusal.Cause(), want)
}
