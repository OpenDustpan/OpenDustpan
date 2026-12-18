package trigger_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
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

func TestDueSlotWithoutRunnerPoolStartsNoJob(t *testing.T) {
	t.Parallel()
	r := newManagerRig(t)
	row, err := r.m.Create(t.Context(), person(ada), reqInfo(), scheduleInput("a"))
	if err != nil {
		t.Fatal(err)
	}
	slot, err := trigger.NextSlot(row, time.UnixMilli(1_800_000_000_000))
	if err != nil {
		t.Fatal(err)
	}
	d := triggertest.NewDoubles()
	rec := triggertest.NewRecorder()
	rec.FailFor(row.Unit, fmt.Errorf("private-canary: %w", runner.ErrPoolRequired))
	dispatcher, err := d.Dispatcher(r.store, rec, r.fences)
	if err != nil {
		t.Fatal(err)
	}
	id, err := dispatcher.Scheduled(t.Context(), acme, row.ID, slot)
	if !errors.Is(err, runner.ErrPoolRequired) || id != "" || len(rec.Starts()) != 0 || len(rec.Jobs()) != 0 {
		t.Fatal("expected a pool refusal without a job")
	}
	entries := d.Refusals(acme)
	if len(entries) != 1 {
		t.Fatalf("got %d entries, want one", len(entries))
	}
	if strings.Contains(fmt.Sprint(entries), "private-canary") {
		t.Fatal("audit disclosed a planner error")
	}
	checkScheduledDenial(t, entries[0], &row)
}

func checkScheduledDenial(t *testing.T, e audit.Entry, row *trigger.Trigger) {
	t.Helper()
	if e.Namespace != acme || e.Subject != identity.NamespaceServiceSubject(acme) ||
		e.Action != string(trigger.StartAction) ||
		e.ObjectID != row.Unit.ID ||
		e.Outcome != audit.OutcomeDenied ||
		e.Reason != "runner.pool-required" ||
		e.JobID != "" ||
		e.TokenID != "" ||
		e.Version != "" {
		t.Fatal("wrong pool denial")
	}
	checkScheduledChanges(t, e.Changes, row.ID)
}

func checkScheduledChanges(t *testing.T, changes []audit.Change, id trigger.ID) {
	t.Helper()
	want := []audit.Change{
		{Key: "trigger", New: string(id), Old: nil, Layer: "", TakesEffect: ""},
		{Key: "trigger-saver", New: ada, Old: nil, Layer: "", TakesEffect: ""},
	}
	if !slices.Equal(changes, want) {
		t.Fatal("wrong trigger or saver")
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
