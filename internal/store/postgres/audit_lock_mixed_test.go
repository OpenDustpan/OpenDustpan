package postgres_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/claimplan/claimplantest"
	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/internal/store/postgres"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/workspace"
	"opendustpan.org/opendustpan/pkg/workspace/workspacetest"
)

// mixedWriters is the number of writes of each kind that TestAuditedWritesOfAllKinds
// starts at the same time.
const mixedWriters = 4

// auditedWrite is one write and the number of audit entries that it appends.
type auditedWrite struct {
	run     func(ctx context.Context) error
	entries int
}

// TestAuditedWritesOfAllKinds runs every kind of write that appends an audit
// entry in one namespace at the same time: the writes of a single table, a final
// state version that closes the job that waits for it, the end of a job, and
// grant changes, which take the lock of the scope @server first. Each write
// succeeds and has its entries. A sequence that two writes take, or a deadlock,
// is an error of a write.
func TestAuditedWritesOfAllKinds(t *testing.T) {
	t.Parallel()

	kinds := map[string]func(t *testing.T, s *postgres.Store, fence namespace.Fence, i int) auditedWrite{
		"final state":    mixedFinalState,
		"job end":        mixedJobEnd,
		"new grant":      mixedNewGrant,
		"end of a grant": mixedGrantEnd,
	}

	s := openUnitStateStore(t)
	d := &jobDomain{s: s}

	fence, err := d.CreateNamespace(t.Context(), "acme")
	if err != nil {
		t.Fatalf("CreateNamespace = %v", err)
	}

	writes := postgres.AuditRaceWritesForTest(t, s, fence, mixedWriters)
	want := len(writes)

	for _, prepare := range kinds {
		for i := range mixedWriters {
			w := prepare(t, s, fence, i)
			writes = append(writes, w.run)
			want += w.entries
		}
	}

	before := postgres.AuditCountForTest(t, s, "acme")

	if err := postgres.RunAtOnceForTest(t, writes); err != nil {
		t.Fatalf("writes at the same time: %v", err)
	}

	if got := postgres.AuditCountForTest(t, s, "acme") - before; got != want {
		t.Fatalf("audit entries = %d more, want %d of %d writes", got, want, len(writes))
	}
}

// TestFinalStatesThatEndClaims runs final state versions of several workspaces
// at the same time: the release of a workspace lock and the finalize of a version
// that was written without the lock. Each one closes the job that waits for it, which ends the
// claim of the job with an audit entry.
func TestFinalStatesThatEndClaims(t *testing.T) {
	t.Parallel()

	const writers = 8

	s := openUnitStateStore(t)
	d := &jobDomain{s: s}

	fence, err := d.CreateNamespace(t.Context(), "acme")
	if err != nil {
		t.Fatalf("CreateNamespace = %v", err)
	}

	writes := make([]func(ctx context.Context) error, 0, writers)
	for i := range writers / 2 {
		writes = append(writes, mixedFinalState(t, s, fence, i).run, mixedUnlockedFinal(t, s, fence, i).run)
	}

	before := postgres.AuditCountForTest(t, s, "acme")

	if err := postgres.RunAtOnceForTest(t, writes); err != nil {
		t.Fatalf("final states at the same time: %v", err)
	}

	if got := postgres.AuditCountForTest(t, s, "acme") - before; got != writers {
		t.Fatalf("audit entries = %d more, want one for each of %d claims", got, writers)
	}
}

// TestWritesNextToASharedLock holds the shared lock of the namespace, as each write
// that appends no audit entry does. No state write waits for it, also when the write
// ends a claim. So constant writes with no entry cannot hold up a state write.
func TestWritesNextToASharedLock(t *testing.T) {
	t.Parallel()

	s := openUnitStateStore(t)

	fence, err := (&jobDomain{s: s}).CreateNamespace(t.Context(), "acme")
	if err != nil {
		t.Fatalf("CreateNamespace = %v", err)
	}

	writes := postgres.AuditRaceWritesForTest(t, s, fence, 1)
	want := len(writes)

	for _, w := range []auditedWrite{mixedFinalState(t, s, fence, 0), mixedUnlockedFinal(t, s, fence, 0)} {
		writes = append(writes, w.run)
		want += w.entries
	}

	unit := mixedUnit(t, s, fence, "shared")
	before := postgres.AuditCountForTest(t, s, "acme")

	postgres.ShareNamespaceForTest(t, s, "acme")

	// The holder ends with the test. So a write that waits for it ends at the
	// statement timeout of the store, with an error.
	for i, write := range writes {
		if err := write(t.Context()); err != nil {
			t.Fatalf("write %d next to a shared lock = %v", i, err)
		}
	}

	// The helper takes the workspace lock and finalizes a version under it.
	unitStateTofuFinalize(t, s, fence, unit)

	if got := postgres.AuditCountForTest(t, s, "acme") - before; got != want {
		t.Fatalf("audit entries = %d more, want %d", got, want)
	}
}

// mixedUnit creates the workspace name of acme.
func mixedUnit(t *testing.T, s *postgres.Store, fence namespace.Fence, name string) identity.Object {
	t.Helper()

	unit, err := (&jobDomain{s: s}).CreateUnit(t.Context(), fence, "opentofu", name)
	if err != nil {
		t.Fatalf("CreateUnit = %v", err)
	}

	return unit
}

