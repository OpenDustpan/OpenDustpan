package trigger_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/runner"
	"opendustpan.org/opendustpan/pkg/trigger"
)

// listedPools gives the pools in list, whatever the namespace of the call.
type listedPools struct {
	list []runner.Pool
}

// Pools implements trigger.PoolReader.
func (p listedPools) Pools(context.Context, namespace.Name) ([]runner.Pool, error) {
	return p.list, nil
}

// poolOf returns a pool of ns with the purpose purpose.
func poolOf(ns namespace.Name, purpose runner.Purpose) runner.Pool {
	return runner.Pool{
		ID:             "pool-x",
		Namespace:      ns,
		Name:           "x",
		Purpose:        purpose,
		Lease:          0,
		Concurrency:    0,
		Isolation:      nil,
		GitCredentials: runner.GitCredentials{Mode: "", Helper: ""},
		CreatedAt:      time.Time{},
		UpdatedAt:      time.Time{},
	}
}

// managerWithPools returns a manager over the ports of r and the pool reader
// pools.
func managerWithPools(t *testing.T, r *managerRig, pools trigger.PoolReader) *trigger.Manager {
	t.Helper()

	m, err := trigger.NewManager(trigger.ManagerConfig{
		Records: nil, Tokens: nil,
		Store: r.store, Dispatcher: r.disp, Authorizer: r.authz, Savers: r.savers, Units: r.units, Fences: r.fences,
		Limits: r.limits, Pools: pools, Now: func() time.Time { return time.UnixMilli(1_800_000_000_000).UTC() },
		NewID: func() trigger.ID { return "trg-1" },
	})
	if err != nil {
		t.Fatalf("NewManager = %v", err)
	}

	return m
}

// errPoolsDown is a failed read of the runner pools.
var errPoolsDown = errors.New("pool store is down")

// TestTriggerRefusedWithoutRunnerPool checks that the manager refuses the save
// of a trigger in a namespace with no runner pool for jobs, and writes
// nothing. Only a pool of the namespace with the purpose jobs counts. A failed
// read refuses the save. A caller without the actions gets the denial, not the
// pool refusal.
func TestTriggerRefusedWithoutRunnerPool(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name   string
		caller string
		pools  trigger.PoolReader
		want   error
	}{
		{"no pool", ada, &jobsPool{none: true, err: nil}, runner.ErrPoolRequired},
		{
			"a pool of another namespace", ada,
			listedPools{list: []runner.Pool{poolOf("other", runner.PurposeJobs)}},
			runner.ErrPoolRequired,
		},
		{
			"a pool for sweeps only", ada,
			listedPools{list: []runner.Pool{poolOf(acme, runner.PurposeSweeps)}},
			runner.ErrPoolRequired,
		},
		{"a failed read", ada, &jobsPool{none: false, err: errPoolsDown}, errPoolsDown},
		{"a caller without the actions", grace, &jobsPool{none: true, err: nil}, identity.ErrDenied},
		{"a pool for jobs", ada, listedPools{list: []runner.Pool{poolOf(acme, runner.PurposeJobs)}}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			r := newManagerRig(t)
			m := managerWithPools(t, r, tc.pools)

			_, err := m.Create(t.Context(), person(tc.caller), reqInfo(), scheduleInput("b"))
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
