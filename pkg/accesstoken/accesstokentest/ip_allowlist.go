package accesstokentest

import (
	"errors"
	"fmt"
	"net/netip"
	"testing"

	"opendustpan.org/opendustpan/pkg/accesstoken"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/ipallow"
	"opendustpan.org/opendustpan/pkg/principal"
)

func tokenList(t *testing.T, value string) ipallow.List {
	t.Helper()
	l, err := ipallow.DecodeList(value)
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func testTokenIPAllowlist(t *testing.T, s Store) {
	t.Helper()
	mustPrincipal(t, s, "prn-1", "ci", principal.KindService)
	const id = "tok-1"
	mustToken(t, s, newToken(id, "prn-1", 1), digest(1))
	const initial = "192.0.2.0/24"
	const narrow = "192.0.2.0/25"
	if !errors.Is(accesstoken.ErrListWidening, identity.ErrDenied) {
		t.Fatal("widening must deny access")
	}
	for _, tc := range []struct {
		value, want string
		narrowOnly  bool
		err         error
	}{
		{initial, initial, true, nil},
		{"192.0.2.0/23", initial, true, accesstoken.ErrListWidening},
		{"", initial, true, accesstoken.ErrListWidening},
		{"198.51.100.0/24", initial, true, accesstoken.ErrListWidening},
		{initial, initial, true, nil},
		{narrow, narrow, true, nil},
		{initial, initial, false, nil},
		{"", "", false, nil},
	} {
		err := s.SetTokenIPAllowlist(t.Context(), id, tokenList(t, tc.value), tc.narrowOnly, entry(id))
		wantErr(t, "set "+tc.value, err, tc.err)
		match, err := s.GetTokenByDigest(t.Context(), digest(1))
		if err != nil {
			t.Fatal(err)
		}
		if match.Token.IPAllowlist().Encode() != tc.want || mustGet(t, s, id).IPAllowlist().Encode() != tc.want {
			t.Fatalf("after %q want %q on both reads", tc.value, tc.want)
		}
	}
	wantErr(
		t,
		"invalid audit",
		s.SetTokenIPAllowlist(t.Context(), id, tokenList(t, initial), false, refused(id)),
		audit.ErrInvalidEntry,
	)
	if !mustGet(t, s, id).IPAllowlist().IsEmpty() {
		t.Fatal("failed audit changed the list")
	}
}

func testInvalidTokenLists(t *testing.T, s Store) {
	t.Helper()
	ctx := t.Context()
	mustPrincipal(t, s, "prn-1", "ci", principal.KindService)
	for i, id := range []string{"revoked", "expired", "broken"} {
		tok := newToken(id, "prn-1", 1)
		if id == "expired" {
			tok.ExpiresAt = at(9)
		}
		mustToken(t, s, tok, digest(i+1))
	}
	tok := newToken("unknown", "prn-1", 1)
	tok.Kind = "future"
	mustRawToken(t, s, tok, digest(4))
	if err := s.RevokeToken(ctx, "revoked", entry("revoked")); err != nil {
		t.Fatal(err)
	}
	if err := s.CorruptTokenList(ctx, "broken"); err != nil {
		t.Fatal(err)
	}
	_, err := s.GetToken(ctx, "broken")
	wantErr(t, "corrupt by ID", err, ipallow.ErrInvalidList)
	m, err := s.GetTokenByDigest(ctx, digest(3))
	wantErr(t, "corrupt by digest", err, ipallow.ErrInvalidList)

	// The match comes with the error, so that the refusal of an ended token
	// can name the token and its reason.
	if m.Token.ID != "broken" || m.Owner.ID != "prn-1" || !m.Digest.Equal(digest(3)) {
		t.Fatalf("match of a token with a corrupt list = %+v, want broken of prn-1", m)
	}
	for id, want := range map[string]error{"missing": accesstoken.ErrNotFound, "revoked": accesstoken.ErrEnded, "expired": accesstoken.ErrEnded, "unknown": accesstoken.ErrUnknownKind, "broken": ipallow.ErrInvalidList} {
		wantErr(t, id, s.SetTokenIPAllowlist(ctx, id, tokenList(t, "192.0.2.1"), true, entry(id)), want)
	}
}

func testConcurrentTokenLists(t *testing.T, s Store) {
	t.Helper()
	mustPrincipal(t, s, "prn-1", "ci", principal.KindService)
	const id = "tok-1"
	mustToken(t, s, newToken(id, "prn-1", 1), digest(1))
	results := make(chan error, 2)
	ctx := t.Context()
	for _, value := range []string{"192.0.2.1", "192.0.2.2"} {
		l := tokenList(t, value)
		go func() { results <- s.SetTokenIPAllowlist(ctx, id, l, true, entry(id)) }()
	}
	first, second := <-results, <-results
	if first != nil {
		first, second = second, first
	}
	wantErr(t, "winner", first, nil)
	wantErr(t, "disjoint write", second, accesstoken.ErrListWidening)
}

// testRotateKeepsTokenList checks that a rotation gives the new token the
// list of the old row, read in the rotation transaction. The new token of
// the replacement carries no list or a wider list, as if the service did not
// copy it, so the store copy alone must keep the restriction.
func testRotateKeepsTokenList(t *testing.T, s Store) {
	t.Helper()
	ctx := t.Context()
	mustPrincipal(t, s, "prn-1", "ci", principal.KindService)
	const restricted = "192.0.2.0/24"
	outside := netip.MustParseAddr("198.51.100.7")
	inside := netip.MustParseAddr("192.0.2.7")
	mustToken(t, s, newToken("tok-1", "prn-1", 1), digest(1))
	if err := s.SetTokenIPAllowlist(ctx, "tok-1", tokenList(t, restricted), false, entry("tok-1")); err != nil {
		t.Fatal(err)
	}
	for i, next := range []string{"", "0.0.0.0/0,::/0"} {
		oldID, newID := fmt.Sprintf("tok-%d", i+1), fmt.Sprintf("tok-%d", i+2)
		tok := newToken(newID, "prn-1", 5+i).WithIPAllowlist(tokenList(t, next))
		r := accesstoken.Replacement{OldEndsAt: at(30), OldID: oldID, Next: tok, Digest: digest(i + 2)}
		if err := s.RotateToken(ctx, r, entryAt(oldID, at(5+i)), AllowFixture); err != nil {
			t.Fatalf("rotate %s: %v", oldID, err)
		}
		match, err := s.GetTokenByDigest(ctx, digest(i+2))
		if err != nil {
			t.Fatal(err)
		}
		for _, list := range []ipallow.List{match.Token.IPAllowlist(), mustGet(t, s, newID).IPAllowlist()} {
			if list.Encode() != restricted || list.Contains(outside) || !list.Contains(inside) {
				t.Fatalf(
					"rotated token %s with list %q: stored list %q, want %q",
					newID, next, list.Encode(), restricted,
				)
			}
		}
	}
}
