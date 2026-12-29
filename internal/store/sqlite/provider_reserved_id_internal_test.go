package sqlite

import (
	"strings"
	"testing"
)

// TestReservedProviderIDConstraint sends rows straight to the database, as a
// restored backup would. Defense in depth: the API, the store and the read of
// a stored provider refuse a reserved ID too; this test does not rely on them.
func TestReservedProviderIDConstraint(t *testing.T) {
	t.Parallel()

	s := openSeededKeepStore(t)

	const insert = `INSERT INTO sign_in_providers (provider_id, issuer, display_name, client_id, client_secret,
  scopes, auto_create, enabled, created_at_ms, updated_at_ms, version)
VALUES (?, 'https://idp.example', 'd', 'c', x'', '', 1, 1, 1, 1, 1)`

	for _, id := range []string{
		"housekeeping", "identity-provider", "local", "namespace-principal", "scim-token", "sign-in", "system", "token",
	} {
		_, err := s.conn.ExecContext(t.Context(), insert, id)
		if err == nil || !strings.Contains(err.Error(), "sign_in_providers_reserved_id") {
			t.Errorf("provider %q: err = %v, want a refusal by the constraint", id, err)
		}
	}

	if _, err := s.conn.ExecContext(t.Context(), insert, "corp"); err != nil {
		t.Errorf("provider corp: %v", err)
	}
}
