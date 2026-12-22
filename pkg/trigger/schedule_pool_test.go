package trigger_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/runner"
	"opendustpan.org/opendustpan/pkg/trigger"
	"opendustpan.org/opendustpan/pkg/trigger/triggertest"
)

func TestScheduleTriggerRefusedWithoutRunnerPool(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		setup func(*managerRig)
		want  error
		reads int
	}{
		{"empty", func(r *managerRig) { r.pools.Rows = nil }, runner.ErrPoolRequired, 1},
		{"sweeps", func(r *managerRig) { r.pools.Rows[0].Purpose = runner.PurposeSweeps }, runner.ErrPoolRequired, 1},
		{"foreign", func(r *managerRig) { r.pools.Rows[0].Namespace = "other" }, runner.ErrPoolRequired, 1},
		{"caller revoked", func(r *managerRig) { r.pools.OnRead = func() { clear(r.authz.allow) } }, identity.ErrDenied, 1},
		{"revoked", func(r *managerRig) { r.pools.OnRead = func() { r.savers.err = trigger.ErrSaverDenied } }, trigger.ErrSaverDenied, 1},
		{"no saver", func(r *managerRig) { r.savers.err = trigger.ErrSaverDenied }, trigger.ErrSaverDenied, 0},
		{"no grant", func(r *managerRig) {
			r.pools.Rows = nil
			delete(r.authz.allow, ada+" "+string(trigger.StartAction)+" a")
		}, identity.ErrDenied, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newManagerRig(t)
			tc.setup(r)
			got, err := r.m.Create(t.Context(), person(ada), reqInfo(), scheduleInput("a"))
			if !errors.Is(err, tc.want) || got.ID != "" || r.store.callCount() != 0 || len(r.pools.Reads) != tc.reads ||
				(tc.reads == 1 && r.pools.Reads[0] != acme) {
				t.Fatal("wrong schedule refusal, pool reads or writes")
			}
		})
	}
}

type restoredSchedule struct {
	trigger.Store

	row trigger.Trigger
}

func (s restoredSchedule) Get(context.Context, namespace.Name, trigger.ID) (trigger.Trigger, error) {
	return s.row, nil
}

func TestSchedulePoolWrongRow(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		damage func(*trigger.Trigger)
	}{
		{"namespace", func(row *trigger.Trigger) { row.Unit.Namespace = "other" }},
		{"trigger", func(row *trigger.Trigger) { row.ID = "trg-other" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			row := schedule("s1", scheduleInput("a").Frequency)
			tc.damage(&row)
			slot, err := trigger.NextSlot(row, time.UnixMilli(1_800_000_000_000))
			if err != nil {
				t.Fatal(err)
			}
			d := triggertest.NewDoubles()
			rec := triggertest.NewRecorder()
			rec.FailFor(row.Unit, runner.ErrPoolRequired)
			dispatcher, err := d.Dispatcher(restoredSchedule{Store: nil, row: row}, rec, newFences())
			if err != nil {
				t.Fatal(err)
			}
			id, err := dispatcher.Scheduled(t.Context(), acme, "s1", slot)
			if !errors.Is(err, trigger.ErrInvalid) || id != "" || len(rec.Starts()) != 0 ||
				len(d.Refusals(acme))+len(d.Refusals("other")) != 0 {
				t.Fatal("wrong row reached the starter or the denial audit")
			}
		})
	}
}

func TestScheduleReplaceChecksOwnerBeforePools(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		damage func(*trigger.Trigger)
	}{
		{"unit", func(row *trigger.Trigger) { row.Unit = unit("b") }},
		{"id", func(row *trigger.Trigger) { row.ID = "trg-other" }},
		{"kind", func(row *trigger.Trigger) { *row = follows("s1", "a", "b") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newManagerRig(t)
			row := schedule("s1", scheduleInput("a").Frequency)
			tc.damage(&row)
			r.store.triggers["s1"] = row
			r.pools.Rows = nil
			_, err := r.m.Replace(t.Context(), person(ada), reqInfo(), "s1", scheduleInput("a"))
			if !errors.Is(err, trigger.ErrInvalid) || len(r.pools.Reads) != 0 || r.store.callCount() != 0 {
				t.Fatal("wrong owner reached the pool read or write")
			}
		})
	}
}

// TestSchedulePoolOutage proves that a caller can tell a database that does not
// answer from another failed read, and that neither one saves the trigger or
// shows its cause.
func TestSchedulePoolOutage(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		err    error
		name   string
		outage bool
	}{
		{name: "lost database", err: fmt.Errorf("private-canary: %w", namespace.ErrUnavailable), outage: true},
		{name: "another failure", err: errPrivatePoolRead, outage: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newManagerRig(t)
			r.pools.Err = tc.err
			_, err := r.m.Create(t.Context(), person(ada), reqInfo(), scheduleInput("a"))
			if err == nil || errors.Is(err, namespace.ErrUnavailable) != tc.outage ||
				errors.Is(err, runner.ErrPoolRequired) || strings.Contains(err.Error(), "private-canary") {
				t.Fatalf("create = %v, want an outage = %t without the cause", err, tc.outage)
			}
			if r.store.callCount() != 0 {
				t.Fatal("a failed pool read saved the trigger")
			}
		})
	}
}

var errPrivatePoolRead = errors.New("private-canary")
