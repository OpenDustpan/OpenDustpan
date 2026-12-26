package postgres_test

import (
	"bytes"
	"errors"
	"log/slog"
	"math"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/store/codec"
	"opendustpan.org/opendustpan/internal/store/postgres"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/workspace"
)

func publicationAttempt(
	t *testing.T,
	s *postgres.Store,
	sv workspace.StateVersion,
	fence namespace.Fence,
) workspace.StateVersion {
	t.Helper()

	ns, err := s.GetNamespace(t.Context(), fence.Namespace)
	if err != nil {
		t.Fatalf("GetNamespace = %v", err)
	}

	sv.Status = workspace.StatusFinalized
	sv.FinalizedAt = time.UnixMilli(unitStateWriteAtMs + 1000).UTC()
	sv.ClientEncrypted = workspace.ClientEncryptedNo
	sv.Content = blob.Key("namespaces/" + ns.ID.String() + "/tofu/" + sv.Workspace.String() + "/" +
		sv.ID.String() + "/a1")
	sv.Size = int64(len(unitStateContent))

	if _, err := s.RecordUploadAttempt(t.Context(), sv.ID, sv.Content, fence); err != nil {
		t.Fatalf("RecordUploadAttempt = %v", err)
	}

	return sv
}

func TestPublicationGeneration(t *testing.T) {
	t.Parallel()
	s := openUnitStateStore(t)
	fence, unit := unitStateTofuUnit(t, s)
	id := unit.UnitID()
	s.AssertPublicationForTest(t, id, "", 0)
	first := unitStateTofuFinalize(t, s, fence, unit)
	s.AssertPublicationForTest(t, id, first, 1)
	second := unitStateTofuForceUnlock(t, s, fence, unit)
	s.AssertPublicationForTest(t, id, second, 2)
}

func TestPublicationSameContent(t *testing.T) {
	t.Parallel()
	s := openUnitStateStore(t)
	fence, unit := unitStateTofuUnit(t, s)
	w := unitStateTofuLock(t, s, fence, unit)
	source := unitStateFinalize(t, s, unitStateTofuPending(t, s, fence, w), fence, "")
	sv := publicationAttempt(t, s, unitStateTofuRestored(t, s, fence, w, source), fence)
	version := sv.ID.String()
	e := stateOriginEntry(unit)
	e.At, e.ObjectID, e.Version = sv.FinalizedAt, unit.UnitID(), version

	e.Changes = []audit.Change{
		{Key: workspace.RestoreChangeFrom, Old: nil, New: source.ID.String(), Layer: "", TakesEffect: ""},
		{Key: workspace.RestoreChangeVersion, Old: nil, New: version, Layer: "", TakesEffect: ""},
	}
	if err := s.FinalizeRestore(t.Context(), sv, fence, &source.ID, e); err != nil {
		t.Fatal(err)
	}

	s.AssertPublicationForTest(t, unit.UnitID(), version, 2)
	unitStateTofuRelease(t, s, fence, unit)
	s.AssertPublicationForTest(t, unit.UnitID(), version, 2)
}

func TestPublicationStatusLookup(t *testing.T) {
	t.Parallel()
	s := openUnitStateStore(t)
	ctx := t.Context()
	fence, unit := unitStateTofuUnit(t, s)
	w := unitStateTofuLock(t, s, fence, unit)
	sv := publicationAttempt(t, s, unitStateTofuPending(t, s, fence, w), fence)

	s.DamagePublicationForTest(t, "ALTER TABLE state_versions RENAME COLUMN status TO unavailable")

	err := s.FinalizeStateVersion(ctx, sv, fence)
	if err == nil || !strings.Contains(err.Error(), "read state version:") {
		t.Fatalf("expected status read failure, got %v", err)
	}

	s.DamagePublicationForTest(t, "ALTER TABLE state_versions RENAME COLUMN unavailable TO status")
	s.DamagePublicationForTest(t, "UPDATE state_versions SET status = 'finalized' WHERE id = $1", sv.ID.String())
	// A status check must work without access to the outputs.
	s.DamagePublicationForTest(t, "ALTER TABLE state_versions RENAME COLUMN outputs TO unavailable")

	if err := s.FinalizeStateVersion(ctx, sv, fence); !errors.Is(err, workspace.ErrUploadDenied) {
		t.Fatalf("local finalized = %v, want upload denied", err)
	}

	missing := sv
	missing.ID = "absent"

	if err := s.FinalizeStateVersion(ctx, missing, fence); !errors.Is(err, workspace.ErrStateVersionNotFound) {
		t.Fatalf("absent = %v, want version not found", err)
	}

	changePublicationOwner(t, s, fence, sv, "owner")

	if err := s.FinalizeStateVersion(ctx, sv, fence); !errors.Is(err, workspace.ErrStateVersionNotFound) {
		t.Fatalf("foreign finalized = %v, want version not found", err)
	}

	s.AssertPublicationForTest(t, unit.UnitID(), "", 0)
}

