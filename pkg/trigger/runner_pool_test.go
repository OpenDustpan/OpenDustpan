package trigger_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/graph"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/runner"
	"opendustpan.org/opendustpan/pkg/trigger"
)

// TestTriggerRefusedWithoutRunnerPool checks that the manager refuses the save
// of a trigger in a namespace with no runner pool for jobs, and writes
// nothing. A caller without the actions gets the denial before any pool read.
func TestTriggerRefusedWithoutRunnerPool(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name   string
		caller string
		setup  func(*managerRig)
		want   error
	}{
		{"no pool", ada, func(r *managerRig) { r.pools.Rows = nil }, runner.ErrPoolRequired},
		{"a pool of another namespace", ada, func(r *managerRig) { r.pools.Rows[0].Namespace = "other" }, runner.ErrPoolRequired},
		{"a pool for sweeps only", ada, func(r *managerRig) { r.pools.Rows[0].Purpose = runner.PurposeSweeps }, runner.ErrPoolRequired},
		{"a caller without the actions", grace, func(r *managerRig) { r.pools.Rows = nil }, identity.ErrDenied},
		{"source read revoked", ada, func(r *managerRig) {
			r.pools.OnRead = func() { delete(r.authz.allow, ada+" "+string(identity.ActionUnitRead)+" a") }
		}, identity.ErrDenied},
		{"a pool for jobs", ada, func(*managerRig) {}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newManagerRig(t)
			tc.setup(r)
			_, err := r.m.Create(t.Context(), person(tc.caller), reqInfo(), followsInput("b", "a"))
			if tc.caller == grace && len(r.pools.Reads) != 0 {
				t.Fatal("pool lookup before authorization")
			}
			checkPoolSave(t, err, tc.want, r.store.callCount())
		})
	}
}

// TestTriggerOffNeedsNoRunnerPool checks that a trigger of each kind can be saved
// off with no pool and with pools that cannot be read, with no pool read, and
// that the checks of the caller and of the saver stay.
func TestTriggerOffNeedsNoRunnerPool(t *testing.T) {
	t.Parallel()

	inputs := map[string]trigger.SaveInput{"follows": followsInput("b", "a"), "schedule": scheduleInput("b")}
	for _, tc := range []struct {
		name  string
		setup func(*managerRig)
		want  error
	}{
		{"no pool", func(r *managerRig) { r.pools.Rows = nil }, nil},
		{"pools cannot be read", func(r *managerRig) { r.pools.Err = errPrivatePoolRead }, nil},
		{"no start action", func(r *managerRig) {
			delete(r.authz.allow, ada+" "+string(trigger.StartAction)+" b")
		}, identity.ErrDenied},
		{"no saver", func(r *managerRig) { r.savers.err = trigger.ErrSaverDenied }, trigger.ErrSaverDenied},
	} {
		for kind, in := range inputs {
			t.Run(tc.name+" "+kind, func(t *testing.T) {
				t.Parallel()

				r := newManagerRig(t)
				tc.setup(r)
				in.Enabled = false
				_, err := r.m.Create(t.Context(), person(ada), reqInfo(), in)
				checkPoolSave(t, err, tc.want, r.store.callCount())
				if len(r.pools.Reads) != 0 {
					t.Fatal("a trigger that is off read the pools")
				}
			})
		}
	}
}

// revokingFences runs revoke at the fence read, after the first checks of a save.
type revokingFences struct {
	trigger.Fences

	revoke func()
}

func (f revokingFences) Fence(ctx context.Context, ns namespace.Name) (namespace.Fence, error) {
	f.revoke()

	return f.Fences.Fence(ctx, ns)
}

// TestTriggerOffChecksAccessAgain checks that a save that leaves the trigger off
// reads the access of the caller and of the saver again before the write, as a
// save with a pool read does.
func TestTriggerOffChecksAccessAgain(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name   string
		revoke func(*managerRig)
		want   error
	}{
		{"settings action", func(r *managerRig) {
			delete(r.authz.allow, ada+" "+string(trigger.SettingsAction)+" b")
		}, identity.ErrDenied},
		{"start action", func(r *managerRig) {
			delete(r.authz.allow, ada+" "+string(trigger.StartAction)+" b")
		}, identity.ErrDenied},
		{"source read", func(r *managerRig) {
			delete(r.authz.allow, ada+" "+string(identity.ActionUnitRead)+" a")
		}, identity.ErrDenied},
		{"saver", func(r *managerRig) { r.savers.err = trigger.ErrSaverDenied }, trigger.ErrSaverDenied},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			r := newManagerRig(t)
			m, err := trigger.NewManager(trigger.ManagerConfig{
				Pools: r.pools, Records: nil, Tokens: nil,
				Store: r.store, Dispatcher: r.disp, Authorizer: r.authz, Savers: r.savers, Units: r.units,
				Fences: revokingFences{Fences: r.fences, revoke: func() { tc.revoke(r) }}, Limits: r.limits,
				Now:   func() time.Time { return time.UnixMilli(1_800_000_000_000).UTC() },
				NewID: func() trigger.ID { return "trg-1" },
			})
			if err != nil {
				t.Fatalf("NewManager = %v", err)
			}

			in := followsInput("b", "a")
			in.Enabled = false
			_, err = m.Create(t.Context(), person(ada), reqInfo(), in)
			checkPoolSave(t, err, tc.want, r.store.callCount())
		})
	}
}

