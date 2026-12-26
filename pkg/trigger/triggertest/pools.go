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

func caseScheduleSavePool(t *testing.T, h Harness, _ *Recorder) {
	t.Helper()
	fence := h.Namespace(t, string(acme))
	pools := schedulepools.New()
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
	pools.Rows = nil
	_, err = manager.Create(t.Context(), p, info, in)
	wantErr(t, "create", err, runner.ErrPoolRequired)
	_, err = h.Store.NextSlot(t.Context(), acme, tr.ID)
	wantErr(t, "absent", err, trigger.ErrNotFound)
	if audited(t, h) != before {
		t.Fatal("refusal wrote a change")
	}
	tr.Enabled = false
	must(t, "seed", h.Store.Put(t.Context(), tr, fence, auditOf("trigger:put")))
	before = audited(t, h)
	_, err = manager.Replace(t.Context(), p, info, tr.ID, in)
	wantErr(t, "enable", err, runner.ErrPoolRequired)
	got, err := h.Store.Get(t.Context(), acme, tr.ID)
	must(t, "read", err)
	if got != tr || !nextSlot(t, h, tr.ID).IsZero() || audited(t, h) != before {
		t.Fatal("refusal changed the trigger or its slot")
	}
}
