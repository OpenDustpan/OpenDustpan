package sqlite

import (
	"bytes"
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/installation"
	"opendustpan.org/opendustpan/pkg/mfa"
	"opendustpan.org/opendustpan/pkg/mfa/mfatest"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/store/storetest"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// swapFailMessage is the text of the forced error of the trigger that fails
// the swap after the break-glass floor check.
const swapFailMessage = "forced swap failure after the floor check"

// swapFailTrigger aborts each insert into the unit state table of the staged
// file. The fence transaction of the swap writes that table in the step that
// derives the unit state, which runs after the break-glass floor check, so the
// trigger fails the swap after the check and before the commit.
const swapFailTrigger = `CREATE TRIGGER swap_fail_after_floor_check BEFORE INSERT ON unit_state
BEGIN SELECT RAISE(ABORT, '` + swapFailMessage + `'); END`

// swapFailLiveIDs returns the working break-glass accounts of the live data.
func swapFailLiveIDs() []string {
	return []string{"prn-live-1", "prn-live-2"}
}

// swapFailTime is the time of the records of these tests. It is in the past of
// the store clock, so the floor check of the swap counts each account.
func swapFailTime() time.Time {
	return time.Date(2025, time.January, 2, 9, 0, 0, 0, time.UTC)
}

// TestBreakGlassSwapFailsAfterFloorCheck proves that a restore swap that fails
// after the break-glass floor check rolls back and keeps the live data. The
// staged data holds two working accounts other than the two live ones, so the
// floor check passes. A trigger in the staged file then aborts the write of the
// unit state, which the swap makes after the check.
//
// The control case runs the same restore without the trigger: the swap
// succeeds and the staged accounts replace the live ones, so the trigger is the
// reason of the failure. The order case stages one working account with the
// trigger: the swap is refused with the floor error and not the forced error,
// so the check runs before the step that the trigger fails.
func TestBreakGlassSwapFailsAfterFloorCheck(t *testing.T) {
	t.Parallel()

	t.Run("swap fails after the check", func(t *testing.T) {
		t.Parallel()
		runSwapFailAfterCheck(t)
	})

	t.Run("same restore without the fault", func(t *testing.T) {
		t.Parallel()
		runSwapWithoutFault(t)
	})

	t.Run("floor check runs before the fault", func(t *testing.T) {
		t.Parallel()
		runSwapFloorBeforeFault(t)
	})
}

// runSwapFailAfterCheck stages two working accounts, fails the swap after the
// floor check, and checks that the live accounts and their count stay.
func runSwapFailAfterCheck(t *testing.T) {
	t.Helper()

	staged := []string{"prn-bg-a", "prn-bg-b"}
	dest := stageSwapFailRestore(t, staged)
	before := swapFailLiveRows(t, dest)

	addSwapFailTrigger(t, dest)

	err := dest.ApplyStaging(t.Context())
	if err == nil || !strings.Contains(err.Error(), swapFailMessage) {
		t.Fatalf("apply staging = %v, want the forced swap failure", err)
	}

	if errors.Is(err, principal.ErrNoWorkingBreakGlass) {
		t.Fatalf("apply staging = %v, want a failure after the floor check, not its refusal", err)
	}

	if after := swapFailLiveRows(t, dest); !reflect.DeepEqual(after, before) {
		t.Fatalf("live accounts after the failed swap = %+v, want %+v", after, before)
	}

	checkSwapFailAbsent(t, dest, staged)
	checkSwapFailWorking(t, dest, int64(len(swapFailLiveIDs())))
}

// runSwapWithoutFault runs the restore of runSwapFailAfterCheck without the
// trigger: the swap succeeds and the staged accounts replace the live ones.
func runSwapWithoutFault(t *testing.T) {
	t.Helper()

	staged := []string{"prn-bg-a", "prn-bg-b"}
	dest := stageSwapFailRestore(t, staged)

	if err := dest.ApplyStaging(t.Context()); err != nil {
		t.Fatalf("apply staging without the fault: %v", err)
	}

	for _, id := range staged {
		if _, err := dest.GetPrincipal(t.Context(), id); err != nil {
			t.Fatalf("staged account %q after the swap: %v", id, err)
		}
	}

	checkSwapFailAbsent(t, dest, swapFailLiveIDs())
	checkSwapFailWorking(t, dest, int64(len(staged)))
}

// runSwapFloorBeforeFault stages one working account with the trigger: the
// floor check refuses the swap before the step that the trigger fails.
func runSwapFloorBeforeFault(t *testing.T) {
	t.Helper()

	dest := stageSwapFailRestore(t, []string{"prn-bg-a"})
	before := swapFailLiveRows(t, dest)

	addSwapFailTrigger(t, dest)

	err := dest.ApplyStaging(t.Context())
	if err == nil {
		t.Fatalf("apply staging = nil, want %v", principal.ErrNoWorkingBreakGlass)
	}

	if !errors.Is(err, principal.ErrNoWorkingBreakGlass) {
		t.Fatalf("apply staging = %v, want %v", err, principal.ErrNoWorkingBreakGlass)
	}

	if strings.Contains(err.Error(), swapFailMessage) {
		t.Fatalf("apply staging = %v, want the floor refusal before the forced failure", err)
	}

	if after := swapFailLiveRows(t, dest); !reflect.DeepEqual(after, before) {
		t.Fatalf("live accounts after the refused swap = %+v, want %+v", after, before)
	}

	checkSwapFailWorking(t, dest, int64(len(swapFailLiveIDs())))
}

// checkSwapFailAbsent checks that the live data holds none of the accounts ids.
func checkSwapFailAbsent(t *testing.T, s *Store, ids []string) {
	t.Helper()

	for _, id := range ids {
		if _, err := s.GetPrincipal(t.Context(), id); !errors.Is(err, principal.ErrNotFound) {
			t.Fatalf("account %q in the live data = %v, want principal.ErrNotFound", id, err)
		}
	}
}

// stageSwapFailRestore makes a backup whose working break-glass accounts are
// stagedIDs, with one workspace so that the swap writes the unit state, and
// stages it on a new store whose working accounts are swapFailLiveIDs. It
// returns the destination store.
func stageSwapFailRestore(t *testing.T, stagedIDs []string) *Store {
	t.Helper()

	source := openSwapFailStore(t)

	if _, err := source.ClaimKind(t.Context(), installation.KindProduction); err != nil {
		t.Fatalf("claim the installation kind of the source: %v", err)
	}

	for _, id := range stagedIDs {
		seedSwapFailAccount(t, source, id)
	}

	seedSwapFailWorkspace(t, source)

	sink := &keepMemSink{files: map[string]*bytes.Buffer{}}

	sum, files, err := source.ExportPortable(t.Context(), sink.open)
	if err != nil {
		t.Fatalf("export portable: %v", err)
	}

	dest := openSwapFailStore(t)

	for _, id := range swapFailLiveIDs() {
		seedSwapFailAccount(t, dest, id)
	}

	_, stageErr := dest.StagePortable(t.Context(), sink.read, backup.WantOf(sum), files, storetest.StageAs(t, dest))
	if stageErr != nil {
		t.Fatalf("stage portable: %v", stageErr)
	}

	return dest
}

// addSwapFailTrigger adds swapFailTrigger to the staged file of s.
func addSwapFailTrigger(t *testing.T, s *Store) {
	t.Helper()

	staged := openStagedWithoutForeignKeys(t, s.stagingPath)

	if _, err := staged.ExecContext(t.Context(), swapFailTrigger); err != nil {
		t.Fatalf("create the swap failure trigger: %v", err)
	}

	// Close the staged file before the apply, so that no open handle holds a
	// lock on it. Close is safe to call twice, so the cleanup of the open
	// helper stays.
	if err := staged.Close(); err != nil {
		t.Fatalf("close the staged file: %v", err)
	}
}

func openSwapFailStore(t *testing.T) *Store {
	t.Helper()

	s, err := Open(t.Context(), filepath.Join(t.TempDir(), "dustpan.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}

	t.Cleanup(func() {
		if closeErr := s.Close(); closeErr != nil {
			t.Errorf("close store: %v", closeErr)
		}
	})

	return s
}

// seedSwapFailAccount stores a working break-glass account: an enabled local
// person with a passkey and a site administrator grant.
func seedSwapFailAccount(t *testing.T, s *Store, id string) {
	t.Helper()

	ctx := t.Context()
	at := swapFailTime()

	p := principal.Principal{
		CreatedAt: at, UpdatedAt: at, DisabledAt: time.Time{},
		ID: id, Subject: id + "@example.com", DisplayName: id, Kind: principal.KindPerson,
		Source: principal.SourceLocal, Namespace: "", GroupCount: 0, BreakGlass: true,
	}

	if err := s.CreatePrincipal(ctx, p, storetest.ServerChange(at, "principal:"+id)); err != nil {
		t.Fatalf("create break-glass principal %q: %v", id, err)
	}

	passkey := mfa.Passkey{
		CreatedAt: at, LastUsedAt: time.Time{}, SuspendedAt: time.Time{},
		ID: "pky-" + id, PersonID: id, Name: "key-" + id,
		CredentialID: []byte("credential-" + id), PublicKey: mfatest.ValidPublicKey(),
		Transports: nil, AAGUID: [16]byte{}, SignCount: 0, BackupEligible: false,
	}

	if _, err := s.AddPasskey(ctx, passkey, 0, storetest.ServerChange(at, "passkey:pky-"+id)); err != nil {
		t.Fatalf("add passkey of %q: %v", id, err)
	}

	grant := access.Grant{
		ExpiresAt: nil,
		CreatedAt: at, Condition: nil, Object: identity.ServerObject(), ID: "grt-" + id,
		Role: access.RoleSiteAdministrator, CreatedBy: "admin",
		Subject: access.Subject{Kind: access.SubjectPrincipal, ID: id},
	}

	err := s.CreateGrant(ctx, grant, namespace.Fence{Namespace: "", FailoverVersion: 0},
		storetest.ServerChange(at, "grant:grt-"+id), nil)
	if err != nil {
		t.Fatalf("create grant of %q: %v", id, err)
	}
}

// seedSwapFailWorkspace stores the namespace acme and its workspace network,
// so that the swap of a backup of s writes one unit state row.
func seedSwapFailWorkspace(t *testing.T, s *Store) {
	t.Helper()

	at := swapFailTime()

	ns := namespace.Namespace{
		ID: namespace.NewID(), CreatedAt: at, Name: "acme", PrimaryInstallation: "eu-west",
		FailoverVersion: 1, Overrides: namespace.Overrides{Forced: false, Unlocked: false},
	}

	if err := s.CreateNamespace(t.Context(), ns); err != nil {
		t.Fatalf("create namespace: %v", err)
	}

	w := workspace.Workspace{
		NamespaceID: "", CreatedAt: at, UpdatedAt: at,
		Lock:        workspace.Lock{LockedAt: time.Time{}, ID: "", Holder: "", Reason: "", TokenID: "", JobID: ""},
		LastRelease: workspace.NoRelease(),
		ID:          workspace.ID("ws-swap-fail"),
		Ref:         workspace.Ref{Namespace: ns.Name, Name: "network"},
		Overrides:   namespace.Overrides{Forced: false, Unlocked: false},
		Revision:    1, Origin: identity.StateOrigin{Job: "", Commit: ""}, InCollection: false,
	}

	if err := s.CreateWorkspace(t.Context(), w, ns.Fence()); err != nil {
		t.Fatalf("create workspace: %v", err)
	}
}

// swapFailLiveRow is the live state of one break-glass account that a failed
// swap must keep.
type swapFailLiveRow struct {
	principal principal.Principal
	passkeys  []mfa.Passkey
}

func swapFailLiveRows(t *testing.T, s *Store) map[string]swapFailLiveRow {
	t.Helper()

	ids := swapFailLiveIDs()
	out := make(map[string]swapFailLiveRow, len(ids))

	for _, id := range ids {
		p, err := s.GetPrincipal(t.Context(), id)
		if err != nil {
			t.Fatalf("get principal %q: %v", id, err)
		}

		keys, err := s.Passkeys(t.Context(), id)
		if err != nil {
			t.Fatalf("list passkeys of %q: %v", id, err)
		}

		out[id] = swapFailLiveRow{principal: p, passkeys: keys}
	}

	return out
}

// checkSwapFailWorking checks the count of the working break-glass accounts of
// the live data.
func checkSwapFailWorking(t *testing.T, s *Store, want int64) {
	t.Helper()

	working, err := s.CountWorkingBreakGlass(t.Context(), swapFailTime().Add(time.Hour))
	if err != nil || working != want {
		t.Fatalf("working break-glass accounts = %d, %v; want %d", working, err, want)
	}
}
