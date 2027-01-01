package maintenance_test

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/placementtest"
	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/backup/blobguard/blobguardtest"
	"opendustpan.org/opendustpan/pkg/maintenance"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/secret/secrettest"
	"opendustpan.org/opendustpan/pkg/stack"
	"opendustpan.org/opendustpan/pkg/stack/stacktest"
	"opendustpan.org/opendustpan/pkg/workspace"
	"opendustpan.org/opendustpan/pkg/workspace/workspacetest"
)

// racingState is the real store with a hook that runs before the
// compare-and-set of an enter, as an update that starts between the check
// and the write does.
type racingState struct {
	*sqlite.Store

	beforeSetIf func()
}

func (r *racingState) EnterMaintenance(ctx context.Context) (int64, error) {
	if fn := r.beforeSetIf; fn != nil {
		r.beforeSetIf = nil

		fn()
	}

	return r.Store.EnterMaintenance(ctx)
}

// realStack is the real store with the services that a forced enter works on.
type realStack struct {
	st         *sqlite.Store
	namespaces *namespace.Service
	stacks     *stack.Service
	updates    *stack.Updates
	workspaces *workspace.Service
}

func newRealStack(t *testing.T) *realStack {
	t.Helper()

	ctx := t.Context()

	st, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "dustpan.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}

	t.Cleanup(func() {
		if closeErr := st.Close(); closeErr != nil {
			t.Errorf("close store: %v", closeErr)
		}
	})

	namespaces, err := namespace.NewService(namespace.Config{Store: st, Now: nil, Installation: testRegion})
	if err != nil {
		t.Fatalf("namespace service: %v", err)
	}

	if _, createErr := namespaces.Create(ctx, testNamespace); createErr != nil {
		t.Fatalf("create namespace: %v", createErr)
	}

	stacks, err := stack.NewService(
		stack.Config{
			Store:       st,
			Namespaces:  namespaces,
			Now:         nil,
			State:       nil,
			Retention:   0,
			ManualLocks: nil,
		},
	)
	if err != nil {
		t.Fatalf("stack service: %v", err)
	}

	updates, err := stack.NewUpdates(stack.UpdatesConfig{
		SupersededGrace: nil,
		CheckpointSweep: stacktest.CheckpointSweep(t),
		Membership:      stacktest.PlacedAll(),
		Sealer:          secrettest.NewMemorySealer(),
		BlobGuard:       blobguardtest.None{},
		ManualLocks:     nil,
		JobWrites:       nil, Updates: st, Tokens: nil, Checkpoints: st, Events: st, Namespaces: namespaces,
		Stacks: stacks, Blobs: newTestBlobs(t), Now: nil, Logger: nil, MaxCheckpointBytes: 0, Journal: nil,
		Replayer: nil, Refusals: stacktest.NewRefusals(), OnDeleteWait: nil,
	})
	if err != nil {
		t.Fatalf("update service: %v", err)
	}

	workspaces, err := workspace.NewService(workspace.Config{
		BlobSweep:   workspacetest.BlobSweep(t),
		BlobGuard:   blobguardtest.None{},
		ManualLocks: nil, JobWrites: nil, Workspaces: st, States: st, Blobs: newTestBlobs(t), Namespaces: namespaces,
		OutOfScope: workspacetest.NewRefusals(),
		Sealer:     stubSealer{}, Logger: nil, Now: nil, MaxStateBytes: 0, MaxPendingVersions: 0, Retention: 0,
		OnDeleteWait: nil,
	})
	if err != nil {
		t.Fatalf("workspace service: %v", err)
	}

	return &realStack{st: st, namespaces: namespaces, stacks: stacks, updates: updates, workspaces: workspaces}
}

// startUpdate creates a stack and starts an update on it.
func (r *realStack) startUpdate(t *testing.T, name string) {
	t.Helper()

	ctx := t.Context()

	ref, err := stack.ParseRef(testNamespace.String(), "web", name)
	if err != nil {
		t.Fatalf("parse stack reference: %v", err)
	}

	ns, err := r.namespaces.Get(ctx, testNamespace)
	if err != nil {
		t.Fatalf("get namespace: %v", err)
	}

	place := placementtest.Stack(t, r.st, ns.Fence())

	_, createErr := r.stacks.CreatePlaced(ctx, ref, nil, place)
	if createErr != nil {
		t.Fatalf("create stack %s: %v", name, createErr)
	}

	plan := stack.Plan{
		Kind:         stack.KindUpdate,
		DryRun:       false,
		CreatedBy:    "",
		RestoredFrom: 0,
		GitHead:      "",
		GateBasis:    "",
	}

	u, err := r.updates.Create(ctx, ref, plan)
	if err != nil {
		t.Fatalf("create update of %s: %v", name, err)
	}

	if _, startErr := r.updates.Start(ctx, ref, u.ID); startErr != nil {
		t.Fatalf("start update of %s: %v", name, startErr)
	}
}

func (r *realStack) service(t *testing.T, state maintenance.Store) *maintenance.Service {
	t.Helper()

	service, err := maintenance.NewService(maintenance.Config{
		Store: state, Namespaces: r.namespaces, Stacks: r.stacks, Updates: r.updates, Workspaces: r.workspaces,
		Jobs: nil, Hold: nil,
	})
	if err != nil {
		t.Fatalf("maintenance service: %v", err)
	}

	return service
}

