package triggertest

import (
	"context"
	"testing"

	"opendustpan.org/opendustpan/internal/testutil/schedulepools"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/runner"
	"opendustpan.org/opendustpan/pkg/trigger"
)

type scheduleFence struct{ fence namespace.Fence }

func (f scheduleFence) Fence(context.Context, namespace.Name) (namespace.Fence, error) {
	return f.fence, nil
}

func scheduleManager(t *testing.T, h Harness, fence namespace.Fence, pools runner.PoolStore) *trigger.Manager {
	t.Helper()
	manager, err := trigger.NewManager(trigger.ManagerConfig{
		Pools:      pools,
		Records:    nil,
		Tokens:     nil,
		Store:      h.Store,
		Dispatcher: h.Dispatcher,
		Authorizer: identity.AdminOnly{},
		Savers:     h.Doubles,
		Units:      h.Doubles,
		Fences:     scheduleFence{fence: fence},
		Limits:     h.Limits,
		Now:        nil,
		NewID:      func() trigger.ID { return "s1" },
	})
	if err != nil {
		t.Fatal(err)
	}
	return manager
}

func caseScheduleSavePool(t *testing.T, h Harness, _ *Recorder) {
	t.Helper()
	fence := h.Namespace(t, string(acme))
	pools := schedulepools.New()
	manager := scheduleManager(t, h, fence, pools)
	p := ActorOf(ada).Principal
	p.Admin = true
	tr := scheduleTrigger("s1", unit(acme, "a"))
	in := trigger.SaveInput{
		Namespace: acme,
		UnitID:    tr.Unit.ID,
		Kind:      tr.Kind,
		Frequency: tr.Frequency,
		Enabled:   true,
		SourceID:  "",
		Paths:     tr.Paths,
		RunAsID:   "",
	}
	var info trigger.RequestInfo
	info.Channel = audit.ChannelAPI
	before := audited(t, h)
	stale := pools.Rows
	pools.Rows = nil
	_, err := manager.Create(t.Context(), p, info, in)
	wantErr(t, "create", err, runner.ErrPoolRequired)
	_, err = h.Store.NextSlot(t.Context(), acme, tr.ID)
	wantErr(t, "absent", err, trigger.ErrNotFound)
	if audited(t, h) != before {
		t.Fatal("refusal wrote a change")
	}
	// The preflight saw a jobs pool. The store has none at write time.
	pools.Rows = stale
	_, err = manager.Create(t.Context(), p, info, in)
	wantErr(t, "stale create", err, runner.ErrPoolRequired)
	_, err = h.Store.NextSlot(t.Context(), acme, tr.ID)
	wantErr(t, "absent after stale create", err, trigger.ErrNotFound)
	if audited(t, h) != before {
		t.Fatal("stale create wrote a change")
	}
	pools.Rows = nil
	tr.Enabled = false
	must(t, "seed", h.Store.Put(t.Context(), tr, fence, auditOf("trigger:put")))
	before = audited(t, h)
	_, err = manager.Replace(t.Context(), p, info, tr.ID, in)
	wantErr(t, "enable", err, runner.ErrPoolRequired)
	pools.Rows = stale
	_, err = manager.Replace(t.Context(), p, info, tr.ID, in)
	wantErr(t, "stale enable", err, runner.ErrPoolRequired)
	got, err := h.Store.Get(t.Context(), acme, tr.ID)
	must(t, "read", err)
	if got != tr || !nextSlot(t, h, tr.ID).IsZero() || audited(t, h) != before {
		t.Fatal("refusal changed the trigger or its slot")
	}
}

// caseSavePoolEnabled turns a trigger of each kind off with no jobs pool, and
// then tries to turn it on. The manager refuses that when it sees no pool. When
// it saw a pool that is gone now, the store refuses it in the transaction.
func caseSavePoolEnabled(t *testing.T, h Harness, _ *Recorder) {
	t.Helper()
	fence := h.Namespace(t, string(acme))
	u := unit(acme, "a")
	rows := []trigger.Trigger{
		scheduleTrigger("s1", u), followsTrigger("s1", u, unit(acme, "b")), reviewTrigger("s1", u),
	}
	for i := range rows {
		tr := rows[i]
		must(t, "seed", h.Store.Put(t.Context(), tr, fence, auditOf("trigger:put")))
		checkPoolEnabled(t, h, fence, tr)
		must(t, "delete", h.Store.Delete(t.Context(), acme, tr.ID, fence, auditOf("trigger:delete")))
	}
}

