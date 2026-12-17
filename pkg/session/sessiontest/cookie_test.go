package sessiontest_test

import (
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/session/sessiontest"
)

// TestCookieSuites runs the suites of the cookie ports. The sealers, the
// purpose keys and the key store run over a ring of a MemKeyStore. The other
// ports have no adapter, so each of their cases shows as skipped.
func TestCookieSuites(t *testing.T) {
	t.Parallel()

	t.Run("Sealer", func(t *testing.T) {
		t.Parallel()
		sessiontest.RunSealer(t, sessiontest.NewRingHarness)
	})
	t.Run("StateSealer", func(t *testing.T) {
		t.Parallel()
		sessiontest.RunStateSealer(t, sessiontest.NewRingHarness)
	})
	t.Run("PurposeKeys", func(t *testing.T) {
		t.Parallel()
		sessiontest.RunPurposeKeys(t, sessiontest.NewRingHarness)
	})
	t.Run("KeyStore", func(t *testing.T) {
		t.Parallel()
		sessiontest.RunKeyStore(t, func(t *testing.T) sessiontest.KeyStoreHarness {
			t.Helper()

			s := sessiontest.NewMemKeyStore()

			return sessiontest.KeyStoreHarness{Store: s, Entries: func(*testing.T) []audit.Entry { return s.Entries() }}
		})
	})
	t.Run("ProofVerifier", func(t *testing.T) {
		t.Parallel()
		sessiontest.RunProofVerifier(t, nil)
	})
	t.Run("CookieSessions", func(t *testing.T) {
		t.Parallel()
		sessiontest.RunCookieSessions(t, nil)
	})
	t.Run("NoSessionAtRest", func(t *testing.T) {
		t.Parallel()
		sessiontest.RunNoSessionAtRest(t, nil)
	})
}
