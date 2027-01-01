package accesstoken_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/accesstoken"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/principal"
)

// ownerUseCase is one live token whose stored owner does not fit it.
type ownerUseCase struct {
	name     string
	reason   accesstoken.Reason
	kind     principal.Kind
	external bool
	person   bool
}

func ownerUseCases() []ownerUseCase {
	return []ownerUseCase{
		{
			name: "a service token of an external service principal", person: false, kind: principal.KindService,
			external: true, reason: accesstoken.ReasonExternalOwner,
		},
		{
			name: "a personal token of an external service principal", person: true, kind: principal.KindService,
			external: true, reason: accesstoken.ReasonExternalOwner,
		},
		{
			name: "a personal token of a service principal", person: true, kind: principal.KindService,
			external: false, reason: accesstoken.ReasonOwnerMisfit,
		},
		{
			name: "a personal token of an agent", person: true, kind: principal.KindAgent,
			external: false, reason: accesstoken.ReasonOwnerMisfit,
		},
		{
			name: "a personal token of an unknown kind", person: true, kind: "robot",
			external: false, reason: accesstoken.ReasonOwnerMisfit,
		},
		{
			name: "a service token of a person", person: false, kind: principal.KindPerson,
			external: false, reason: accesstoken.ReasonOwnerMisfit,
		},
		{name: "a service token", person: false, kind: principal.KindService, external: false, reason: ""},
		{name: "a personal token", person: true, kind: principal.KindPerson, external: false, reason: ""},
	}
}

// kindReader answers the read of a principal with another kind.
type kindReader struct {
	*sqlite.Store

	kind principal.Kind
}

func (r kindReader) GetPrincipal(ctx context.Context, id string) (principal.Principal, error) {
	p, err := r.Store.GetPrincipal(ctx, id)
	p.Kind = r.kind

	return p, err
}

// TestTokenOfMisfitOwnerAtUse gives the token service a live token whose owner
// does not fit it. Neither the sign-in with the token nor the check of an active
// token admits it, and the store under the service refuses nothing.
func TestTokenOfMisfitOwnerAtUse(t *testing.T) {
	t.Parallel()

	for _, tc := range ownerUseCases() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newFixture(t, nil)

			owner := f.service
			if tc.person {
				owner = f.person
			}

			tok, secret := f.create(t, owner, "live")

			lookup := serviceWithLookup(t, &f, &lookupStore{
				Store: nil, err: nil, matchErr: nil, rotated: nil, calls: atomic.Int64{},
				mutate: func(m accesstoken.Match) accesstoken.Match {
					m.Owner.Kind, m.Owner.External = tc.kind, tc.external

					return m
				},
			})
			_, authErr := lookup.AuthenticateToken(t.Context(), secret.Reveal())
			wantUse(t, "AuthenticateToken", authErr, tc.reason, tok.ID)

			check := serviceOfOwner(t, &f, ownerStore{Store: f.store, external: tc.external, err: nil}, tc.kind)
			wantUse(t, "CheckActive", check.CheckActive(t.Context(), tok.ID), tc.reason, tok.ID)
		})
	}
}

// TestCheckActiveOfUnreadOwner checks that a token is not active when the store
// cannot tell whether its owner is external.
func TestCheckActiveOfUnreadOwner(t *testing.T) {
	t.Parallel()

	f := newFixture(t, nil)
	tok, _ := f.create(t, f.service, "live")

	unread := ownerStore{Store: f.store, external: false, err: errOwnerUnread}

	svc := serviceOfOwner(t, &f, unread, principal.KindService)
	if err := svc.CheckActive(t.Context(), tok.ID); !errors.Is(err, errOwnerUnread) {
		t.Errorf("CheckActive = %v, want %v", err, errOwnerUnread)
	}
}

// wantUse checks the answer of one use: a refusal with reason, or no error when
// reason is empty.
func wantUse(t *testing.T, use string, err error, reason accesstoken.Reason, tokenID string) {
	t.Helper()

	if reason == "" {
		if err != nil {
			t.Errorf("%s = %v, want no error", use, err)
		}

		return
	}

	r, ok := accesstoken.AsRefusal(err)
	if !ok || r.Reason != reason || r.TokenID != tokenID || !errors.Is(err, identity.ErrUnauthenticated) {
		t.Errorf("%s = %+v, want the refusal %q of %s", use, r, reason, tokenID)
	}
}

// serviceOfOwner returns a service over store that reads each principal with the
// kind kind.
func serviceOfOwner(t *testing.T, f *fixture, store ownerStore, kind principal.Kind) *accesstoken.Service {
	t.Helper()

	svc, err := accesstoken.NewService(accesstoken.Config{
		Store: store, Principals: kindReader{Store: f.store, kind: kind}, Audit: f.store, Guard: noStepGuard(t),
		Authorizer: nil,
		Reach: access.ReachConfig{
			Settings: nil, Grants: nil, Roles: nil, Callers: nil, Principals: nil, Collections: nil, Units: nil,
			Now: nil,
		},
		Now: f.clock.Now, NewID: nil, Makers: nil, TempAdmins: nil, Logger: nil,
	})
	if err != nil {
		t.Fatalf("token service: %v", err)
	}

	return svc
}
