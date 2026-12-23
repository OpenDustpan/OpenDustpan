package mfasvc_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"

	"opendustpan.org/opendustpan/internal/authgate"
	"opendustpan.org/opendustpan/internal/mfasvc"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/mfa"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/session"
)

var errDown = errors.New("the store is down")

// recordedClears is a FactorLocks that keeps its clears and answers err to
// them. The store does the rest.
type recordedClears struct {
	mfasvc.FactorLocks

	mu    sync.Mutex
	err   error
	calls []string
}

func (r *recordedClears) ClearNameFailures(_ context.Context, scope, name, sub string) error {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.calls = append(r.calls, scope+" "+name+" "+sub)

	return r.err
}

// taken returns the sorted calls so far.
func (r *recordedClears) taken() []string {
	r.mu.Lock()
	defer r.mu.Unlock()

	return slices.Sorted(slices.Values(r.calls))
}

// TestSecondFactorClearsTheCountsLast checks that the counts of the password
// stay while the sign-in is pending and after a wrong factor, and that the
// session clears them. A failed clear changes nothing for the person.
func TestSecondFactorClearsTheCountsLast(t *testing.T) {
	t.Parallel()

	for name, clearErr := range map[string]error{"cleared": nil, "clear fails": errDown} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			g := newGateFixture(t)
			locks := &recordedClears{FactorLocks: g.cfg.Locks, mu: sync.Mutex{}, err: clearErr, calls: nil}
			g.cfg.Locks = locks
			g.rebuild(t)

			f := g.first(t, alice)
			f.Counts = []session.FailureCount{{Name: "digest", Source: "192.0.2.0/24"}, {Name: "", Source: "x"}}

			p, err := g.gate.Begin(t.Context(), g.entryBase(), f)
			if err != nil {
				t.Fatalf("begin: %v", err)
			}

			g.wantRefused(t, "wrong code", p.Cookie, mfasvc.SecondFactorRecoveryCode, "wrong")

			if got := locks.taken(); len(got) != 0 {
				t.Fatalf("counts cleared before the session: %v", got)
			}

			if _, err := g.answer(t, p.Cookie, mfasvc.SecondFactorTOTP, g.code()); err != nil {
				t.Fatalf("good code: %v", err)
			}

			want := []string{
				authgate.ScopeFactor + " " + alice + " ",
				authgate.ScopePassword + " digest 192.0.2.0/24",
				authgate.ScopePasswordName + " digest ",
			}
			slices.Sort(want)

			if got := locks.taken(); !slices.Equal(got, want) {
				t.Errorf("cleared %q, want %q", got, want)
			}
		})
	}
}

// failingAudit refuses each append.
type failingAudit struct{}

func (failingAudit) AppendServer(context.Context, audit.Entry) (audit.Entry, error) {
	return audit.Entry{}, errDown
}

// TestRefusalStaysWithNoAuditLog gives the gate steps that it refuses, while the
// audit log takes no entry. Each step still gives no session and an error.
func TestRefusalStaysWithNoAuditLog(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		method mfasvc.SecondFactor
		code   string
		cookie string
	}{
		"wrong code":         {method: mfasvc.SecondFactorTOTP, code: "", cookie: ""},
		"long recovery code": {method: mfasvc.SecondFactorRecoveryCode, code: strings.Repeat("a", 65), cookie: ""},
		"wrong cookie":       {method: mfasvc.SecondFactorTOTP, code: "123456", cookie: "not-a-cookie"},
		"unknown method":     {method: "sms", code: "123456", cookie: ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			g := newGateFixture(t)

			cookie, code := tc.cookie, tc.code
			if cookie == "" {
				cookie = g.pending(t)
			}

			if code == "" {
				code = g.wrongCode()
			}

			g.cfg.Audit = failingAudit{}
			g.rebuild(t)

			sess, err := g.answer(t, cookie, tc.method, code)
			if !errors.Is(err, mfasvc.ErrSecondFactorFailed) || !errors.Is(err, errDown) || sess.ID != "" {
				t.Errorf("session %q, err = %v; want the refusal, the append error and no session", sess.ID, err)
			}

			if _, err := g.gate.PasskeyOptions(t.Context(), g.entryBase(), "not-a-cookie", freeStart); err == nil {
				t.Error("passkey options with a wrong cookie and no audit log passed")
			}
		})
	}
}

// TestPendingSignInHasAnEntry checks the record of a correct password that
// waits for its factor, and that no pending cookie exists without the record.
func TestPendingSignInHasAnEntry(t *testing.T) {
	t.Parallel()

	g := newGateFixture(t)
	g.pending(t)

	entries := g.entries(t, mfasvc.ActionSecondFactorAsked)
	if len(entries) != 1 || entries[0].Outcome != audit.OutcomeSuccess || entries[0].Object != principal.Ref(alice) {
		t.Fatalf("entries = %+v, want one entry of alice", entries)
	}

	g.cfg.Audit = failingAudit{}
	g.rebuild(t)

	p, err := g.gate.Begin(t.Context(), g.entryBase(), g.first(t, alice))
	if !errors.Is(err, mfa.ErrUnavailable) || p.Needed || p.Cookie != "" {
		t.Errorf("with no audit log: needed %t, cookie %t, %v; want ErrUnavailable", p.Needed, p.Cookie != "", err)
	}
}