func TestPublicationRefusal(t *testing.T) {
	t.Parallel()

	reasons := []string{
		"namespace", "owner", "overflow", "pointer", "foreign", "pending", "read", "lookup", "rollback", "stale",
	}
	for _, reason := range reasons {
		t.Run(reason, func(t *testing.T) {
			t.Parallel()
			s := openUnitStateStore(t)
			fence, unit := unitStateTofuUnit(t, s)
			w := unitStateTofuLock(t, s, fence, unit)

			first := publicationAttempt(t, s, unitStateTofuPending(t, s, fence, w), fence)
			if err := s.FinalizeStateVersion(t.Context(), first, fence); err != nil {
				t.Fatal(err)
			}

			sv := publicationAttempt(t, s, unitStateTofuRestored(t, s, fence, w, first), fence)
			refusePublication(t, s, sv, fence, reason)

			pending, err := s.GetStateVersion(t.Context(), sv.ID)
			if err != nil || pending.Status != workspace.StatusPending {
				t.Fatalf("pending status = %v, error = %v", pending.Status, err)
			}
		})
	}
}

func refusePublication(
	t *testing.T,
	s *postgres.Store,
	sv workspace.StateVersion,
	fence namespace.Fence,
	reason string,
) {
	t.Helper()

	d := &jobDomain{s: s}
	ctx := t.Context()
	id := sv.Workspace.String()
	current := sv.RestoredFrom
	pointer := current.String()
	generation := int64(1)
	want := codec.ErrCorruptRow

	switch reason {
	case "namespace":
		other, err := d.CreateNamespace(ctx, "other")
		if err != nil {
			t.Fatal(err)
		}

		fence = other
		want = workspace.ErrNotFound
	case "owner":
		changePublicationOwner(t, s, fence, sv, reason)

		if err := s.FinalizeRowForTest(ctx, sv); !errors.Is(err, workspace.ErrUploadDenied) {
			t.Fatalf("foreign update = %v, want upload denied", err)
		}

		want = workspace.ErrStateVersionNotFound
	case "foreign":
		changePublicationOwner(t, s, fence, sv, reason)
	case "overflow":
		generation = math.MaxInt64
		s.DamagePublicationForTest(t, "UPDATE workspaces SET state_generation = $1 WHERE id = $2", generation, id)
	case "pointer", "pending":
		current = "dangling"
		if reason == "pending" {
			current = sv.ID
		}

		pointer = current.String()
		s.DamagePublicationForTest(t, "UPDATE workspaces SET current_state_version_id = $1 WHERE id = $2", pointer, id)
	case "stale":
		current = ""
		want = workspace.ErrConcurrentModification
	default:
		breakPublicationDependency(t, s, reason)
	}

	err := s.FinalizeStateVersionExpecting(ctx, sv, fence, current)
	checkPublicationError(t, s, reason, err, want)
	s.AssertPublicationForTest(t, id, pointer, generation)
}

func changePublicationOwner(
	t *testing.T, s *postgres.Store, fence namespace.Fence, sv workspace.StateVersion, reason string,
) {
	t.Helper()

	ctx := t.Context()

	other, err := (&jobDomain{s: s}).CreateUnit(ctx, fence, "opentofu", "other")
	if err != nil {
		t.Fatal(err)
	}

	target := sv.ID
	if reason == "foreign" {
		target = sv.RestoredFrom
	}

	s.DamagePublicationForTest(
		t,
		"UPDATE state_versions SET workspace_id = $1 WHERE id = $2",
		other.UnitID(),
		target.String(),
	)
}

func breakPublicationDependency(t *testing.T, s *postgres.Store, reason string) {
	t.Helper()

	switch reason {
	case "lookup":
		s.DamagePublicationForTest(t, "ALTER TABLE state_versions RENAME COLUMN status TO unavailable")
	case "read":
		s.DamagePublicationForTest(t, "ALTER TABLE workspaces RENAME COLUMN state_generation TO unavailable")
	case "rollback":
		s.DamagePublicationForTest(t, "ALTER TABLE unit_state RENAME TO unavailable")
	default:
		t.Fatalf("unknown refusal %q", reason)
	}
}

func checkPublicationError(t *testing.T, s *postgres.Store, reason string, err, want error) {
	t.Helper()

	switch reason {
	case "lookup":
		if err == nil || !strings.Contains(err.Error(), "check current publication:") {
			t.Fatalf("expected pointer lookup failure, got %v", err)
		}

		s.DamagePublicationForTest(t, "ALTER TABLE state_versions RENAME COLUMN unavailable TO status")
	case "read":
		if err == nil || !strings.Contains(err.Error(), "read workspace publication:") {
			t.Fatalf("expected publication read failure, got %v", err)
		}

		s.DamagePublicationForTest(t, "ALTER TABLE workspaces RENAME COLUMN unavailable TO state_generation")
	case "rollback":
		if err == nil || !strings.Contains(err.Error(), "publish unit state:") {
			t.Fatalf("expected post-publication failure, got %v", err)
		}

		s.DamagePublicationForTest(t, "ALTER TABLE unavailable RENAME TO unit_state")
	default:
		if !errors.Is(err, want) {
			t.Fatalf("finalize = %v, want %v", err, want)
		}
	}
}

