package trigger_test

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/trigger"
	"opendustpan.org/opendustpan/pkg/trigger/triggertest"
)

var errReloadDown = errors.New("canary-id canary-name canary-metadata")

type reloadProbe struct {
	*fakeStore

	t       *testing.T
	row     trigger.Trigger
	err     error
	reads   int
	entries []audit.Entry
	fence   namespace.Fence
}

func (p *reloadProbe) Get(_ context.Context, ns namespace.Name, id trigger.ID) (trigger.Trigger, error) {
	p.reads++
	if ns != acme || id != "f1" {
		p.t.Fatal("wrong reload scope")
	}
	return p.row, p.err
}

func (p *reloadProbe) Append(_ context.Context, fence namespace.Fence, e audit.Entry) (audit.Entry, error) {
	p.entries = append(p.entries, e)
	p.fence = fence
	return e, nil
}

type reloadCase struct {
	name        string
	readErr     error
	change      func(*trigger.Trigger)
	unavailable bool
}

func TestFollowsReload(t *testing.T) {
	t.Parallel()
	for _, tc := range []reloadCase{
		{"read failure", errReloadDown, nil, true},
		{"timeout", context.DeadlineExceeded, nil, true},
		{"missing", trigger.ErrNotFound, nil, false},
		{"corrupt", trigger.ErrInvalid, nil, false},
		{"disabled", nil, func(r *trigger.Trigger) { r.Enabled = false }, false},
		{"invalid", nil, func(r *trigger.Trigger) { r.LastSaverID = "" }, false},
		{"invalid binding", nil, func(r *trigger.Trigger) { r.RunAsID = "bad id" }, false},
		{"cycle", nil, func(r *trigger.Trigger) { r.Source = r.Unit }, false},
		{"changed", nil, func(r *trigger.Trigger) { r.RunAsID = "prn-canary" }, false},
		{"other namespace", nil, func(r *trigger.Trigger) { r.Unit.Namespace = "other"; r.Source.Namespace = "other" }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			checkReload(t, tc)
		})
	}
}

func checkReload(t *testing.T, tc reloadCase) {
	t.Helper()
	log := triggertest.NewDoubles()
	service, err := log.GetPrincipal(t.Context(), "prn-ci")
	if err != nil {
		t.Fatal(err)
	}
	row := follows("f1", "b", "a")
	row.RunAsID = service.ID
	var store reloadProbe
	store.t = t
	store.fakeStore = newStore()
	store.triggers[row.ID] = row
	store.row = row
	if tc.change != nil {
		tc.change(&store.row)
	}
	if tc.readErr != nil {
		store.err = fmt.Errorf("canary-store: %w", tc.readErr)
	}
	probe := &dispatchProbe{
		followsRecord: &followsRecord{p: service, err: nil, calls: 0}, AdminOnly: identity.AdminOnly{},
		Units: log, Store: &store, mode: "", trace: "", auth: nil,
	}
	starter, savers := newStarter(), newSaverCheck()
	now := time.UnixMilli(1800000000000).UTC()
	d, err := trigger.NewDispatcher(trigger.DispatcherConfig{
		Follows:  probe,
		Store:    &store,
		Starter:  starter,
		Savers:   savers,
		Units:    probe,
		Audit:    &store,
		Fences:   newFences(),
		Versions: probe,
		Now:      func() time.Time { return now },
	})
	if err != nil {
		t.Fatal(err)
	}
	out, eventErr := d.Upstream(t.Context(), trigger.Applied{Unit: row.Source, Version: "v-2"})
	checkReloadOutcome(t, out, eventErr, tc)
	if probe.calls != 0 || probe.trace != " final" || starter.started != 0 || savers.started != 0 ||
		len(store.calls) != 0 {
		t.Fatal("unexpected lookup, start or write after reload")
	}
	checkReloadAudit(t, &store, now)
}

func checkReloadOutcome(t *testing.T, out []trigger.Outcome, eventErr error, tc reloadCase) {
	t.Helper()
	if eventErr != nil || len(out) != 1 || out[0].Trigger != "f1" || out[0].Job != "" {
		t.Fatal("want one refused follower and no event error")
	}
	got := out[0].Err
	if !errors.Is(got, trigger.ErrRunAs) || !errors.Is(got, identity.ErrDenied) ||
		got.Error() != trigger.ErrRunAs.Error() {
		t.Fatal("want the unchanged run-as denial")
	}
	if errors.Is(got, job.ErrCheckUnavailable) != tc.unavailable || errors.Is(got, tc.readErr) {
		t.Fatal("wrong reload classification or exposed store error")
	}
}

func checkReloadAudit(t *testing.T, store *reloadProbe, now time.Time) {
	t.Helper()
	if store.reads != 1 || len(store.entries) != 1 ||
		store.fence != (namespace.Fence{Namespace: acme, FailoverVersion: 1}) {
		t.Fatal("want one reload and one audit append under the original fence")
	}
	var want audit.Entry
	want.At, want.Namespace, want.Subject = now, acme, "system"
	want.Action, want.Object, want.ObjectID = string(trigger.StartAction), unit("b").String(), "b"
	want.Version, want.Channel, want.Kind = "v-2", audit.ChannelAPI, audit.KindChange
	want.Reason, want.Outcome = "trigger.run-as-denied", audit.OutcomeDenied
	want.Changes = []audit.Change{{Key: "trigger", New: "f1", Old: nil, Layer: "", TakesEffect: ""}}
	if !reflect.DeepEqual(store.entries[0], want) {
		t.Fatal("wrong refusal scope, actor, reason or metadata")
	}
}