func (r *realStack) wantState(t *testing.T, label string, want maintenance.State) {
	t.Helper()

	if got, err := r.st.GetState(t.Context()); err != nil || got != want {
		t.Fatalf("state %s = %q, %v, want %q without error", label, got, err, want)
	}
}

// TestForceEnterWithRacedStartOnTheRealStore proves, with the checked writes
// of a real store, that a forced enter whose write raced an update start
// does not fail on a refused cancel: the attempt moves back to normal, the
// next attempt cancels the new update before the write, and the answer names
// both updates.
func TestForceEnterWithRacedStartOnTheRealStore(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	rs := newRealStack(t)
	raced := false
	state := &racingState{Store: rs.st, beforeSetIf: func() {
		if !raced {
			raced = true

			rs.startUpdate(t, "staging")
		}
	}}
	service := rs.service(t, state)

	rs.startUpdate(t, "prod")

	res, err := service.Enter(ctx, true)
	if err != nil {
		t.Fatalf("force enter with a raced start: %v", err)
	}

	want := []string{"pulumi:acme/web/prod", "pulumi:acme/web/staging"}
	if !slices.Equal(res.Canceled, want) {
		t.Fatalf("force enter canceled = %v, want %v", res.Canceled, want)
	}

	rs.wantState(t, "after the enter", maintenance.StateMaintenance)
}

// instance returns the maintenance service of one server on the store of r,
// with the job list of that server.
func (r *realStack) instance(t *testing.T, jobs maintenance.Jobs) *maintenance.Service {
	t.Helper()

	svc, err := maintenance.NewService(maintenance.Config{
		Store: r.st, Namespaces: r.namespaces, Stacks: r.stacks, Updates: r.updates, Workspaces: r.workspaces,
		Jobs: jobs, Hold: nil,
	})
	if err != nil {
		t.Fatalf("maintenance service: %v", err)
	}

	return svc
}

// mustEnter enters maintenance mode on other without force.
func mustEnter(t *testing.T, other *maintenance.Service) {
	t.Helper()

	if _, err := other.Enter(t.Context(), false); err != nil {
		t.Errorf("enter on the other instance: %v", err)
	}
}

// TestMoveBackKeepsTheModeOfAnotherInstance proves that an enter that finds
// work after its write, and moves back, ends no maintenance mode that another
// instance answered to its caller.
func TestMoveBackKeepsTheModeOfAnotherInstance(t *testing.T) {
	t.Parallel()

	for name, act := range map[string]func(t *testing.T, other *maintenance.Service){
		"the other instance finds the mode on": mustEnter,
		"the other instance leaves and enters again": func(t *testing.T, other *maintenance.Service) {
			t.Helper()

			if err := other.Leave(t.Context()); err != nil {
				t.Errorf("leave on the other instance: %v", err)
			}

			mustEnter(t, other)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			r := newRealStack(t)
			other := r.instance(t, nil)
			jobs := fixedJobs(nil, nil)

			// The second list is the one after the write of maintenance mode.
			jobs.before = func(call int) {
				if call == 2 {
					act(t, other)
					jobs.active = applyJob()
				}
			}

			_, err := r.instance(t, jobs).Enter(t.Context(), false)

			blocked, ok := errors.AsType[*maintenance.ActiveWorkError](err)
			if !ok || !blocked.StaysOn || !strings.Contains(err.Error(), "maintenance mode stays on") {
				t.Fatalf("enter with raced work: %v, want ErrActiveWork that says that the mode stays on", err)
			}

			if got, err := r.st.GetState(t.Context()); err != nil || got != maintenance.StateMaintenance {
				t.Fatalf("state = %q, %v; want the maintenance mode of the other instance", got, err)
			}
		})
	}
}

// TestForcedEnterNamesRacedWorkUnderAnotherEntry proves that a forced enter
// that cannot move back does not answer success while the raced update runs.
// The update cannot end in maintenance mode, so the error names it and says
// that the mode stays on.
func TestForcedEnterNamesRacedWorkUnderAnotherEntry(t *testing.T) {
	t.Parallel()

	r := newRealStack(t)
	other := r.instance(t, nil)
	raced := false
	state := &racingState{Store: r.st, beforeSetIf: func() {
		if !raced {
			raced = true

			r.startUpdate(t, "staging")
		}
	}}
	jobs := fixedJobs(nil, nil)

	jobs.before = func(call int) {
		if call == 2 {
			mustEnter(t, other)
		}
	}

	svc, err := maintenance.NewService(maintenance.Config{
		Store: state, Namespaces: r.namespaces, Stacks: r.stacks, Updates: r.updates, Workspaces: r.workspaces,
		Jobs: jobs, Hold: nil,
	})
	if err != nil {
		t.Fatalf("maintenance service: %v", err)
	}

	_, err = svc.Enter(t.Context(), true)

	blocked, ok := errors.AsType[*maintenance.ActiveWorkError](err)
	if !ok || !blocked.StaysOn || !slices.Equal(blocked.Work, []string{"pulumi:acme/web/staging"}) {
		t.Fatalf("forced enter with a raced update: %v, want ErrActiveWork that names it and the mode that stays", err)
	}

	r.wantState(t, "after the refusal", maintenance.StateMaintenance)
}