func checkPoolEnabled(t *testing.T, h Harness, fence namespace.Fence, tr trigger.Trigger) {
	t.Helper()
	ctx := t.Context()
	pools := schedulepools.New()
	stale := pools.Rows
	pools.Rows = nil
	manager := scheduleManager(t, h, fence, pools)
	p := ActorOf(ada).Principal
	p.Admin = true
	var info trigger.RequestInfo
	info.Channel = audit.ChannelAPI
	in := trigger.SaveInput{
		Namespace: acme, UnitID: tr.Unit.ID, Kind: tr.Kind, Frequency: tr.Frequency, Enabled: false,
		SourceID: tr.Source.ID, Paths: tr.Paths, RunAsID: "",
	}

	before := audited(t, h)
	off, err := manager.Replace(ctx, p, info, tr.ID, in)
	must(t, "turn off "+string(tr.Kind), err)
	got, err := h.Store.Get(ctx, acme, tr.ID)
	must(t, "read", err)
	if got != off || got.Enabled || len(pools.Reads) != 0 {
		t.Fatalf("%s: want the trigger off and no pool read", tr.Kind)
	}
	if !nextSlot(t, h, tr.ID).IsZero() || audited(t, h) != before+1 {
		t.Fatalf("%s: want no slot and one audit entry", tr.Kind)
	}

	in.Enabled = true
	_, err = manager.Replace(ctx, p, info, tr.ID, in)
	wantErr(t, "turn on "+string(tr.Kind), err, runner.ErrPoolRequired)
	pools.Rows = stale
	_, err = manager.Replace(ctx, p, info, tr.ID, in)
	wantErr(t, "stale turn on "+string(tr.Kind), err, runner.ErrPoolRequired)
	got, err = h.Store.Get(ctx, acme, tr.ID)
	must(t, "read", err)
	if got != off || !nextSlot(t, h, tr.ID).IsZero() || audited(t, h) != before+1 {
		t.Fatalf("%s: a refusal changed the trigger, its slot or the audit log", tr.Kind)
	}
}

// CheckSchedulePoolDeletion commits a deletion between the preflight
// snapshot and the write. A sweeps pool remains in the same namespace.
func CheckSchedulePoolDeletion(t *testing.T, h Harness, store runner.PoolStore) {
	t.Helper()
	ctx := t.Context()
	f := h.Namespace(t, string(acme))
	entry := auditOf("namespace:manage-runners")
	entry.Object, entry.FenceVersion = "namespace:acme", f.FailoverVersion
	var pool runner.Pool
	pool.Namespace, pool.Name, pool.Purpose = acme, "jobs", runner.PurposeJobs
	pool.CreatedAt, pool.UpdatedAt = entry.At, entry.At
	jobs, err := store.CreatePool(ctx, pool, f, []audit.Entry{entry})
	must(t, "jobs", err)
	pool.Name, pool.Purpose = "sweeps", runner.PurposeSweeps
	_, err = store.CreatePool(ctx, pool, f, []audit.Entry{entry})
	must(t, "sweeps", err)

	checkSchedulePort(t, h, f)
	pools := schedulepools.New()
	pools.Rows, err = store.Pools(ctx, acme)
	must(t, "snapshot", err)
	manager := scheduleManager(t, h, f, pools)
	p := ActorOf(ada).Principal
	p.Admin = true
	var info trigger.RequestInfo
	info.Channel = audit.ChannelAPI
	var in trigger.SaveInput
	in.Namespace, in.UnitID, in.Kind, in.Enabled = acme, "a", trigger.KindSchedule, true
	in.Frequency = scheduleTrigger("s1", unit(acme, "a")).Frequency
	tr, err := manager.Create(ctx, p, info, in)
	must(t, "save with jobs pool", err)
	slot := nextSlot(t, h, tr.ID)
	if slot.IsZero() {
		t.Fatal("missing initial slot")
	}

	before := -1
	pools.OnRead = func() {
		must(t, "delete jobs pool", store.DeletePool(ctx, jobs.ID, f, []audit.Entry{entry}))
		before = audited(t, h)
	}
	_, err = manager.Replace(ctx, p, info, tr.ID, in)
	wantErr(t, "replace after deletion", err, runner.ErrPoolRequired)
	got, err := h.Store.Get(ctx, acme, tr.ID)
	must(t, "read", err)
	if before < 0 || got != tr || !nextSlot(t, h, tr.ID).Equal(slot) || audited(t, h) != before {
		t.Fatal("expected a deletion and no change to the trigger, slot or success audit")
	}

	// The last jobs pool is gone. The person can still turn the trigger off.
	pools.OnRead = nil
	in.Enabled = false
	_, err = manager.Replace(ctx, p, info, tr.ID, in)
	must(t, "turn off after deletion", err)
	checkTurnedOff(t, h, tr.ID, before+1)
}

func checkTurnedOff(t *testing.T, h Harness, id trigger.ID, entries int) {
	t.Helper()
	if !nextSlot(t, h, id).IsZero() || audited(t, h) != entries {
		t.Fatal("expected no slot and one audit entry after the trigger was turned off")
	}
}

func checkSchedulePort(t *testing.T, h Harness, f namespace.Fence) {
	t.Helper()
	ctx := t.Context()
	before := audited(t, h)
	e := auditOf("trigger:put")
	u := unit(acme, "a")
	bound := scheduleTrigger("bound", u)
	bound.RunAsID = selectedID
	wantErr(t, "unchecked binding", h.Store.PutWithPool(ctx, bound, f, e), trigger.ErrRunAs)
	h.Classify(t, SaverIDOf(grace))
	classified := scheduleTrigger("classified", u)
	classified.LastSaver, classified.LastSaverID = grace, SaverIDOf(grace)
	wantErr(t, "classified author", h.Store.PutWithPool(ctx, classified, f, e), trigger.ErrSaverClassified)
	for _, id := range []trigger.ID{bound.ID, classified.ID} {
		_, err := h.Store.NextSlot(ctx, acme, id)
		wantErr(t, "absent", err, trigger.ErrNotFound)
	}
	if audited(t, h) != before {
		t.Fatal("invalid schedule write appended a change")
	}
}
