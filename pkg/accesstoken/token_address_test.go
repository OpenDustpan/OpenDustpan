package accesstoken_test

import (
	"context"
	"errors"
	"net/netip"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/accesstoken"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/ipallow"
)

func TestAuthenticateTokenAddress(t *testing.T) {
	t.Parallel()
	f := newFixture(t, nil)
	tok, secret := f.create(t, f.service, "ci")
	l, err := ipallow.DecodeList("192.0.2.1")
	if err != nil {
		t.Fatal(err)
	}
	e := caller()
	e.Namespace, e.At, e.Object = audit.ServerScope, tok.CreatedAt, accesstoken.Ref(tok.ID)
	e.Kind, e.Outcome = audit.KindChange, audit.OutcomeSuccess
	if err = f.store.SetTokenIPAllowlist(t.Context(), tok.ID, l, false, e); err != nil {
		t.Fatal(err)
	}
	for _, ctx := range []context.Context{
		t.Context(),
		accesstoken.WithTokenAddress(t.Context(), netip.Addr{}, true),
		accesstoken.WithTokenAddress(t.Context(), netip.MustParseAddr("192.0.2.2"), true),
	} {
		p, authErr := f.svc.AuthenticateToken(ctx, secret.Reveal())
		if !errors.Is(authErr, identity.ErrDenied) || p.Subject != "" {
			t.Fatal("the service accepted an absent or refused address")
		}
	}
	got, err := f.store.GetToken(t.Context(), tok.ID)
	if err != nil || !got.LastUsedAt.IsZero() {
		t.Fatal("cannot verify that a denial leaves last use unchanged")
	}
}

func TestTokenAddressRejectsWrongOwner(t *testing.T) {
	t.Parallel()
	f := newFixture(t, nil)
	tok, secret := f.create(t, f.service, "ci")
	l, err := ipallow.DecodeList("192.0.2.1")
	if err != nil {
		t.Fatal(err)
	}
	var lookup lookupStore
	lookup.mutate = func(m accesstoken.Match) accesstoken.Match {
		m.Owner.ID = f.person.ID
		m.Owner.Subject = f.person.Subject
		m.Token = m.Token.WithIPAllowlist(l)
		return m
	}
	ctx := accesstoken.WithTokenAddress(t.Context(), netip.MustParseAddr("192.0.2.1"), true)
	p, err := serviceWithLookup(t, &f, &lookup).AuthenticateToken(ctx, secret.Reveal())
	if !errors.Is(err, identity.ErrUnauthenticated) || p.Subject != "" || p.TokenID != "" {
		t.Fatal("the service accepted another owner with an allowed address")
	}
	got, err := f.store.GetToken(ctx, tok.ID)
	if err != nil || !got.LastUsedAt.IsZero() {
		t.Fatal("unexpected use of a token with the wrong owner")
	}
}

// TestRotateKeepsTokenList checks the service layer of the rotation copy: the
// replacement that the service hands the store already carries the list of
// the old token, and the new secret is refused from an address outside it.
func TestRotateKeepsTokenList(t *testing.T) {
	t.Parallel()
	f := newFixture(t, nil)
	tok, _ := f.create(t, f.service, "ci")
	l, err := ipallow.DecodeList("192.0.2.1")
	if err != nil {
		t.Fatal(err)
	}
	e := caller()
	e.Namespace, e.At, e.Object = audit.ServerScope, tok.CreatedAt, accesstoken.Ref(tok.ID)
	e.Kind, e.Outcome = audit.KindChange, audit.OutcomeSuccess
	if err = f.store.SetTokenIPAllowlist(t.Context(), tok.ID, l, false, e); err != nil {
		t.Fatal(err)
	}
	var lookup lookupStore
	svc := serviceWithLookup(t, &f, &lookup)
	rot, secret, err := svc.Rotate(t.Context(), admin(), caller(), accesstoken.RotateInput{
		OldEndsAt: nil, ExpiresAt: time.Time{}, ID: tok.ID, Scope: accesstoken.ScopeService,
	})
	if err != nil {
		t.Fatalf("rotate: %v", err)
	}
	if len(lookup.rotated) != 1 || lookup.rotated[0].Next.IPAllowlist().Encode() != l.Encode() ||
		rot.New.IPAllowlist().Encode() != l.Encode() {
		t.Fatal("the rotation did not give the new token the list of the old token")
	}
	outside := accesstoken.WithTokenAddress(t.Context(), netip.MustParseAddr("192.0.2.2"), true)
	if p, authErr := svc.AuthenticateToken(outside, secret.Reveal()); !errors.Is(authErr, identity.ErrDenied) ||
		p.Subject != "" {
		t.Fatal("the rotated token was accepted from an address outside the list")
	}
	inside := accesstoken.WithTokenAddress(t.Context(), netip.MustParseAddr("192.0.2.1"), true)
	if _, authErr := svc.AuthenticateToken(inside, secret.Reveal()); authErr != nil {
		t.Fatalf("the rotated token was refused from an address in the list: %v", authErr)
	}
}