// mixedClaim stores a claim for a plan with no data source. The tests that
// finalize a state outside the job need a claim that allows that write.
func mixedClaim(t *testing.T, s *postgres.Store, fence namespace.Fence, unit identity.Object, id job.ID) {
	t.Helper()

	ws := workspace.ID(unit.UnitID())
	claim := workspace.Claim{
		NoState:          false,
		LastClientSerial: nil,
		ID: ident.NewID(
			"clm-",
		),
		WorkspaceID:    ws,
		Base:           "sv-base",
		Addresses:      []string{"null_resource.a"},
		Principal:      "al",
		JobID:          string(id),
		PlanID:         claimplantest.ManagedID(string(id)),
		StrictCase:     workspace.StrictNone,
		RefusalCase:    workspace.StrictNone,
		Trigger:        "",
		State:          workspace.ClaimAccepted,
		BlockerID:      "",
		OverlapAddress: "",
		StartedAt:      time.UnixMilli(1_750_000_000_000).UTC(),
		EndedAt:        time.Time{},
		LeaseEndsAt:    time.Time{},
		RenewedAt:      time.Time{},
	}

	err := s.WithClaims(t.Context(), ws, fence, func(tx workspace.ClaimTx) error {
		return tx.Insert(t.Context(), claim, workspacetest.AcceptEntry(fence))
	})
	if err != nil {
		t.Fatalf("insert the claim = %v", err)
	}
}

// mixedFinalState returns the lock release that makes the state version of a new
// workspace final. A delivered write-back job with a claim waits for that version.
func mixedFinalState(t *testing.T, s *postgres.Store, fence namespace.Fence, i int) auditedWrite {
	t.Helper()

	unit := mixedUnit(t, s, fence, fmt.Sprintf("final-%d", i))
	unitStateTofuFinalize(t, s, fence, unit)

	delivered := awaitingWriteBackJob(t, s, fence, unit)
	mixedClaim(t, s, fence, unit, delivered.ID)

	w, err := s.GetWorkspaceByID(t.Context(), workspace.ID(unit.UnitID()))
	if err != nil {
		t.Fatalf("get workspace = %v", err)
	}

	released := withTestRelease(w, time.UnixMilli(unitStateWriteAtMs+2000).UTC())

	return auditedWrite{entries: 1, run: func(ctx context.Context) error {
		return s.SaveWorkspace(ctx, released, fence)
	}}
}

// mixedUnlockedFinal returns the finalize of a state version that a new workspace
// takes without a lock, so the version is final at once. A delivered write-back job
// with a claim waits for it.
func mixedUnlockedFinal(t *testing.T, s *postgres.Store, fence namespace.Fence, i int) auditedWrite {
	t.Helper()

	unit := mixedUnit(t, s, fence, fmt.Sprintf("unlocked-%d", i))
	delivered := awaitingWriteBackJob(t, s, fence, unit)
	mixedClaim(t, s, fence, unit, delivered.ID)

	sv := unitStatePending(t, unlockedForWrites(t, s, fence, unit))
	if err := s.CreateStateVersion(t.Context(), sv, fence, unitStatePendingCap); err != nil {
		t.Fatalf("CreateStateVersion = %v", err)
	}

	sv = publicationAttempt(t, s, sv, fence)

	return auditedWrite{entries: 1, run: func(ctx context.Context) error {
		return s.FinalizeStateVersion(ctx, sv, fence)
	}}
}

// mixedJobEnd returns the cancel of a queued job that has a claim. It appends the
// entry of the cancel and the entry of the claim.
func mixedJobEnd(t *testing.T, s *postgres.Store, fence namespace.Fence, i int) auditedWrite {
	t.Helper()

	unit := mixedUnit(t, s, fence, fmt.Sprintf("job-%d", i))
	queued := queuedWriteBackJob(t, s, fence, unit)
	mixedClaim(t, s, fence, unit, queued.ID)

	cancel := job.Change{
		Job:           queued.ID,
		Version:       queued.Version,
		Event:         job.EventCancel,
		Wait:          job.WaitNone,
		Reason:        "",
		Dispatch:      nil,
		PlanNotBefore: time.Time{},
		Executor:      "",
		Claim:         nil,
		Delivery:      nil,
		MergedAt:      time.Time{},
		Approval:      nil,
		End:           nil,
	}

	return auditedWrite{entries: 2, run: func(ctx context.Context) error {
		_, err := s.Jobs().Apply(ctx, cancel, fence, []audit.Entry{stateOriginEntry(unit)})

		return err
	}}
}

func mixedGrant(i int) access.Grant {
	return access.Grant{
		ExpiresAt: nil, CreatedAt: time.UnixMilli(unitStateWriteAtMs).UTC(), Condition: nil,
		Object: identity.NamespaceObject("acme"), ID: ident.NewID("grt-"), Role: access.RoleViewer, CreatedBy: "admin",
		Subject: access.Subject{Kind: access.SubjectPrincipal, ID: fmt.Sprintf("prn-mixed-%d", i)},
	}
}

func mixedGrantEntry(g access.Grant) audit.Entry {
	e := stateOriginEntry(identity.NamespaceObject("acme"))
	e.Namespace, e.Object = "acme", access.GrantIDRef(g.ID)

	return e
}

func mixedNewGrant(_ *testing.T, s *postgres.Store, fence namespace.Fence, i int) auditedWrite {
	g := mixedGrant(i)

	return auditedWrite{entries: 1, run: func(ctx context.Context) error {
		return s.CreateGrant(ctx, g, fence, mixedGrantEntry(g), nil)
	}}
}

func mixedGrantEnd(t *testing.T, s *postgres.Store, fence namespace.Fence, i int) auditedWrite {
	t.Helper()

	g := mixedGrant(mixedWriters + i)
	if err := s.CreateGrant(t.Context(), g, fence, mixedGrantEntry(g), nil); err != nil {
		t.Fatalf("CreateGrant = %v", err)
	}

	return auditedWrite{entries: 1, run: func(ctx context.Context) error {
		return s.RevokeGrant(ctx, g.ID, fence, mixedGrantEntry(g), nil)
	}}
}
