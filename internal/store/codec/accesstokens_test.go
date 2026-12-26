package codec_test

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/store/codec"
	"opendustpan.org/opendustpan/pkg/accesstoken"
	"opendustpan.org/opendustpan/pkg/ipallow"
)

// knownRow returns a row with the stored kind and no other field but the ID.
func knownRow(kind string) codec.AccessTokenRow {
	return codec.AccessTokenRow{
		IPAllowlist: "", ID: "tok-1", PrincipalID: "", Name: "", Kind: kind, ReplacedBy: "", CreatedBy: "", MakerID: "",
		CreatedAtMs: 0, ExpiresAtMs: 0, LastUsedAtMs: 0, RevokedAtMs: 0, DisabledAtMs: 0,
	}
}

// TestFromAccessTokenRowKinds checks the allowlist of the stored kind: a known
// kind gives a token, any other value gives ErrUnknownKind and no token.
func TestFromAccessTokenRowKinds(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		kind    string
		unknown bool
	}{
		{string(accesstoken.KindPersonal), false},
		{string(accesstoken.KindService), false},
		{string(accesstoken.KindJWTExchange), false},
		{"trust", true},
		{"", true},
		{"Personal", true},
		{"service ", true},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			t.Parallel()

			tok, err := codec.FromAccessTokenRow(knownRow(tc.kind))

			if got := errors.Is(err, accesstoken.ErrUnknownKind); got != tc.unknown {
				t.Fatalf("kind %q: err = %v, want ErrUnknownKind = %v", tc.kind, err, tc.unknown)
			}

			if want := accesstoken.Kind(tc.kind); tc.unknown == (tok.Kind == want) && tc.kind != "" {
				t.Errorf("kind %q: token kind %q does not match the verdict", tc.kind, tok.Kind)
			}

			if tc.unknown && tok.ID != "" {
				t.Errorf("kind %q: returned token %+v, want the zero token", tc.kind, tok)
			}
		})
	}
}

// TestFromAccessTokenRowUnknownKindCarriesOwner checks that the error of a
// row of an unknown kind carries the owner and the stored kind, read without
// decoding the kind, so an own route checks the owner first.
func TestFromAccessTokenRowUnknownKindCarriesOwner(t *testing.T) {
	t.Parallel()

	row := knownRow("trust")
	row.PrincipalID = "prn-1"

	_, err := codec.FromAccessTokenRow(row)

	var unknown *accesstoken.UnknownKindError
	if !errors.As(err, &unknown) {
		t.Fatalf("err = %v, want an UnknownKindError", err)
	}

	if unknown.PrincipalID != "prn-1" || unknown.Kind != "trust" || unknown.ID != "tok-1" {
		t.Errorf("UnknownKindError = %+v, want the owner prn-1, the kind trust and the ID tok-1", unknown)
	}
}

// TestFromAccessTokenRowRefusesAHostileMakerID sends the maker ID of a row
// straight to the codec, as if the service and the restore did not check it.
// A value that is not empty and is not a principal ID gives
// ErrInvalidMakerID and the zero token.
func TestFromAccessTokenRowRefusesAHostileMakerID(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name    string
		makerID string
		refused bool
	}{
		{"empty", "", false},
		{"a principal ID", "prn-abc123", false},
		{"a subject", "alice@example.com", true},
		{"the prefix alone", "prn-", true},
		{"a path", "prn-../x", true},
		{"a line break", "prn-a\nb", true},
		{"too long", "prn-" + strings.Repeat("a", 80), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			row := knownRow(string(accesstoken.KindService))
			row.MakerID = tc.makerID

			tok, err := codec.FromAccessTokenRow(row)

			if got := errors.Is(err, accesstoken.ErrInvalidMakerID); got != tc.refused {
				t.Fatalf("maker ID %q: err = %v, want refused = %v", tc.makerID, err, tc.refused)
			}

			if tc.refused && tok.ID != "" {
				t.Fatalf("maker ID %q: returned %+v, want the zero token", tc.makerID, tok)
			}
		})
	}
}

func TestFromAccessTokenRowRefusesOversizeList(t *testing.T) {
	t.Parallel()
	row := knownRow(string(accesstoken.KindPersonal))
	row.IPAllowlist = strings.Repeat("192.0.2.1,", ipallow.MaxListBytes/10+1) + "192.0.2.1"

	tok, err := codec.FromAccessTokenRow(row)
	if !errors.Is(err, ipallow.ErrInvalidList) {
		t.Fatal("accepted a list over the byte limit")
	}

	wantUnreadableList(t, tok)
}

// wantUnreadableList checks that tok says that its list cannot be read. A caller
// that drops the error of the codec would else read "no list", which admits each
// address.
func wantUnreadableList(t *testing.T, tok accesstoken.Token) {
	t.Helper()

	if !reflect.DeepEqual(tok, tok.WithUnreadableIPAllowlist()) ||
		reflect.DeepEqual(tok, tok.WithIPAllowlist(ipallow.List{})) {
		t.Fatal("the token does not say that its list cannot be read")
	}
}

// TestFromAccessTokenRowMarksAnUnreadableList reads a list that does not parse.
func TestFromAccessTokenRowMarksAnUnreadableList(t *testing.T) {
	t.Parallel()

	row := knownRow(string(accesstoken.KindPersonal))
	row.IPAllowlist = "192.0.2.1,not-an-address"

	tok, err := codec.FromAccessTokenRow(row)
	if !errors.Is(err, ipallow.ErrInvalidList) {
		t.Fatalf("err = %v, want ErrInvalidList", err)
	}

	wantUnreadableList(t, tok)
}

// TestTokenListChangeRefusesAnEndedRow sends an ended row straight to Check,
// as if the SQL predicates of the write did not refuse it. Each ended state
// gives ErrEnded; the active control row passes.
func TestTokenListChangeRefusesAnEndedRow(t *testing.T) {
	t.Parallel()

	const atMs = 1_700_000_000_000
	at := codec.FromMillis(atMs)
	next, err := ipallow.DecodeList("192.0.2.1")
	if err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name string
		edit func(*codec.AccessTokenRow)
		want error
	}{
		{"active", func(*codec.AccessTokenRow) {}, nil},
		{"revoked", func(r *codec.AccessTokenRow) { r.RevokedAtMs = atMs - 1 }, accesstoken.ErrEnded},
		{"expired", func(r *codec.AccessTokenRow) { r.ExpiresAtMs = atMs }, accesstoken.ErrEnded},
		{"disabled", func(r *codec.AccessTokenRow) { r.DisabledAtMs = atMs - 1 }, accesstoken.ErrEnded},
		{"replaced", func(r *codec.AccessTokenRow) { r.ReplacedBy = "tok-2" }, accesstoken.ErrEnded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			row := knownRow(string(accesstoken.KindService))
			row.CreatedAtMs, row.ExpiresAtMs = atMs-1000, atMs+1000
			tc.edit(&row)

			for _, narrowOnly := range []bool{false, true} {
				err := codec.TokenListChange{Next: next, NarrowOnly: narrowOnly}.Check(row, at)
				if !errors.Is(err, tc.want) || (tc.want == nil && err != nil) {
					t.Fatalf("narrowOnly %v: Check = %v, want %v", narrowOnly, err, tc.want)
				}
			}
		})
	}
}
