package sessionkeytest_test

import (
	"testing"

	"opendustpan.org/opendustpan/internal/sessionkeysvc/sessionkeytest"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/session"
)

// TestKeySuites runs the suites of the session key ring. The sealers, the
// purpose keys and the key store run over a ring of a MemKeyStore.
func TestKeySuites(t *testing.T) {
	t.Parallel()

	t.Run("Sealer", func(t *testing.T) {
		t.Parallel()
		sessionkeytest.RunSealer(t, sessionkeytest.NewRingHarness)
	})
	t.Run("StateSealer", func(t *testing.T) {
		t.Parallel()
		sessionkeytest.RunStateSealer(t, sessionkeytest.NewRingHarness)
	})
	t.Run("PurposeKeys", func(t *testing.T) {
		t.Parallel()
		sessionkeytest.RunPurposeKeys(t, sessionkeytest.NewRingHarness)
	})
	t.Run("KeyStore", func(t *testing.T) {
		t.Parallel()
		sessionkeytest.RunKeyStore(t, func(t *testing.T) sessionkeytest.KeyStoreHarness {
			t.Helper()

			s := sessionkeytest.NewMemKeyStore()

			return sessionkeytest.KeyStoreHarness{
				Store:            s,
				Entries:          func(*testing.T) []audit.Entry { return s.Entries() },
				EnterMaintenance: func(*testing.T) { s.SetMaintenance(true) },
			}
		})
	})
	t.Run("FirstKey", func(t *testing.T) {
		t.Parallel()
		sessionkeytest.RunFirstKey(t, func(*testing.T) sessionkeytest.FirstKeyHarness {
			s := sessionkeytest.NewMemKeyStore()

			return sessionkeytest.FirstKeyHarness{
				Stores:  [2]session.KeyStore{s, s},
				Entries: func(*testing.T) []audit.Entry { return s.Entries() },
			}
		})
	})
}
