package stack_test

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/inventory"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/stack"
)

// forcedStacks is the store of the delete tests with a count of the forced
// deletes that reach it.
type forcedStacks struct {
	*deleteStacks

	forced atomic.Int64
}

func (m *forcedStacks) ForceDeleteStack(
	ctx context.Context, ref stack.Ref, fence namespace.Fence, d inventory.Deletion,
) error {
	m.forced.Add(1)

	return m.deleteStacks.ForceDeleteStack(ctx, ref, fence, d)
}

// newForcedService returns a stack service whose latest checkpoint is the
// result of export, over a store that counts the forced deletes.
func newForcedService(t *testing.T, export deleteExportResult) (*stack.Service, *forcedStacks, stack.Ref) {
	t.Helper()

	base := newDeleteFixture(t, []deleteExportResult{export}, nil)
	store := &forcedStacks{deleteStacks: base.store, forced: atomic.Int64{}}

	now := time.Date(2026, time.October, 12, 12, 0, 0, 0, time.UTC)
	ns := namespace.Namespace{
		ID: namespace.NewID(), CreatedAt: now, Name: "acme", PrimaryInstallation: "local", FailoverVersion: 1,
		Overrides: namespace.Overrides{Forced: false, Unlocked: false},
	}

	namespaces, err := namespace.NewService(namespace.Config{
		Store: &memNamespaces{ns: ns, reads: atomic.Int64{}}, Now: func() time.Time { return now },
		Installation: "local",
	})
	if err != nil {
		t.Fatalf("namespace service: %v", err)
	}

	svc, err := stack.NewService(stack.Config{
		Store: store, Namespaces: namespaces, Now: func() time.Time { return now },
		State: &deleteState{mu: sync.Mutex{}, queue: []deleteExportResult{export}, calls: 0}, Retention: 0,
		ManualLocks: nil,
		JobWrites:   nil,
	})
	if err != nil {
		t.Fatalf("new service: %v", err)
	}

	return svc, store, base.ref
}

// TestForceDeleteOfAStackWithResourcesNeedsTheOverride sends hostile audit
// actions straight to the service, as a caller that skipped the
// authorization would. Only the exact action unit:delete-forced deletes a
// stack that still manages resources.
func TestForceDeleteOfAStackWithResourcesNeedsTheOverride(t *testing.T) {
	t.Parallel()

	ref, err := stack.ParseRef("acme", "web", "prod")
	if err != nil {
		t.Fatalf("parse ref: %v", err)
	}

	resourced := exportedCheckpoint(deleteInlineCheckpoint(ref, "u1", deleteResourcedDeployment))
	unreadable := unreadableExport(deleteUnreadableRow(ref, "u2", deleteResourcedDeployment),
		stack.ErrCheckpointUnavailable)

	hostile := []string{
		"", "unit:manage", "unit:write-forced", "unit:delete-forced ", " unit:delete-forced",
		"UNIT:DELETE-FORCED", "unit:delete-forced\n", "unit:delete", "unit:purge",
	}

	for _, export := range map[string]deleteExportResult{"resources": resourced, "unreadable": unreadable} {
		for _, action := range hostile {
			t.Run(action, func(t *testing.T) {
				t.Parallel()

				svc, store, ref := newForcedService(t, export)
				entry := deleteEntry()
				entry.Action = action

				if err := svc.ForceDelete(t.Context(), ref, entry); !errors.Is(err, stack.ErrDeleteOverride) {
					t.Fatalf("ForceDelete with action %q = %v, want ErrDeleteOverride", action, err)
				}

				if n := store.forced.Load(); n != 0 {
					t.Fatalf("forced deletes = %d, want 0", n)
				}
			})
		}
	}
}

// TestForceDeleteWithTheOverrideDeletes checks the allowed paths: the exact
// action on a stack with resources, and unit:manage on a stack with none.
func TestForceDeleteWithTheOverrideDeletes(t *testing.T) {
	t.Parallel()

	ref, err := stack.ParseRef("acme", "web", "prod")
	if err != nil {
		t.Fatalf("parse ref: %v", err)
	}

	cases := map[string]struct {
		export deleteExportResult
		action string
	}{
		"resources with the override": {
			export: exportedCheckpoint(deleteInlineCheckpoint(ref, "u1", deleteResourcedDeployment)),
			action: "unit:delete-forced",
		},
		"no resources with unit:manage": {
			export: exportedCheckpoint(deleteInlineCheckpoint(ref, "u1", deleteEmptyDeployment)),
			action: "unit:manage",
		},
		"no checkpoint with unit:manage": {export: failedExport(stack.ErrNoState), action: "unit:manage"},
	}

	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			svc, store, ref := newForcedService(t, c.export)
			entry := deleteEntry()
			entry.Action = c.action

			if err := svc.ForceDelete(t.Context(), ref, entry); err != nil {
				t.Fatalf("ForceDelete = %v, want nil", err)
			}

			if n := store.forced.Load(); n != 1 {
				t.Fatalf("forced deletes = %d, want 1", n)
			}
		})
	}
}

// TestForceDeleteFailsClosedWhenItCannotCount checks that a read failure of
// the checkpoint refuses the forced delete.
func TestForceDeleteFailsClosedWhenItCannotCount(t *testing.T) {
	t.Parallel()

	svc, store, ref := newForcedService(t, failedExport(errDeleteCheckpointBoom))

	if err := svc.ForceDelete(t.Context(), ref, deleteEntry()); !errors.Is(err, errDeleteCheckpointBoom) {
		t.Fatalf("ForceDelete = %v, want the read failure", err)
	}

	if n := store.forced.Load(); n != 0 {
		t.Fatalf("forced deletes = %d, want 0", n)
	}
}

// TestHasResourcesCountsTheLatestCheckpoint checks the read that the handler
// asks before it checks the override.
func TestHasResourcesCountsTheLatestCheckpoint(t *testing.T) {
	t.Parallel()

	ref, err := stack.ParseRef("acme", "web", "prod")
	if err != nil {
		t.Fatalf("parse ref: %v", err)
	}

	cases := map[string]struct {
		export deleteExportResult
		want   bool
	}{
		"resources":     {exportedCheckpoint(deleteInlineCheckpoint(ref, "u1", deleteResourcedDeployment)), true},
		"no resources":  {exportedCheckpoint(deleteInlineCheckpoint(ref, "u1", deleteEmptyDeployment)), false},
		"no checkpoint": {failedExport(stack.ErrNoState), false},
		"unreadable": {
			unreadableExport(deleteUnreadableRow(ref, "u2", deleteResourcedDeployment), stack.ErrCheckpointUnavailable),
			true,
		},
	}

	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			svc, _, ref := newForcedService(t, c.export)

			got, err := svc.HasResources(t.Context(), ref)
			if err != nil || got != c.want {
				t.Fatalf("HasResources = %t, %v, want %t", got, err, c.want)
			}
		})
	}
}
