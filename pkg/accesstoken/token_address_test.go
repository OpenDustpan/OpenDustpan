package accesstoken_test

import (
	"context"
	"errors"
	"net/netip"
	"testing"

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