type releaseScope struct {
	current workspace.StateVersionID
	fence   namespace.Fence
	unit    identity.Object
}

func (scope releaseScope) check(
	t *testing.T, s *postgres.Store, released workspace.Workspace, sv workspace.StateVersion,
) {
	t.Helper()

	current, fence, unit := scope.current, scope.fence, scope.unit
	before := publicationAuditCount(t, s, fence.Namespace)
	wrongID, wrongNamespace, wrongName := released, released, released
	wrongID.ID = "other"
	wrongNamespace.Ref.Namespace = "other"
	wrongName.Ref.Name = "other"

	cases := []workspace.Workspace{wrongID, wrongNamespace, wrongName}
	for i := range cases {
		err := s.FenceAndUnlock(t.Context(), cases[i], sv, current, fence, stateOriginEntry(unit))
		if !errors.Is(err, workspace.ErrUploadDenied) {
			t.Fatalf("mismatched release = %v, want upload denied", err)
		}
	}

	if after := publicationAuditCount(t, s, fence.Namespace); after != before {
		t.Fatalf("audit count changed from %d to %d on refusal", before, after)
	}

	w, err := s.GetWorkspaceByID(t.Context(), released.ID)
	if err != nil || w.Lock.ID != sv.LockID || w.Revision != released.Revision-1 {
		t.Fatalf("lock or revision changed on refusal, error = %v", err)
	}
}

func publicationAuditCount(t *testing.T, s *postgres.Store, ns namespace.Name) int {
	t.Helper()

	list, err := s.List(t.Context(), ns, audit.Page{Size: 0, Before: 0})
	if err != nil || list.More {
		t.Fatalf("read full audit list: more = %v, error = %v", list.More, err)
	}

	return len(list.Entries)
}

func TestPublicationRefusesADeletedWorkspace(t *testing.T) {
	t.Parallel()
	s := openUnitStateStore(t)
	fence, unit := unitStateTofuUnit(t, s)
	w := unitStateTofuLock(t, s, fence, unit)
	sv := publicationAttempt(t, s, unitStateTofuPending(t, s, fence, w), fence)
	s.DamagePublicationForTest(t, "UPDATE workspaces SET deleted_at_ms = 1 WHERE id = $1", unit.UnitID())

	if err := s.FinalizeStateVersion(t.Context(), sv, fence); !errors.Is(err, workspace.ErrNotFound) {
		t.Fatalf("finalize = %v, want workspace not found", err)
	}

	s.DamagePublicationForTest(t, "UPDATE workspaces SET deleted_at_ms = NULL WHERE id = $1", unit.UnitID())
	s.AssertPublicationForTest(t, unit.UnitID(), "", 0)
}

// The error that a caller answers names no workspace, so the log line must.
func TestPublicationLogsADamagedWorkspace(t *testing.T) {
	t.Parallel()

	var logs bytes.Buffer

	s, _ := openUnitStateStoreWithLogger(t, slog.New(slog.NewTextHandler(&logs, nil)))
	fence, unit := unitStateTofuUnit(t, s)
	w := unitStateTofuLock(t, s, fence, unit)
	sv := publicationAttempt(t, s, unitStateTofuPending(t, s, fence, w), fence)
	s.DamagePublicationForTest(t, "UPDATE workspaces SET state_generation = 9223372036854775807, "+
		"current_state_version_id = 'sv-absent' WHERE id = $1", unit.UnitID())

	if err := s.FinalizeStateVersion(t.Context(), sv, fence); !errors.Is(err, codec.ErrCorruptRow) {
		t.Fatalf("finalize = %v, want a damaged row", err)
	}

	got := logs.String()
	if !strings.Contains(got, "level=ERROR") || !strings.Contains(got, "workspace="+unit.UnitID()) {
		t.Errorf("log = %q, want an error that names %s", got, unit.UnitID())
	}
}

// TestStateGenerationMatchesThePointer sends rows that break the rule of the
// table directly to the database.
func TestStateGenerationMatchesThePointer(t *testing.T) {
	t.Parallel()
	s := openUnitStateStore(t)
	fence, unit := unitStateTofuUnit(t, s)
	for _, set := range []string{
		"state_generation = 1", "current_state_version_id = 'sv-1'",
		"current_state_version_id = 'sv-1', state_generation = -1",
	} {
		if err := s.TryPublicationForTest(t, "UPDATE workspaces SET "+set+" WHERE id = $1", unit.UnitID()); err == nil {
			t.Errorf("the table accepted %s", set)
		}
	}
	unitStateTofuFinalize(t, s, fence, unit)
	err := s.TryPublicationForTest(t, "UPDATE workspaces SET state_generation = 0 WHERE id = $1", unit.UnitID())
	if err == nil {
		t.Error("the table accepted a current version with generation 0")
	}
}
