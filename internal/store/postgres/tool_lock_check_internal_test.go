package postgres

import (
	"errors"
	"os"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/internal/pgtest"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/manuallock"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// toolLockCheckAt is the clock of the tool lock check cases.
func toolLockCheckAt() time.Time {
	return time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
}

// toolLockCheckAudit returns a valid audit entry for a write in ns.
func toolLockCheckAudit(ns namespace.Namespace, action string) audit.Entry {
	return audit.Entry{
		At: toolLockCheckAt(), Namespace: ns.Name, Subject: "tester", IDPSubject: "", TokenID: "",
		Action: action, Object: ns.Name.String(), Version: "", ValuePath: "", ValueCount: nil,
		SourceIP: "", UserAgent: "", Channel: audit.ChannelAPI, Kind: audit.KindChange,
		Outcome: audit.OutcomeSuccess, RequestID: "", PrevHash: "", Hash: "", Sequence: 0, Changes: nil,
		ObjectID: "", FenceVersion: 0, Reason: "", PrincipalKind: "", JobID: "", Origin: nil,
	}
}

// toolLockUnderNamespaceLock makes a namespace with one workspace, locks the
// namespace by hand, and returns the workspace with a new tool lock, as a lock
// request would save it.
func toolLockUnderNamespaceLock(t *testing.T, s *Store) workspace.Workspace {
	t.Helper()

	at := toolLockCheckAt()
	ns := namespace.Namespace{
		ID: namespace.NewID(), CreatedAt: at, Name: "acme", PrimaryInstallation: "eu-west",
		FailoverVersion: 1, Overrides: namespace.Overrides{Forced: false, Unlocked: false},
	}

	if err := s.CreateNamespace(t.Context(), ns); err != nil {
		t.Fatalf("create namespace: %v", err)
	}

	name, err := workspace.ParseName("web")
	if err != nil {
		t.Fatalf("parse workspace name: %v", err)
	}

	w := workspace.Workspace{
		NamespaceID: "", CreatedAt: at, UpdatedAt: at,
		Lock:        workspace.Lock{TokenID: "", JobID: "", LockedAt: time.Time{}, ID: "", Holder: "", Reason: ""},
		LastRelease: workspace.NoRelease(),
		ID:          workspace.ID(ident.NewID("ws-")),
		Ref:         workspace.Ref{Namespace: ns.Name, Name: name},
		Revision:    1,
		Overrides:   namespace.Overrides{Forced: false, Unlocked: false},
		Origin:      identity.StateOrigin{Job: "", Commit: ""}, InCollection: false,
	}

	if err := s.CreateWorkspace(t.Context(), w, ns.Fence()); err != nil {
		t.Fatalf("create workspace: %v", err)
	}

	lock := manuallock.Lock{Since: at, Target: manuallock.NamespaceTarget(ns.Name), Holder: "alice", Reason: "freeze"}
	if err := s.PutLock(t.Context(), lock, ns.Fence(), toolLockCheckAudit(ns, "unit:lock")); err != nil {
		t.Fatalf("lock the namespace: %v", err)
	}

	w.Revision++
	w.Lock = workspace.Lock{TokenID: "", JobID: "", LockedAt: at, ID: "lock-1", Holder: "ci", Reason: "plan"}

	return w
}

// openToolLockCheckStore opens a store on a new migrated test database.
func openToolLockCheckStore(t *testing.T) *Store {
	t.Helper()

	base := os.Getenv("DUSTPAN_TEST_POSTGRES_URL")
	if base == "" {
		t.Skip("set DUSTPAN_TEST_POSTGRES_URL to run")
	}

	return openStoreURL(t, pgtest.MigratedURL(t, base))
}

// TestToolLockCheckFailsClosedOnAStoreError proves that the manual lock check
// in the transaction of the save refuses the tool lock when it cannot read the
// manual locks or the workspace. A check that cannot tell must not let the
// lock pass.
func TestToolLockCheckFailsClosedOnAStoreError(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name   string
		rename string
	}{
		{"the read of the manual locks fails", "ALTER TABLE manual_locks RENAME TO manual_locks_gone"},
		{"the read of the workspace fails", "ALTER TABLE workspaces RENAME TO workspaces_gone"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			s := openToolLockCheckStore(t)
			w := toolLockUnderNamespaceLock(t, s)

			if err := refuseToolLockUnderManualLock(t.Context(), s.queries, w); !errors.Is(err, workspace.ErrLocked) {
				t.Fatalf("check under the namespace lock = %v, want workspace.ErrLocked", err)
			}

			if _, err := s.pool.Exec(t.Context(), tc.rename); err != nil {
				t.Fatalf("rename the table: %v", err)
			}

			err := refuseToolLockUnderManualLock(t.Context(), s.queries, w)
			if err == nil {
				t.Fatal("check with a failed read = nil, want an error")
			}
		})
	}
}

// TestUnlockedWriteCheckFailsClosed proves that the manual lock check of an
// unlocked write refuses the write when it cannot read the manual locks, and
// when the inventory does not hold the workspace. A check that finds no unit
// must not read as a unit with no lock.
func TestUnlockedWriteCheckFailsClosed(t *testing.T) {
	t.Parallel()

	for name, statement := range map[string]string{
		"the read of the manual locks fails": "ALTER TABLE manual_locks RENAME TO manual_locks_gone",
		"the inventory has no such unit":     "DELETE FROM inventory",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			s := openToolLockCheckStore(t)
			w := toolLockUnderNamespaceLock(t, s)

			row, err := s.queries.GetWorkspaceByID(t.Context(), w.ID.String())
			if err != nil {
				t.Fatalf("read the workspace: %v", err)
			}

			err = refuseUnlockedWriteUnderManualLock(t.Context(), s.queries, row)
			if !errors.Is(err, workspace.ErrLocked) || !errors.Is(err, manuallock.ErrLocked) {
				t.Fatalf("check under the namespace lock = %v, want both lock errors", err)
			}

			if _, err = s.pool.Exec(t.Context(), statement); err != nil {
				t.Fatalf("change the tables: %v", err)
			}

			if err = refuseUnlockedWriteUnderManualLock(t.Context(), s.queries, row); err == nil {
				t.Fatal("check that cannot tell = nil, want an error")
			}
		})
	}
}
