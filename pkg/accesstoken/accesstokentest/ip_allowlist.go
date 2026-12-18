package accesstokentest

import (
	"errors"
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
	_, err = s.GetTokenByDigest(ctx, digest(3))
	wantErr(t, "corrupt by digest", err, ipallow.ErrInvalidList)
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
