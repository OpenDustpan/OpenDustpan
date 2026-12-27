package trigger_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/graph"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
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

// GetPrincipal changes the record between the check of the service and the
// second read after its grants.
func (p *dispatchProbe) GetPrincipal(ctx context.Context, id string) (principal.Principal, error) {
	p.trace += " " + id
	rec, err := p.followsRecord.GetPrincipal(ctx, id)
	if p.calls < 2 {
		return rec, err
	}
	switch p.mode {
	case "service disabled late":
		rec.DisabledAt = time.UnixMilli(1)
	case "service replaced late":
		rec.ID = "prn-canary"
	case "service subject changed late":
		rec.Subject = "CI-plan"
		if rec.Validate() != nil {
			p.trace += " invalid service"
		}
	case "display name changed late":
		rec.DisplayName = "Renamed CI"
	case "service read failed late":
		return rec, errGrantDown
	case "service gone late":
		return principal.Principal{}, principal.ErrNotFound
	default:
		// Keep the service.
	}
	return rec, err
}

func (p *dispatchProbe) Get(ctx context.Context, ns namespace.Name, id trigger.ID) (trigger.Trigger, error) {
	row, err := p.Store.Get(ctx, ns, id)
	if p.mode == "read failure" {
		return row, errGrantDown
	}
	if change, ok := rowChanges()[p.mode]; ok {
		change(&row)
	}
	return row, err
}

// rowChanges holds one change of each field that a stale row can differ in.
func rowChanges() map[string]func(*trigger.Trigger) {
	return map[string]func(*trigger.Trigger){
		"unbound":         func(row *trigger.Trigger) { row.RunAsID = "" },
		"replaced":        func(row *trigger.Trigger) { row.RunAsID = "prn-canary" },
		"disabled":        func(row *trigger.Trigger) { row.Enabled = false },
		"foreign":         func(row *trigger.Trigger) { row.Unit.Namespace = "other" },
		"new target":      func(row *trigger.Trigger) { row.Unit.ID = "c" },
		"new source":      func(row *trigger.Trigger) { row.Source.ID = "c" },
		"new target tool": func(row *trigger.Trigger) { row.Unit.Tool = "pulumi" },
		"new source tool": func(row *trigger.Trigger) { row.Source.Tool = "pulumi" },
		"new saver":       func(row *trigger.Trigger) { row.LastSaver = "user:canary" },
		"new saver ID":    func(row *trigger.Trigger) { row.LastSaverID = "prn-canary" },
		"wrong trigger":   func(row *trigger.Trigger) { row.ID = "f2" },
	}
}

func (p *dispatchProbe) LastFinal(context.Context, graph.Unit) (string, bool, error) {
	p.trace += " final"
	return "v-2", true, nil
}

func (p *dispatchProbe) Object(_ context.Context, u graph.Unit) (identity.Object, error) {
	p.trace += " " + u.ID
	switch p.mode {
	case "lookup " + u.ID:
		// Return the right unit too: the error alone must refuse.
		obj, err := identity.UnitObject(u.Tool, u.Namespace, "same-name")
		return obj.WithUnitID(u.ID), errors.Join(errGrantDown, err)
	case "gone " + u.ID:
		return identity.Object{}, errors.Join(trigger.ErrUnitGone, errGrantDown)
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
		return errors.Join(identity.ErrDenied, errGrantDown)
	}
	if p.mode == "grant failure "+o.UnitID() {
		return errGrantDown
	}
	return nil
}

func TestFollowsDispatchGrants(t *testing.T) {
	t.Parallel()
	const initialTrace = " final"
	const service = initialTrace + " prn-ci"
	const plan = service + " b plan"
	const read = plan + " a read"
	for trace, modes := range map[string][]string{
		initialTrace: {
			"read failure", "unbound", "replaced", "disabled", "foreign", "new target", "new source", "wrong trigger",
			"new target tool", "new source tool", "new saver", "new saver ID", "no authorizer",
		},
		service + " b": {"gone b", "lookup b", "replacement b", "no ID b", "namespace b", "tool b"},
		plan:           {"deny b", "grant failure b"},
		plan + " a":    {"gone a", "lookup a", "replacement a", "no ID a", "namespace a", "tool a"},
		read:           {"deny a", "grant failure a"},
		read + " prn-ci": {
			"service disabled late", "service replaced late", "service gone late",
			"service subject changed late", "service read failed late",
		},
		read + " prn-ci final": {"service only", "display name changed late"},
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
	cfg := trigger.DispatcherConfig{
		Follows: probe, Store: probe, Starter: starter, Savers: savers, Units: probe, Audit: log, Fences: newFences(),
		Versions: probe, Now: func() time.Time { return time.UnixMilli(1800000000000) },
	}
	if mode == "no authorizer" {
		// The port resolves the service but cannot check a grant.
		cfg.Follows = probe.followsRecord
	}
	d, err := trigger.NewDispatcher(cfg)
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	if prime != nil {
		ctx = prime(probe)
	}
	out, err := d.Upstream(ctx, trigger.Applied{Unit: row.Source, Version: "v-2"})
	checkDispatchOutcome(t, row, out, err, mode)
	if starter.started != 0 || savers.started != 0 {
		t.Fatal("unexpected start or saver check")
	}
	checkDispatchTrace(t, probe, want, log, row)
}

func checkDispatchOutcome(t *testing.T, row trigger.Trigger, out []trigger.Outcome, err error, mode string) {
	t.Helper()
	if err != nil || len(out) != 1 || out[0].Trigger != row.ID || out[0].Job != "" ||
		!errors.Is(out[0].Err, trigger.ErrRunAs) ||
		out[0].Err.Error() != trigger.ErrRunAs.Error() {
		t.Fatal("want only a run-as refusal without a start or saver check")
	}
	unavailable := mode == "read failure" || mode == "service read failed late" ||
		strings.HasPrefix(mode, "lookup ") || strings.HasPrefix(mode, "grant failure ")
	got := out[0].Err
	if errors.Is(got, job.ErrCheckUnavailable) != unavailable || errors.Is(got, errGrantDown) {
		t.Error("want an outage only for a failed trigger, service or grant check, without the store error")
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
	switch {
	case probe.mode == "no authorizer":
		// The service is known. No recheck of the version follows, because a
		// missing authorizer refuses at once.
	case want == " final":
		subject, reads = "missing", 0
	case strings.HasSuffix(want, " final"), strings.HasSuffix(probe.mode, " late"):
		reads = 2
	default:
		// A refused grant needs no second read.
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
