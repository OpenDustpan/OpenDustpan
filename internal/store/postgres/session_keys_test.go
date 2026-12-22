package postgres_test

import (
	"os"
	"testing"

	"opendustpan.org/opendustpan/internal/sessionkeysvc/sessionkeytest"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/installation"
	"opendustpan.org/opendustpan/pkg/maintenance"
	"opendustpan.org/opendustpan/pkg/store/storetest"
)

// TestSessionKeyConformance runs the suite of the session key ring port.
func TestSessionKeyConformance(t *testing.T) {
	t.Parallel()

	base := os.Getenv(envURL)
	if base == "" {
		t.Skipf("set %s to run the PostgreSQL conformance suite", envURL)
	}

	sessionkeytest.RunKeyStore(t, func(t *testing.T) sessionkeytest.KeyStoreHarness {
		t.Helper()

		s := open(t, base)

		return sessionkeytest.KeyStoreHarness{Store: s, Entries: func(t *testing.T) []audit.Entry {
			t.Helper()

			l, err := s.List(t.Context(), audit.ServerScope, audit.Page{Size: audit.MaxPageSize, Before: 0})
			if err != nil {
				t.Fatalf("List: %v", err)
			}

			return l.Entries
		}, EnterMaintenance: func(t *testing.T) {
			t.Helper()

			if err := s.SetState(t.Context(), maintenance.StateMaintenance); err != nil {
				t.Fatalf("enter maintenance mode: %v", err)
			}
		}}
	})
}

// TestSessionKeyBackup proves that a backup holds no session key version and
// that a restore leaves the ring empty.
func TestSessionKeyBackup(t *testing.T) {
	t.Parallel()

	base := os.Getenv(envURL)
	if base == "" {
		t.Skipf("set %s to run the PostgreSQL restore suite", envURL)
	}

	storetest.RunSessionKeyBackup(t, func(t *testing.T, in storetest.ItemKeyBackupInput) *storetest.ItemKeyBackupRig {
		t.Helper()

		st := openBackup(t, base)

		if _, err := st.ClaimKind(t.Context(), installation.KindProduction); err != nil {
			t.Fatalf("claim the installation kind: %v", err)
		}

		live, _ := openRestoreAuditBlobs(t)
		backups, restores := newRestoreAuditServices(t, st, live, in.Target, in.Key)

		return &storetest.ItemKeyBackupRig{Store: st, Backups: backups, Restores: restores, Live: live}
	})
}
