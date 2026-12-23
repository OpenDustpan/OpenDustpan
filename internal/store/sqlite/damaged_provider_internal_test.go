package sqlite

import (
	"testing"

	"opendustpan.org/opendustpan/pkg/session/sessiontest"
)

// TestDamagedSignInProvider runs the suite of a damaged provider row.
func TestDamagedSignInProvider(t *testing.T) {
	t.Parallel()

	s := openInternalTemplated(t)

	sessiontest.RunDamagedProviders(t, s, func(t *testing.T, id, column, text string) {
		t.Helper()

		stmt := map[string]string{
			"scopes":                 "UPDATE sign_in_providers SET scopes = ? WHERE provider_id = ?",
			"header_trusted_proxies": "UPDATE sign_in_providers SET header_trusted_proxies = ? WHERE provider_id = ?",
		}[column]
		if _, err := s.conn.ExecContext(t.Context(), stmt, text, id); err != nil {
			t.Fatalf("damage the column %s: %v", column, err)
		}
	}, func(t *testing.T) int64 {
		t.Helper()

		n, err := signInPathReader{q: s.queries}.CountEnabledSignInProviders(t.Context())
		if err != nil {
			t.Fatalf("count the providers: %v", err)
		}

		return n
	})
}
