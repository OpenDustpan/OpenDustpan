package accesstoken_test

import (
	"errors"
	"net/netip"
	"sync/atomic"
	"testing"

	"opendustpan.org/opendustpan/pkg/accesstoken"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/ipallow"
)

// unreadable marks the list of the token of m as a list that does not decode.
func unreadable(m accesstoken.Match) accesstoken.Match {
	m.Token = m.Token.WithUnreadableIPAllowlist()

	return m
}

// TestDeletedOwnerRefusalNamesTheToken proves that the refusal of a token of a
// deleted principal holds its own reason and the token ID, and that the answer
// is the one of an unknown token.
func TestDeletedOwnerRefusalNamesTheToken(t *testing.T) {
	t.Parallel()

	f := newFixture(t, nil)
	ctx := t.Context()

	tok, secret := f.create(t, f.person, "laptop")
	if err := f.principals.DeletePrincipal(ctx, caller(), admin(), f.person.ID); err != nil {
		t.Fatalf("delete principal: %v", err)
	}

	_, err := f.svc.AuthenticateToken(ctx, secret.Reveal())
	wantRefusal(t, err, accesstoken.ReasonPrincipalDeleted, tok.ID)

	_, unknown := f.svc.AuthenticateToken(ctx, accesstoken.SecretPrefix+"unknown")
	if unknown == nil || err.Error() != unknown.Error() {
		t.Errorf("text %q differs from the text of an unknown token %q", err, unknown)
	}

	wantRefusal(t, f.svc.CheckActive(ctx, tok.ID), accesstoken.ReasonPrincipalDeleted, tok.ID)
}

// TestLookupErrorsNeverAdmit sends each error that comes with a match to the
// service with a token that is active in all other ways. It proves that the
// match never admits the token, whatever the store puts in it.
func TestLookupErrorsNeverAdmit(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		err    error
		reason accesstoken.Reason
	}{
		"deleted owner": {err: accesstoken.ErrOwnerDeleted, reason: accesstoken.ReasonPrincipalDeleted},
		"unknown kind": {
			err:    &accesstoken.UnknownKindError{ID: "tok-x", PrincipalID: "prn-x", Kind: "future"},
			reason: accesstoken.ReasonUnknownKind,
		},
		"unreadable list": {err: &accesstoken.IPAllowlistError{TokenID: "tok-x"}, reason: ""},
		"store error":     {err: errStoreDown, reason: ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newFixture(t, nil)
			tok, secret := f.create(t, f.service, "live")
			svc := serviceWithLookup(t, &f, &lookupStore{
				Store: nil, err: nil, mutate: nil, matchErr: tc.err, rotated: nil, calls: atomic.Int64{},
			})

			p, err := svc.AuthenticateToken(t.Context(), secret.Reveal())
			if p.Subject != "" {
				t.Fatalf("principal = %+v, err = %v, want no principal and an error", p, err)
			}

			// The error of an unknown kind holds the ID, and no match comes with it.
			wantID := tok.ID
			if tc.reason == accesstoken.ReasonUnknownKind {
				wantID = "tok-x"
			}

			if tc.reason != "" {
				wantRefusal(t, err, tc.reason, wantID)
			} else if errors.Is(err, identity.ErrUnauthenticated) || !errors.Is(err, tc.err) {
				t.Fatalf("err = %v, want %v and no refusal", err, tc.err)
			}
		})
	}
}

// TestEndedTokenWithAnUnreadableListIsAPlainRefusal proves that a revoked token
// gets the answer of a revoked token when its stored IP allowlist does not
// decode. The answer must not tell that the token exists.
func TestEndedTokenWithAnUnreadableListIsAPlainRefusal(t *testing.T) {
	t.Parallel()

	f := newFixture(t, nil)
	tok, secret := f.create(t, f.service, "revoked")

	if err := f.svc.Revoke(t.Context(), admin(), caller(), accesstoken.ScopePersonal, tok.ID); err != nil {
		t.Fatalf("revoke: %v", err)
	}

	svc := serviceWithLookup(t, &f, &lookupStore{
		Store: nil, err: nil, mutate: unreadable, matchErr: &accesstoken.IPAllowlistError{TokenID: tok.ID},
		rotated: nil, calls: atomic.Int64{},
	})

	_, err := svc.AuthenticateToken(t.Context(), secret.Reveal())
	wantRefusal(t, err, accesstoken.ReasonRevoked, tok.ID)

	if errors.Is(err, ipallow.ErrInvalidList) {
		t.Fatalf("err = %v tells that the list does not decode", err)
	}
}

// TestUnreadableListAdmitsNoAddress sends a token with an unreadable list and no
// error to the service, as if the store dropped the error. The check of the
// address refuses it alone, also when the switch of the lists is off.
func TestUnreadableListAdmitsNoAddress(t *testing.T) {
	t.Parallel()

	for name, enabled := range map[string]bool{"lists on": true, "lists off": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newFixture(t, nil)
			_, secret := f.create(t, f.service, "live")
			svc := serviceWithLookup(t, &f, &lookupStore{
				Store: nil, err: nil, mutate: unreadable, matchErr: nil, rotated: nil, calls: atomic.Int64{},
			})

			ctx := accesstoken.WithTokenAddress(t.Context(), netip.MustParseAddr("192.0.2.9"), enabled)
			_, err := svc.AuthenticateToken(ctx, secret.Reveal())

			if _, ok := errors.AsType[*accesstoken.AddressDeniedError](err); !ok {
				t.Fatalf("err = %v, want an AddressDeniedError", err)
			}
		})
	}
}

// wantRefusal checks the reason and the token ID of the refusal err.
func wantRefusal(t *testing.T, err error, reason accesstoken.Reason, tokenID string) {
	t.Helper()

	refusal, ok := accesstoken.AsRefusal(err)
	if !ok || !errors.Is(err, identity.ErrUnauthenticated) {
		t.Fatalf("err = %v, want a refusal", err)
	}

	if refusal.Reason != reason || refusal.TokenID != tokenID {
		t.Fatalf("refusal = %+v, want the reason %q and the token ID %q", refusal, reason, tokenID)
	}
}
