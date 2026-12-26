package accesstoken_test

import (
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/accesstoken"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/principal"
)

// glassWithToken stores a break-glass account and a personal token of it, as a
// restore could bring them. It returns the account and the secret.
func glassWithToken(t *testing.T, f *fixture) (principal.Principal, accesstoken.Secret) {
	t.Helper()

	at := f.clock.Now()
	glass := principal.Principal{
		CreatedAt: at, UpdatedAt: at, DisabledAt: time.Time{}, ID: "prn-glass", Subject: "break-glass:ana",
		DisplayName: "Ana", Kind: principal.KindPerson, Source: principal.SourceLocal, Namespace: "", GroupCount: 0,
		BreakGlass: true,
	}

	e := caller()
	e.At, e.Namespace, e.Kind, e.Outcome, e.Object = at, audit.ServerScope, audit.KindChange,
		audit.OutcomeSuccess, principal.Ref(glass.ID)

	if err := f.store.CreatePrincipal(t.Context(), glass, e); err != nil {
		t.Fatalf("create the break-glass account: %v", err)
	}

	return glass, plantTokenWithID(t, f, glass, "tok-planted", accesstoken.KindPersonal)
}

// TestCreateRefusesABreakGlassAccount proves the layer of the token service at
// the create: the session of a break-glass account makes no token.
func TestCreateRefusesABreakGlassAccount(t *testing.T) {
	t.Parallel()

	f := newFixture(t, nil)
	glass, _ := glassWithToken(t, &f)

	_, _, err := f.svc.Create(t.Context(), as(glass), caller(), accesstoken.ScopeOwn,
		accesstoken.Input{ExpiresAt: time.Time{}, PrincipalID: "", Name: "escape"})
	if !errors.Is(err, accesstoken.ErrBreakGlassToken) {
		t.Fatalf("Create = %v, want ErrBreakGlassToken", err)
	}

	checkGlassTokens(t, &f, glass, 1)
}

// TestRotateRefusesATokenOfABreakGlassAccount proves that a token that the
// account already has does not become a new one.
func TestRotateRefusesATokenOfABreakGlassAccount(t *testing.T) {
	t.Parallel()

	f := newFixture(t, nil)
	glass, _ := glassWithToken(t, &f)

	_, _, err := f.svc.Rotate(t.Context(), as(glass), caller(), accesstoken.RotateInput{
		OldEndsAt: nil, ExpiresAt: time.Time{}, ID: "tok-planted", Scope: accesstoken.ScopeOwn,
	})
	if !errors.Is(err, accesstoken.ErrBreakGlassToken) {
		t.Fatalf("Rotate = %v, want ErrBreakGlassToken", err)
	}

	checkGlassTokens(t, &f, glass, 1)
}

// TestAuthenticateRefusesATokenOfABreakGlassAccount proves the layer at the
// use, without help from the create: a stored token of the account
// authenticates nothing, and the account can revoke it.
func TestAuthenticateRefusesATokenOfABreakGlassAccount(t *testing.T) {
	t.Parallel()

	f := newFixture(t, nil)
	glass, secret := glassWithToken(t, &f)

	got, err := f.svc.AuthenticateToken(t.Context(), secret.Reveal())
	if !errors.Is(err, identity.ErrUnauthenticated) || !errors.Is(err, accesstoken.ErrBreakGlassToken) {
		t.Fatalf("AuthenticateToken = %v, want ErrUnauthenticated and ErrBreakGlassToken", err)
	}

	refusal, ok := accesstoken.AsRefusal(err)
	if !ok || refusal.Reason != accesstoken.ReasonBreakGlass || refusal.TokenID != "tok-planted" {
		t.Errorf("refusal = %+v, want the reason %q and the token", refusal, accesstoken.ReasonBreakGlass)
	}

	if got.Subject != "" || got.TokenID != "" {
		t.Errorf("AuthenticateToken returned the principal %+v with an error", got)
	}

	tok, err := f.store.GetToken(t.Context(), "tok-planted")
	if err != nil || !tok.LastUsedAt.IsZero() {
		t.Errorf("token = %+v, %v; want no use of a refused token", tok, err)
	}

	if err := f.svc.Revoke(t.Context(), as(glass), caller(), accesstoken.ScopeOwn, "tok-planted"); err != nil {
		t.Errorf("Revoke = %v, want the account to end its own token", err)
	}
}

// checkGlassTokens fails unless the account glass has want tokens.
func checkGlassTokens(t *testing.T, f *fixture, glass principal.Principal, want int64) {
	t.Helper()

	page, err := f.svc.ListOwn(t.Context(), as(glass), accesstoken.PageRequest{
		PrincipalID: "", Cursor: "", Filter: accesstoken.FilterAll, Limit: 0,
	})
	if err != nil || page.Total != want {
		t.Errorf("tokens = %d, %v; want %d", page.Total, err, want)
	}
}

// TestCheckActiveRefusesATokenOfABreakGlassAccount proves the layer at the lease of
// an update, without help from the use of the token: an update that the token
// started before stops.
func TestCheckActiveRefusesATokenOfABreakGlassAccount(t *testing.T) {
	t.Parallel()

	f := newFixture(t, nil)
	glassWithToken(t, &f)

	err := f.svc.CheckActive(t.Context(), "tok-planted")
	if !errors.Is(err, identity.ErrUnauthenticated) {
		t.Fatalf("CheckActive = %v, want ErrUnauthenticated", err)
	}

	if refusal, ok := accesstoken.AsRefusal(err); !ok || refusal.Reason != accesstoken.ReasonBreakGlass {
		t.Errorf("refusal = %+v, want the reason %q", refusal, accesstoken.ReasonBreakGlass)
	}
}
