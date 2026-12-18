package postgres

import (
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/store/postgres/internal/db"
	"opendustpan.org/opendustpan/pkg/principal"
)

// storedTokenList is the list of each row of the write test.
const storedTokenList = "192.0.2.0/24"

// TestSetAccessTokenIPAllowlistQueryRefuses calls the generated write
// directly, as if codec.TokenListChange.Check did not run first. A stale
// previous list and each ended row change 0 rows and keep the stored list.
func TestSetAccessTokenIPAllowlistQueryRefuses(t *testing.T) {
	t.Parallel()

	s, err := Open(t.Context(), membershipURL(t))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}

	t.Cleanup(s.Close)

	atMs := insertTokenListRows(t, s)

	for _, tc := range []struct{ name, id, previous string }{
		{"stale previous list", "tok-active", "198.51.100.0/24"},
		{"empty previous list", "tok-active", ""},
		{"revoked", "tok-revoked", storedTokenList},
		{"expired", "tok-expired", storedTokenList},
		{"disabled", "tok-disabled", storedTokenList},
		{"replaced", "tok-replaced", storedTokenList},
	} {
		if n := writeTokenList(t, s, tc.id, tc.previous, atMs); n != 0 {
			t.Fatalf("%s: rows = %d, want 0", tc.name, n)
		}

		if got := readTokenList(t, s, tc.id); got != storedTokenList {
			t.Fatalf("%s: stored list = %q, want %q", tc.name, got, storedTokenList)
		}
	}

	// The control: the current list on an active row changes 1 row.
	if n := writeTokenList(t, s, "tok-active", storedTokenList, atMs); n != 1 {
		t.Fatalf("control: rows = %d, want 1", n)
	}
}

// insertTokenListRows writes one active and four ended token rows, each with
// the list storedTokenList, and returns the time of the write test.
func insertTokenListRows(t *testing.T, s *Store) int64 {
	t.Helper()

	ctx := t.Context()
	at := time.UnixMilli(1_700_000_000_000).UTC()
	atMs := at.UnixMilli()

	p := principal.Principal{
		CreatedAt: at, UpdatedAt: at, DisabledAt: time.Time{}, ID: "prn-1", Subject: "ci", DisplayName: "ci",
		Kind: principal.KindService, Source: principal.SourceLocal, Namespace: "", GroupCount: 0, BreakGlass: false,
	}
	if err := s.CreatePrincipal(ctx, p, activeMemberEntry()); err != nil {
		t.Fatalf("create the principal: %v", err)
	}

	for i, row := range []struct {
		id                                    string
		expiresMs, revokedMs, disMs, replaced any
	}{
		{"tok-active", atMs + 60_000, nil, nil, nil},
		{"tok-revoked", atMs + 60_000, atMs - 1, nil, nil},
		{"tok-expired", atMs, nil, nil, nil},
		{"tok-disabled", atMs + 60_000, nil, atMs - 1, nil},
		{"tok-replaced", atMs + 60_000, nil, nil, "tok-active"},
	} {
		_, err := s.pool.Exec(ctx, `INSERT INTO access_tokens
			(id, ip_allowlist, principal_id, name, kind, digest, created_at_ms, expires_at_ms,
			 revoked_at_ms, replaced_by, disabled_at_ms)
			VALUES ($1, $2, 'prn-1', $3, 'service', $4, $5, $6, $7, $8, $9)`,
			row.id, storedTokenList, row.id, "digest-"+row.id, atMs-60_000+int64(i), row.expiresMs,
			row.revokedMs, row.replaced, row.disMs)
		if err != nil {
			t.Fatalf("insert %s: %v", row.id, err)
		}
	}

	return atMs
}

// writeTokenList runs the generated write with a wider list and returns the
// number of rows that it changed.
func writeTokenList(t *testing.T, s *Store, id, previous string, atMs int64) int64 {
	t.Helper()

	n, err := s.queries.SetAccessTokenIPAllowlist(t.Context(), db.SetAccessTokenIPAllowlistParams{
		IpAllowlist: "0.0.0.0/0", ID: id, PreviousList: previous, AtMs: atMs,
	})
	if err != nil {
		t.Fatalf("write the list of %s: %v", id, err)
	}

	return n
}

// readTokenList returns the stored list of the token id.
func readTokenList(t *testing.T, s *Store, id string) string {
	t.Helper()

	var got string

	row := s.pool.QueryRow(t.Context(), "SELECT ip_allowlist FROM access_tokens WHERE id = $1", id)
	if err := row.Scan(&got); err != nil {
		t.Fatalf("read the list of %s: %v", id, err)
	}

	return got
}
