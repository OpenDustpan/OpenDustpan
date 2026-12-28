package storetest

import (
	"context"
	"errors"
	"testing"

	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/maintenance"
	"opendustpan.org/opendustpan/pkg/workspace"
	"opendustpan.org/opendustpan/pkg/workspace/workspacetest"
)

// errSwapFault is the failure that the swap fault cases inject.
var errSwapFault = errors.New("injected failure of the swap")

// SwapFaultStore is a store with the ports of the swap fault cases.
type SwapFaultStore interface {
	RestoreStore
	StagedAreaStore
	ClaimTouchStore
}

// SwapFault is one place where a store test fails a swap, after the swap
// changed its data.
type SwapFault struct {
	Name string
	// Install arms the hook of the store at this place.
	Install func(hook func(context.Context) error)
}

// CheckSwapRetryAfterFaults proves that a swap that fails at each place of
// faults, one try after the other, changes nothing that the next try starts
// from. The data has a workspace with a state version, so the swap derives
// rows from it, and a live runner credential that the backup does not know, so
// the swap writes an audit entry. After the last try, which has no failure,
// each change of the swap is in the data one time. keepAccess selects the kind
// of restore. Each call needs a new store.
func CheckSwapRetryAfterFaults(t *testing.T, s SwapFaultStore, ports RunnerPorts, faults []SwapFault, keepAccess bool) {
	t.Helper()

	ctx := t.Context()
	seeded := seedTwoStateVersions(t, s)
	staged := StageRestoreArea(t, s)

	// The runner joins after the export, in normal operation.
	if err := s.SetState(ctx, maintenance.StateNormal); err != nil {
		t.Fatalf("leave maintenance mode: %v", err)
	}

	joined := joinBackupRunner(t, ports, mustGetNamespace(t, s, seeded.ns.Name), "linux-1")
	issueRunnerCredentials(t, s, ports, joined.pool, joined.runner)

	if err := s.SetState(ctx, maintenance.StateMaintenance); err != nil {
		t.Fatalf("enter maintenance mode: %v", err)
	}

	before := mustGetNamespace(t, s, seeded.ns.Name)

	for _, fault := range faults {
		failSwapOnce(t, s, staged, fault, keepAccess)

		if got := mustGetNamespace(t, s, seeded.ns.Name); got.FailoverVersion != before.FailoverVersion {
			t.Fatalf("%s: live failover version = %d, want %d: a failed swap changed the live data",
				fault.Name, got.FailoverVersion, before.FailoverVersion)
		}
	}

	if _, err := s.ApplyRestoreArea(ctx, staged.Swap, staged.Area, backup.PlainSwap(keepAccess)); err != nil {
		t.Fatalf("swap after %d failed tries: %v", len(faults), err)
	}

	after := mustGetNamespace(t, s, seeded.ns.Name)
	if after.FailoverVersion != before.FailoverVersion+1 {
		t.Errorf("failover version after the restore = %d, want %d: one increment for one restore",
			after.FailoverVersion, before.FailoverVersion+1)
	}

	if got := len(runnerDropEntries(t, s)); got != 1 {
		t.Errorf("audit entries of the dropped runner credentials = %d, want 1 for one restore", got)
	}

	// The store refuses a claim in maintenance mode.
	if err := s.SetState(ctx, maintenance.StateNormal); err != nil {
		t.Fatalf("leave maintenance mode after the restore: %v", err)
	}

	checkClaimTouchOfRestore(t, s, seeded)
}

// failSwapOnce runs one try of the swap of staged that fails at fault.
func failSwapOnce(t *testing.T, s SwapFaultStore, staged StagedArea, fault SwapFault, keepAccess bool) {
	t.Helper()

	fault.Install(func(context.Context) error { return errSwapFault })

	_, err := s.ApplyRestoreArea(t.Context(), staged.Swap, staged.Area, backup.PlainSwap(keepAccess))

	fault.Install(nil)

	if !errors.Is(err, errSwapFault) {
		t.Fatalf("%s: swap = %v, want the injected failure", fault.Name, err)
	}
}

// checkClaimTouchOfRestore proves that the restore recorded its claim touch
// for the workspace of seeded: a claim on the older version is stale.
func checkClaimTouchOfRestore(t *testing.T, s SwapFaultStore, seeded twoStateVersions) {
	t.Helper()

	registry, err := workspace.NewClaimRegistry(workspace.ClaimRegistryConfig{
		Workspaces: s, Versions: s, Deleted: nil, Manual: nil, Plans: nil, CheckApplyJob: nil,
		Store: s, Now: nil, Lease: 0,
	})
	if err != nil {
		t.Fatalf("registry: %v", err)
	}

	fence := mustGetNamespace(t, s, seeded.ns.Name).Fence()

	_, err = registry.Register(t.Context(), &workspace.RegisterClaimRequest{
		ViaJobToken: false, WorkspaceID: seeded.ws, Base: seeded.older, Addresses: []string{"aws_instance.a"},
		Replace: false, Principal: "ada", JobID: "", Trigger: "", Audit: workspacetest.AcceptEntry(fence),
	}, fence)

	touched, ok := errors.AsType[*workspace.TouchedBaseError](err)
	if !ok || touched == nil || touched.Version != seeded.current {
		t.Errorf("claim on a base before the restore = %v, want a TouchedBaseError of %s", err, seeded.current)
	}
}