// checkPoolSave checks the result of one save: a save with one write when want
// is nil, else the error want and no write. Only want ErrPoolRequired allows
// the pool refusal.
func checkPoolSave(t *testing.T, err, want error, writes int) {
	t.Helper()

	if want == nil {
		if err != nil || writes != 1 {
			t.Fatalf("Create = %v with %d writes, want a save", err, writes)
		}
		return
	}

	if !errors.Is(err, want) {
		t.Fatalf("Create = %v, want %v", err, want)
	}
	if !errors.Is(want, runner.ErrPoolRequired) && errors.Is(err, runner.ErrPoolRequired) {
		t.Fatalf("Create = %v, want no pool refusal", err)
	}
	if writes != 0 {
		t.Fatalf("a refused save wrote %d triggers", writes)
	}
}

// TestTriggerStartWithoutRunnerPoolStartsNoJob checks a fire after the last
// pool is gone: the job service refuses the start with runner.ErrPoolRequired,
// and the manager returns that refusal and no job.
func TestTriggerStartWithoutRunnerPoolStartsNoJob(t *testing.T) {
	t.Parallel()

	r := newManagerRig(t)

	if _, err := r.m.Create(t.Context(), person(ada), reqInfo(), scheduleInput("b")); err != nil {
		t.Fatalf("Create = %v", err)
	}

	r.disp.err = runner.ErrPoolRequired

	id, err := r.m.Fire(t.Context(), person(ada), acme, "trg-1", trigger.FireInput{
		Reason: "test run", IdempotencyKey: "", Request: reqInfo(),
		Location: job.Location{Connection: "", Repository: "", Ref: "", Directory: "", Revision: ""},
	})
	if !errors.Is(err, runner.ErrPoolRequired) || id != "" {
		t.Fatalf("Fire = %q, %v; want no job and the pool refusal", id, err)
	}
}

// misroutedUnits returns a bad row for the unit "b": the unit of another
// namespace or another unit ID.
type misroutedUnits struct {
	*fakeUnits

	damage func(*graph.Unit)
}

func (u misroutedUnits) Find(ctx context.Context, ns namespace.Name, unitID string) (graph.Unit, error) {
	got, err := u.fakeUnits.Find(ctx, ns, unitID)
	if err == nil && unitID == "b" {
		u.damage(&got)
	}

	return got, err
}

// TestTriggerPoolCheckRefusesAWrongUnitRow checks that a lookup that returns
// the unit of another namespace or another unit ID never reaches the pool read
// or the write, for a trigger of each kind.
func TestTriggerPoolCheckRefusesAWrongUnitRow(t *testing.T) {
	t.Parallel()

	inputs := map[string]trigger.SaveInput{
		"follows":  followsInput("b", "a"),
		"schedule": scheduleInput("b"),
	}
	for _, tc := range []struct {
		name   string
		damage func(*graph.Unit)
	}{
		{"namespace", func(u *graph.Unit) { u.Namespace = "other" }},
		{"unit", func(u *graph.Unit) { u.ID = "c" }},
	} {
		for kind, in := range inputs {
			t.Run(tc.name+" "+kind, func(t *testing.T) {
				t.Parallel()

				r := newManagerRig(t)
				m, err := trigger.NewManager(trigger.ManagerConfig{
					Pools: r.pools, Records: nil, Tokens: nil,
					Store: r.store, Dispatcher: r.disp, Authorizer: r.authz, Savers: r.savers,
					Units:  misroutedUnits{fakeUnits: r.units, damage: tc.damage},
					Fences: r.fences, Limits: r.limits,
					Now:   func() time.Time { return time.UnixMilli(1_800_000_000_000).UTC() },
					NewID: func() trigger.ID { return "trg-1" },
				})
				if err != nil {
					t.Fatalf("NewManager = %v", err)
				}

				_, err = m.Create(t.Context(), person(ada), reqInfo(), in)
				if !errors.Is(err, trigger.ErrInvalid) || len(r.pools.Reads) != 0 || r.store.callCount() != 0 {
					t.Fatalf("Create = %v with %d pool reads and %d writes, want ErrInvalid and none",
						err, len(r.pools.Reads), r.store.callCount())
				}
			})
		}
	}
}
