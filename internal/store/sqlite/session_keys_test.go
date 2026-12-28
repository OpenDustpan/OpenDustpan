package sqlite_test

import (
	"testing"

	"opendustpan.org/opendustpan/internal/sessionkeysvc/sessionkeytest"
	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/blob/fs"
	"opendustpan.org/opendustpan/pkg/installation"
	"opendustpan.org/opendustpan/pkg/maintenance"
	"opendustpan.org/opendustpan/pkg/session"
	"opendustpan.org/opendustpan/pkg/store/storetest"
)

// TestSessionKeyConformance runs the suite of the session key ring port.
func TestSessionKeyConformance(t *testing.T) {
	t.Parallel()

	sessionkeytest.RunKeyStore(t, func(t *testing.T) sessionkeytest.KeyStoreHarness {
		t.Helper()

		s := open(t)

		return sessionkeytest.KeyStoreHarness{
			Store:   s,
			Entries: serverEntriesOf(s),
			EnterMaintenance: func(t *testing.T) {
				t.Helper()

				if err := s.SetState(t.Context(), maintenance.StateMaintenance); err != nil {
					t.Fatalf("enter maintenance mode: %v", err)
				}
			},
		}
	})
}

// TestFirstSessionKeyConformance runs the suite of the first session key over
// one store handle: a second server cannot open the same database file.
func TestFirstSessionKeyConformance(t *testing.T) {
	t.Parallel()

	sessionkeytest.RunFirstKey(t, func(t *testing.T) sessionkeytest.FirstKeyHarness {
		t.Helper()

		s := open(t)

		return sessionkeytest.FirstKeyHarness{Stores: [2]session.KeyStore{s, s}, Entries: serverEntriesOf(s)}
	})
}

// serverEntriesOf returns a reader of the newest audit entries of the scope
// @server of s.
func serverEntriesOf(s *sqlite.Store) func(t *testing.T) []audit.Entry {
	return func(t *testing.T) []audit.Entry {
		t.Helper()

		l, err := s.List(t.Context(), audit.ServerScope, audit.Page{Size: audit.MaxPageSize, Before: 0})
		if err != nil {
			t.Fatalf("List: %v", err)
		}

		return l.Entries
	}
}

// TestSessionKeyBackup proves that a backup holds no session key version and
// that a restore leaves the ring empty.
func TestSessionKeyBackup(t *testing.T) {
	t.Parallel()

	storetest.RunSessionKeyBackup(t, func(t *testing.T, in storetest.ItemKeyBackupInput) *storetest.ItemKeyBackupRig {
		t.Helper()

		st, ok := openBackup(t).(*backupStore)
		if !ok {
			t.Fatal("the backup store is not a *backupStore")
		}

		if _, err := st.ClaimKind(t.Context(), installation.KindProduction); err != nil {
			t.Fatalf("claim the installation kind: %v", err)
		}

		live, err := fs.Open(t.TempDir())
		if err != nil {
			t.Fatalf("open live blob store: %v", err)
		}

		t.Cleanup(func() {
			if closeErr := live.Close(); closeErr != nil {
				t.Errorf("close the live blob store: %v", closeErr)
			}
		})

		backups, restores := itemKeyServices(t, st, live, in)

		return &storetest.ItemKeyBackupRig{Store: st, Backups: backups, Restores: restores, Live: live}
	})
}
