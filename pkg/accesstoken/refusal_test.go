package accesstoken_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/accesstoken"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
)

// errStoreDown is the error of a store double that fails.
var errStoreDown = errors.New("store down")

// lookupStore wraps the store of a fixture. It counts the digest lookups and
// can change the answer of one.
type lookupStore struct {
	accesstoken.Store

	err    error
	mutate func(accesstoken.Match) accesstoken.Match
	// matchErr comes with the match of the store, as for a deleted owner.
	matchErr error
	// rotated records the replacement of each rotation that reached the store.
	rotated []accesstoken.Replacement
	calls   atomic.Int64
}

// forgingStore answers a record with another digest than the lookup digest.
func forgingStore() *lookupStore {
	return &lookupStore{
		Store: nil, err: nil, matchErr: nil, rotated: nil, calls: atomic.Int64{},
		mutate: func(m accesstoken.Match) accesstoken.Match {
			m.Digest[0] ^= 0xff

			return m
		},
	}
}

// failingStore answers err for every lookup.
func failingStore(err error) *lookupStore {
	return &lookupStore{Store: nil, err: err, mutate: nil, matchErr: nil, rotated: nil, calls: atomic.Int64{}}
}

func (l *lookupStore) GetTokenByDigest(ctx context.Context, d accesstoken.Digest) (accesstoken.Match, error) {
	l.calls.Add(1)

	if l.err != nil {
		return accesstoken.Match{}, l.err
	}

	m, err := l.Store.GetTokenByDigest(ctx, d)
	if err != nil {
		return m, err
	}

	if l.mutate != nil {
		m = l.mutate(m)
	}

	return m, l.matchErr
}

// RotateToken records r and passes it to the store.
func (l *lookupStore) RotateToken(
	ctx context.Context, r accesstoken.Replacement, e audit.Entry, check accesstoken.IssueCheck,
) error {
	l.rotated = append(l.rotated, r)

	return l.Store.RotateToken(ctx, r, e, check)
}

// serviceWithLookup returns a service over the store of f with the lookup of l.
func serviceWithLookup(t *testing.T, f *fixture, l *lookupStore) *accesstoken.Service {
	t.Helper()

	l.Store = f.store

	svc, err := accesstoken.NewService(accesstoken.Config{
		Makers:     nil,
		TempAdmins: nil,
		Store:      l,
		Principals: f.store,
		Audit:      f.store,
		Guard:      noStepGuard(t),
		Authorizer: nil,
		Reach: access.ReachConfig{
			Settings: nil,
			Grants:   nil, Roles: nil, Callers: nil, Principals: nil, Collections: nil, Units: nil, Now: f.clock.Now,
		},
		Logger: nil, Now: f.clock.Now, NewID: nil,
	})
	if err != nil {
		t.Fatalf("token service: %v", err)
	}

	return svc
}

// TestAuthenticateRefusesDisabledToken proves that a token that the
// inactivity sweep disabled does not authenticate.
func TestAuthenticateRefusesDisabledToken(t *testing.T) {
	t.Parallel()

	f := newFixtureAt(t, nil, sweepStart())
	ctx := t.Context()

	tok, secret := f.createLong(t, f.service, "idle")

	f.clock.Advance(accesstoken.DefaultInactivity + time.Hour)

	if _, err := f.svc.SweepInactive(ctx, caller()); err != nil {
		t.Fatalf("sweep: %v", err)
	}

	_, err := f.svc.AuthenticateToken(ctx, secret.Reveal())

	refusal, ok := accesstoken.AsRefusal(err)
	if !ok || refusal.Reason != accesstoken.ReasonDisabled || refusal.TokenID != tok.ID {
		t.Fatalf("AuthenticateToken = %v, want a refusal with reason disabled and token %s", err, tok.ID)
	}
}

// TestAuthenticateRefusesAForgedDigest proves that a store that answers a
// record with another digest gets the refusal "unknown token".
func TestAuthenticateRefusesAForgedDigest(t *testing.T) {
	t.Parallel()

	f := newFixture(t, nil)
	_, secret := f.create(t, f.service, "forged")

	svc := serviceWithLookup(t, &f, forgingStore())

	_, err := svc.AuthenticateToken(t.Context(), secret.Reveal())

	refusal, ok := accesstoken.AsRefusal(err)
	if !ok || refusal.Reason != accesstoken.ReasonUnknown || refusal.TokenID != "" {
		t.Fatalf("AuthenticateToken = %v, want a refusal with reason unknown token and no token ID", err)
	}
}

// TestAuthenticateFailsClosedOnStoreError proves that a failed store read
// gives no principal and an error that is not a refusal.
func TestAuthenticateFailsClosedOnStoreError(t *testing.T) {
	t.Parallel()

	f := newFixture(t, nil)
	_, secret := f.create(t, f.service, "broken")

	svc := serviceWithLookup(t, &f, failingStore(errStoreDown))

	got, err := svc.AuthenticateToken(t.Context(), secret.Reveal())
	if !errors.Is(err, errStoreDown) {
		t.Fatalf("err = %v, want the store error", err)
	}

	var refusal *accesstoken.RefusalError
	if errors.As(err, &refusal) || errors.Is(err, identity.ErrUnauthenticated) {
		t.Fatalf("err = %v, want an error that is not a refusal", err)
	}

	if got.Subject != "" || got.TokenID != "" {
		t.Fatalf("principal = %+v, want none", got)
	}
}

