package storetest

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/stucktest"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/inventory"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/stack"
	"opendustpan.org/opendustpan/pkg/workspace"
	"opendustpan.org/opendustpan/pkg/workspace/workspacetest"
)

// sweeps is the number of sweeps that run at the same time.
const sweeps = 2

// openLock is a sweep lock that lets every sweep in, as a database does for a
// moment after a failover: the lock of the old primary is gone, and the first
// sweep has not checked its lock yet.
type openLock struct{}

func (openLock) TryLockSweep(context.Context) (func(context.Context) error, func(), error) {
	return func(context.Context) error { return nil }, func() {}, nil
}

// meeting holds each sweep at its first call until every sweep arrived, so
// all of them work on the same page.
type meeting struct {
	arrive *sync.WaitGroup
	once   sync.Once
}

func (m *meeting) wait() {
	m.once.Do(func() {
		m.arrive.Done()
		m.arrive.Wait()
	})
}

// sweepTools is the tool port of one sweep over the services of a rig. purge
// and blobs meet the other sweep.
type sweepTools struct {
	purge, blobs *meeting
	rig          *blobDeleteRig
}

// stackTool and workspaceTool are the two tools of a sweep.
type (
	stackTool     struct{ *sweepTools }
	workspaceTool struct{ *sweepTools }
)

func (s stackTool) PurgeExpired(
	ctx context.Context, ns namespace.Name, unitID string, dueBy time.Time, e audit.Entry,
) error {
	s.purge.wait()

	nsID, err := s.rig.stacks.PurgeExpired(ctx, ns, stack.ID(unitID), dueBy, e)
	if err != nil {
		return asNotFound(err, stack.ErrNotFound)
	}

	return s.rig.updates.DeleteStackBlobs(ctx, nsID, stack.ID(unitID))
}

func (s stackTool) DeletePurgedBlobs(ctx context.Context, ns namespace.ID, unitID string) error {
	s.blobs.wait()

	return s.rig.updates.DeleteStackBlobs(ctx, ns, stack.ID(unitID))
}

func (s workspaceTool) PurgeExpired(
	ctx context.Context, ns namespace.Name, unitID string, dueBy time.Time, e audit.Entry,
) error {
	s.purge.wait()

	nsID, err := s.rig.workspaces.PurgeExpired(ctx, ns, workspace.ID(unitID), dueBy, e)
	if err != nil {
		return asNotFound(err, workspace.ErrNotFound)
	}

	return s.rig.workspaces.DeletePurgedBlobs(ctx, nsID, workspace.ID(unitID))
}

func (s workspaceTool) DeletePurgedBlobs(ctx context.Context, ns namespace.ID, unitID string) error {
	s.blobs.wait()

	return s.rig.workspaces.DeletePurgedBlobs(ctx, ns, workspace.ID(unitID))
}

// asNotFound maps the sentinel of a tool to the one of the sweep port.
func asNotFound(err, sentinel error) error {
	if errors.Is(err, sentinel) {
		return fmt.Errorf("purge: %w", inventory.ErrNotFound)
	}

	return err
}

// RunTwoSweeps runs two retention sweeps at the same time over the same deleted
// units, with a lock that lets both in. Each unit is purged by one sweep and
// skipped by the other, no call fails, and no blob and no blob purge record
// stays.
func RunTwoSweeps(t *testing.T, newStore BlobDeleteFactory) {
	t.Helper()

	const stacks = 12

	r := newBlobDeleteRig(t, newStore(t))
	keys := r.seedDeletedUnits(t, stacks)

	var (
		wg      sync.WaitGroup
		purge   sync.WaitGroup
		blobs   sync.WaitGroup
		results [sweeps]inventory.SweepResult
		errs    [sweeps]error
	)

	purge.Add(sweeps)
	blobs.Add(sweeps)

	for i := range sweeps {
		tools := &sweepTools{
			purge: &meeting{arrive: &purge, once: sync.Once{}}, blobs: &meeting{arrive: &blobs, once: sync.Once{}},
			rig: r,
		}

		sweeper, err := inventory.NewSweeper(inventory.SweeperConfig{
			Expired: r.store, BlobPurges: r.store, Lock: openLock{},
			Tools:  map[string]inventory.SweepTool{"pulumi": stackTool{tools}, "opentofu": workspaceTool{tools}},
			Logger: slog.New(slog.DiscardHandler),
			// Past the retention of each unit and past the grace of each record.
			Now: func() time.Time { return time.Now().Add(2 * inventory.DeletedRetention) },
		})
		if err != nil {
			t.Fatalf("new sweeper: %v", err)
		}

		wg.Go(func() { results[i], errs[i] = sweeper.Sweep(t.Context(), r.blobDeleteEntry("unit:purge", "server")) })
	}

	waitForSweeps(t, &wg)

	purged := make([]string, 0, stacks+1)

	for i, res := range results {
		if errs[i] != nil || res.Failed != 0 || res.PendingBlobPurges != 0 {
			t.Errorf("sweep %d = %+v, %v, want no failure and no pending record", i, res, errs[i])
		}

		for _, d := range res.Purged {
			purged = append(purged, d.UnitID)
		}
	}

	slices.Sort(purged)

	if unique := slices.Compact(slices.Clone(purged)); len(purged) != stacks+1 || len(unique) != stacks+1 {
		t.Errorf("the sweeps purged %d units, %d of them different, want %d", len(purged), len(unique), stacks+1)
	}

	if skipped := results[0].Skipped + results[1].Skipped; skipped != stacks+1 {
		t.Errorf("the sweeps skipped %d units, want %d", skipped, stacks+1)
	}

	r.requireRecords(t, 0, "after two sweeps at once")
	r.requireDeleted(t, keys, "after two sweeps at once")
}

// waitForSweeps waits for wg. The limit only ends a stuck test.
func waitForSweeps(t *testing.T, wg *sync.WaitGroup) {
	t.Helper()

	done := make(chan struct{})

	go func() {
		wg.Wait()
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(stucktest.Start(t).Remaining()):
		t.Fatal("two sweeps at once did not end")
	}
}

// seedDeletedUnits makes n deleted stacks and one deleted workspace, each with
// a blob, and returns the keys of the blobs.
func (r *blobDeleteRig) seedDeletedUnits(t *testing.T, n int) []blob.Key {
	t.Helper()

	w, keys := r.seedWorkspace(t)

	entry := r.blobDeleteEntry("unit:manage", "opentofu:acme/network")
	if err := workspacetest.CheckedDelete(t.Context(), r.workspaces, w.Ref, entry); err != nil {
		t.Fatalf("delete workspace: %v", err)
	}

	for i := range n {
		name := "dev-" + strconv.Itoa(i)
		c, stackKeys := r.seedNamedPurgeable(t, name)

		err := r.store.ForceDeleteStack(t.Context(), c.ref, r.ns.Fence(), inventory.Deletion{
			Entry: r.blobDeleteEntry("unit:manage", "pulumi:acme/web/"+name), PurgeAfter: purgeAt(),
		})
		if err != nil {
			t.Fatalf("delete stack %s: %v", name, err)
		}

		keys = append(keys, stackKeys...)
	}

	return keys
}
