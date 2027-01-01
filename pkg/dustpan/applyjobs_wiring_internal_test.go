package dustpan

import (
	"context"
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// wiredWorkspaces is a workspace store that knows the one workspace ws-1. Any
// other call panics.
type wiredWorkspaces struct {
	workspace.Store
}

func (wiredWorkspaces) GetWorkspaceByID(_ context.Context, id workspace.ID) (workspace.Workspace, error) {
	var w workspace.Workspace

	if id != "ws-1" {
		return w, workspace.ErrNotFound
	}

	w.ID, w.Ref = id, workspace.Ref{Namespace: "acme", Name: "web"}

	return w, nil
}

// wiredVersions is a state store that no test reaches: a call panics.
type wiredVersions struct {
	workspace.StateStore
}

// wiredJobs is a job store that only reads.
type wiredJobs struct {
	job.Store

	reader fakeJobReader
}

func (s wiredJobs) Get(ctx context.Context, id job.ID) (job.Job, error) {
	return s.reader.Get(ctx, id)
}

// wiredClockClaims is a memory claim store with the clock that a built-in store reads.
type wiredClockClaims struct {
	*workspace.MemoryClaimStore
}

// DatabaseNow implements blob.DatabaseClock.
func (wiredClockClaims) DatabaseNow(ctx context.Context) (time.Time, error) {
	return time.Unix(1, 0).UTC(), ctx.Err()
}

// TestClaimRegistryReadsTheJob calls the registry that the server builds, with no
// handler before it. A registry with no reader gives another error for the plan
// job. A reader that lets each job pass reaches the state store and panics.
func TestClaimRegistryReadsTheJob(t *testing.T) {
	t.Parallel()

	unit, err := identity.UnitObject(workspace.InventoryTool, "acme", "web")
	if err != nil {
		t.Fatal(err)
	}

	jobOf := func(id job.ID, change func(*job.Job)) job.Job {
		j := testPlanJob(id, 0)
		j.Spec.Unit = unit.WithUnitID("ws-1")
		change(&j)

		return j
	}

	jobs := map[job.ID]job.Job{
		"job-plan":  jobOf("job-plan", func(j *job.Job) { j.Phases = j.Phases[:1] }),
		"job-ended": jobOf("job-ended", func(j *job.Job) { j.State = job.StateFailed }),
		"job-other": jobOf("job-other", func(j *job.Job) { j.Spec.Unit = unit.WithUnitID("ws-2") }),
	}

	cfg := defaultSettings()
	cfg.workspaceStore, cfg.stateStore = wiredWorkspaces{Store: nil}, wiredVersions{StateStore: nil}
	cfg.jobStore = wiredJobs{Store: nil, reader: fakeJobReader{jobs: jobs}}

	var svc services

	registry, err := newClaimRegistry(cfg, svc, wiredClockClaims{
		MemoryClaimStore: workspace.NewMemoryClaimStore(wiredWorkspaces{Store: nil}),
	})
	if err != nil {
		t.Fatal(err)
	}

	for id, want := range map[string]error{
		"job-plan": workspace.ErrClaimNoApply, "job-ended": identity.ErrDenied,
		"job-other": identity.ErrDenied, "job-missing": identity.ErrDenied,
	} {
		var req workspace.RegisterClaimRequest

		req.WorkspaceID, req.Base, req.Addresses = "ws-1", "sv-1", []string{"aws_instance.a"}
		req.Principal, req.JobID, req.ViaJobToken = "ada", id, true

		_, err := registry.Register(t.Context(), &req, namespace.Fence{Namespace: "acme", FailoverVersion: 1})
		if !errors.Is(err, want) {
			t.Errorf("claim of %s = %v, want %v", id, err, want)
		}
	}
}