// endedSet is a fixture with one raw value for each reason that it can make,
// and the ID of the token behind each value.
type endedSet struct {
	f    *fixture
	raws map[accesstoken.Reason]string
	ids  map[accesstoken.Reason]string
}

// newEndedSet makes a revoked, an expired and a disabled token, a value of
// the form of a secret that no token has, and a value that is not a secret.
func newEndedSet(t *testing.T) endedSet {
	t.Helper()

	f := newFixtureAt(t, nil, sweepStart())
	ctx := t.Context()

	revoked, revokedSecret := f.createLong(t, f.service, "revoked")
	if err := f.svc.Revoke(ctx, admin(), caller(), accesstoken.ScopePersonal, revoked.ID); err != nil {
		t.Fatalf("revoke: %v", err)
	}

	expired, expiredSecret, err := f.createIn(ctx,
		accesstoken.Input{ExpiresAt: f.clock.Now().Add(time.Hour), PrincipalID: f.service.ID, Name: "short"})
	if err != nil {
		t.Fatalf("create: %v", err)
	}

	idle, idleSecret := f.createLong(t, f.service, "idle")

	f.clock.Advance(accesstoken.DefaultInactivity + time.Hour)

	if _, sweepErr := f.svc.SweepInactive(ctx, caller()); sweepErr != nil {
		t.Fatalf("sweep: %v", sweepErr)
	}

	return endedSet{
		f: &f,
		raws: map[accesstoken.Reason]string{
			accesstoken.ReasonRevoked:   revokedSecret.Reveal(),
			accesstoken.ReasonExpired:   expiredSecret.Reveal(),
			accesstoken.ReasonDisabled:  idleSecret.Reveal(),
			accesstoken.ReasonUnknown:   accesstoken.SecretPrefix + strings.Repeat("A", 43),
			accesstoken.ReasonNotSecret: "not-a-token",
		},
		ids: map[accesstoken.Reason]string{
			accesstoken.ReasonRevoked:   revoked.ID,
			accesstoken.ReasonExpired:   expired.ID,
			accesstoken.ReasonDisabled:  idle.ID,
			accesstoken.ReasonUnknown:   "",
			accesstoken.ReasonNotSecret: "",
		},
	}
}

// TestRefusalIsIdenticalForEveryEndedCase proves that the text of the error
// is the same for an unknown, an expired, a revoked and a disabled token.
func TestRefusalIsIdenticalForEveryEndedCase(t *testing.T) {
	t.Parallel()

	set := newEndedSet(t)

	var want string

	for reason, raw := range set.raws {
		_, err := set.f.svc.AuthenticateToken(t.Context(), raw)
		if !errors.Is(err, identity.ErrUnauthenticated) {
			t.Fatalf("%s: err = %v, want ErrUnauthenticated", reason, err)
		}

		if refusal, isRefusal := accesstoken.AsRefusal(err); !isRefusal || refusal == nil {
			t.Fatalf("%s: err = %v, want a *RefusalError", reason, err)
		}

		if want == "" {
			want = err.Error()
		}

		if err.Error() != want {
			t.Errorf("%s: text %q differs from %q", reason, err.Error(), want)
		}
	}
}

// TestInactiveRefusalIsPlain proves that a token that the policy counts as
// inactive before the sweep gets the text of an unknown token, and that the
// refusal holds the reason and the token ID.
func TestInactiveRefusalIsPlain(t *testing.T) {
	t.Parallel()

	cases := []struct {
		reason accesstoken.Reason
		// disableTokens is the token disable of the policy. With it off, only
		// the account disable applies.
		disableTokens bool
	}{
		{reason: accesstoken.ReasonTokenInactive, disableTokens: true},
		{reason: accesstoken.ReasonAccountInactive, disableTokens: false},
	}

	for _, tc := range cases {
		t.Run(string(tc.reason), func(t *testing.T) {
			t.Parallel()

			f := newFixtureAt(t, nil, sweepStart())
			ctx := t.Context()

			_, err := f.svc.SetPolicy(ctx, caller(), accesstoken.PolicyChange{
				MaxLifetime: nil, Inactivity: nil, DisableTokens: new(tc.disableTokens), DisableAccounts: new(true),
				DisableBreakGlass: nil, ExchangeLifetime: nil,
			})
			if err != nil {
				t.Fatalf("set policy: %v", err)
			}

			tok, secret := f.createLong(t, f.person, "idle")

			f.clock.Advance(accesstoken.DefaultInactivity + time.Hour)

			_, err = f.svc.AuthenticateToken(ctx, secret.Reveal())

			refusal, ok := accesstoken.AsRefusal(err)
			if !ok || refusal.Reason != tc.reason || refusal.TokenID != tok.ID {
				t.Fatalf("err = %v, refusal = %+v; want the reason %q and the token ID", err, refusal, tc.reason)
			}

			_, unknown := f.svc.AuthenticateToken(ctx, accesstoken.SecretPrefix+strings.Repeat("A", 43))
			if unknown == nil || err.Error() != unknown.Error() {
				t.Errorf("text %q differs from the text of an unknown token %q", err, unknown)
			}
		})
	}
}

