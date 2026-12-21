package trigger_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/graph"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/trigger"
	"opendustpan.org/opendustpan/pkg/trigger/triggertest"
)

type dispatchProbe struct {
	*followsRecord
	identity.AdminOnly
	trigger.Units
	trigger.Store

	mode, trace string
	auth        identity.Authorizer
}

func (p *dispatchProbe) Get(ctx context.Context, ns namespace.Name, id trigger.ID) (trigger.Trigger, error) {
	row, err := p.Store.Get(ctx, ns, id)
	switch p.mode {
	case "read failure":
		return row, errGrantDown
	case "unbound":
		row.RunAsID = ""
	case "replaced":
		row.RunAsID = "prn-canary"
	case "disabled":
		row.Enabled = false
	case "foreign":
		row.Unit.Namespace = "other"
	case "new target":
		row.Unit.ID = "c"
	case "new source":
		row.Source.ID = "c"
	case "wrong trigger":
		row.ID = "f2"
	default:
		// Keep the stored binding.
	}
	return row, err
}

func (p *dispatchProbe) LastFinal(context.Context, graph.Unit) (string, bool, error) {
	p.trace += " final"
	return "v-2", true, nil
}

func (p *dispatchProbe) Object(_ context.Context, u graph.Unit) (identity.Object, error) {
	p.trace += " " + u.ID
	switch p.mode {
	case "lookup " + u.ID:
		return identity.Object{}, errGrantDown
	case "replacement " + u.ID:
		u.ID = "c"
	case "no ID " + u.ID:
		u.ID = ""
	case "namespace " + u.ID:
		u.Namespace = "other"
	case "tool " + u.ID:
		u.Tool = "pulumi"
	default:
		// Keep the requested unit.
	}
	obj, err := identity.UnitObject(u.Tool, u.Namespace, "same-name")
	return obj.WithUnitID(u.ID), err
}

func (p *dispatchProbe) Authorize(
	ctx context.Context,
	actor identity.Principal,
	a identity.Action,
	o identity.Object,
) error {
	if actor.Subject != p.p.Subject || actor.Kind != identity.KindService ||
		actor.Credential != identity.CredentialServer {
		p.trace += " wrong actor"
	}
	switch {
	case a == trigger.StartAction && o.UnitID() == "b":
		p.trace += " plan"
	case a == identity.ActionUnitRead && o.UnitID() == "a":
		p.trace += " read"
	default:
		p.trace += " wrong grant"
	}
	if p.auth != nil {
		return p.auth.Authorize(ctx, actor, a, o)
	}
	if p.mode == "deny "+o.UnitID() {
		return identity.ErrDenied
	}
	if p.mode == "grant failure "+o.UnitID() {
		return errGrantDown
	}
	return nil
}

func TestFollowsDispatchGrants(t *testing.T) {
	t.Parallel()
	const plan = " final b plan"
	const read = plan + " a read"
	for trace, modes := range map[string][]string{
		" final":        {"read failure", "unbound", "replaced", "disabled", "foreign", "new target", "new source", "wrong trigger"},
		" final b":      {"lookup b", "replacement b", "no ID b", "namespace b", "tool b"},
		plan:            {"deny b", "grant failure b"},
		plan + " a":     {"lookup a", "replacement a", "no ID a", "namespace a", "tool a"},
		read:            {"deny a", "grant failure a"},
		read + " final": {"service only"},
	} {
		for _, mode := range modes {
			t.Run(mode, func(t *testing.T) {
				t.Parallel()
				checkDispatch(t, mode, trace, nil)
			})
		}
	}
}

func checkDispatch(t *testing.T, mode, want string, prime func(*dispatchProbe) context.Context) {
	t.Helper()
	log := triggertest.NewDoubles()
	service, err := log.GetPrincipal(t.Context(), "prn-ci")
	if err != nil {
		t.Fatal(err)
	}
	row := follows("f1", "b", "a")
	row.RunAsID = service.ID
	store, starter, savers := newStore(), newStarter(), newSaverCheck()
	store.triggers[row.ID] = row
	if mode == "service only" {
		savers.err = trigger.ErrSaverDenied
	}
	probe := &dispatchProbe{
		followsRecord: &followsRecord{p: service, err: nil, calls: 0}, AdminOnly: identity.AdminOnly{},
		Units: log, Store: store, mode: mode, trace: "", auth: nil,
	}
	d, err := trigger.NewDispatcher(trigger.DispatcherConfig{
		Follows: probe, Store: probe, Starter: starter, Savers: savers, Units: probe, Audit: log, Fences: newFences(),
		Versions: probe, Now: func() time.Time { return time.UnixMilli(1800000000000) },
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	if prime != nil {
		ctx = prime(probe)
	}
	out, err := d.Upstream(ctx, trigger.Applied{Unit: row.Source, Version: "v-2"})
	checkDispatchOutcome(t, row, out, err)
	if starter.started != 0 || savers.started != 0 {
		t.Fatal("unexpected start or saver check")
	}
	checkDispatchTrace(t, probe, want, log, row)
}

func checkDispatchOutcome(t *testing.T, row trigger.Trigger, out []trigger.Outcome, err error) {
	t.Helper()
	if err != nil || len(out) != 1 || out[0].Trigger != row.ID || out[0].Job != "" ||
		!errors.Is(out[0].Err, trigger.ErrRunAs) ||
		out[0].Err.Error() != trigger.ErrRunAs.Error() {
		t.Fatal("want only a run-as refusal without a start or saver check")
	}
}

func checkDispatchTrace(
	t *testing.T,
	probe *dispatchProbe,
	want string,
	log *triggertest.Doubles,
	row trigger.Trigger,
) {
	t.Helper()
	subject, reads := "valid", 1
	if want == " final" {
		subject, reads = "missing", 0
	}
	if probe.trace != want || probe.calls != reads {
		t.Fatalf("trace %q, %d principal reads, want %q and %d", probe.trace, probe.calls, want, reads)
	}
	checkDispatchAudit(t, subject, probe, log, row)
}

func checkDispatchAudit(
	t *testing.T,
	subject string,
	probe *dispatchProbe,
	log *triggertest.Doubles,
	row trigger.Trigger,
) {
	t.Helper()
	entries := log.Refusals(acme)
	if len(entries) != 1 {
		t.Fatalf("got %d entries, want one", len(entries))
	}
	e := entries[0]
	checkRefusalEntry(t, subject, probe.followsRecord, e)
	if e.Object != row.Unit.String() || e.ObjectID != row.Unit.ID || e.Version != "v-2" ||
		e.Action != string(trigger.StartAction) ||
		e.Changes[0].Key != "trigger" ||
		e.Changes[0].New != string(row.ID) ||
		e.TokenID != "" ||
		e.JobID != "" {
		t.Fatal("wrong refusal scope or metadata")
	}
}