// TestRefusalCarriesReasonAndTokenID proves the reason and the token ID of
// each refusal.
func TestRefusalCarriesReasonAndTokenID(t *testing.T) {
	t.Parallel()

	set := newEndedSet(t)

	for reason, raw := range set.raws {
		_, err := set.f.svc.AuthenticateToken(t.Context(), raw)

		refusal, ok := accesstoken.AsRefusal(err)
		if !ok {
			t.Fatalf("%s: err = %v, want a *RefusalError", reason, err)
		}

		if refusal.Reason != reason || refusal.TokenID != set.ids[reason] {
			t.Errorf("%s: refusal = %+v, want token ID %q", reason, refusal, set.ids[reason])
		}
	}
}

// TestEveryReasonHasATextInTheGuide proves that the guide of the audit log
// lists each reason that writes an entry.
func TestEveryReasonHasATextInTheGuide(t *testing.T) {
	t.Parallel()

	guide, err := os.ReadFile("../../docs/guides/audit-log.md")
	if err != nil {
		t.Fatalf("read the guide: %v", err)
	}

	for _, reason := range accesstoken.Reasons() {
		// A value that is not a secret writes no entry.
		if reason == accesstoken.ReasonNotSecret {
			continue
		}

		if !strings.Contains(string(guide), "| `"+string(reason)+"` |") {
			t.Errorf("the guide has no row for the reason %q", reason)
		}
	}
}

// TestEndedAndUnknownTokensShareTheLookupPath proves that an ended token and
// an unknown token both reach the digest lookup, and that the compare of the
// digest comes before the status: an expired token with a forged digest is
// refused as unknown, not as expired.
func TestEndedAndUnknownTokensShareTheLookupPath(t *testing.T) {
	t.Parallel()

	set := newEndedSet(t)

	for _, reason := range []accesstoken.Reason{accesstoken.ReasonExpired, accesstoken.ReasonUnknown} {
		l := forgingStore()
		svc := serviceWithLookup(t, set.f, l)

		_, err := svc.AuthenticateToken(t.Context(), set.raws[reason])

		refusal, ok := accesstoken.AsRefusal(err)
		if !ok || refusal.Reason != accesstoken.ReasonUnknown {
			t.Errorf("%s: err = %v, want reason unknown token", reason, err)
		}

		if got := l.calls.Load(); got != 1 {
			t.Errorf("%s: %d digest lookups, want 1", reason, got)
		}
	}
}

// TestAsRefusalNeverReturnsNil proves the contract of AsRefusal: the pointer is
// never nil, and the boolean tells whether the chain holds a refusal. A wrapped
// typed nil pointer holds no refusal, and its Error and Unwrap never panic.
// Remove the check of the nil pointer and the typed nil row returns nil and
// true.
func TestAsRefusalNeverReturnsNil(t *testing.T) {
	t.Parallel()

	var typedNil *accesstoken.RefusalError

	refused := &accesstoken.RefusalError{Reason: accesstoken.ReasonExpired, TokenID: "acc-1"}

	for name, tc := range map[string]struct {
		err    error
		wantOK bool
	}{
		"nil":                      {err: nil, wantOK: false},
		"a plain error":            {err: errStoreDown, wantOK: false},
		"a typed nil":              {err: typedNil, wantOK: false},
		"a wrapped typed nil":      {err: fmt.Errorf("wrap: %w", typedNil), wantOK: false},
		"a refusal":                {err: refused, wantOK: true},
		"a wrapped refusal":        {err: fmt.Errorf("wrap: %w", refused), wantOK: true},
		"a joined refusal":         {err: errors.Join(errStoreDown, refused), wantOK: true},
		"a wrapped typed nil only": {err: errors.Join(errStoreDown, typedNil), wantOK: false},
	} {
		got, ok := accesstoken.AsRefusal(tc.err)
		if got == nil || ok != tc.wantOK {
			t.Errorf("%s: AsRefusal = %v, %v; want a non-nil pointer and %v", name, got, ok, tc.wantOK)
		}

		if ok && got != refused {
			t.Errorf("%s: AsRefusal returned another refusal than the one in the chain", name)
		}
	}

	// A typed nil pointer in an error chain must not panic.
	if !errors.Is(fmt.Errorf("wrap: %w", typedNil), identity.ErrUnauthenticated) {
		t.Error("errors.Is on a wrapped typed nil refusal = false, want true: it unwraps to ErrUnauthenticated")
	}

	if typedNil.Error() == "" {
		t.Error("Error of a nil refusal is empty, want the fixed text")
	}
}
