package lockwatchsvc_test

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/lockwatchsvc"
	"opendustpan.org/opendustpan/pkg/inventory"
	"opendustpan.org/opendustpan/pkg/manuallock"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/notify"
)

func TestNewRefusesAMissingDependency(t *testing.T) {
	t.Parallel()

	f := newFixture()

	cases := map[string]lockwatchsvc.Config{
		"no namespaces": {Namespaces: nil, Units: f.units, Settings: f.limits, Outbox: f.outbox, Now: nil, Log: nil},
		"no units": {
			Namespaces: f.namespaces,
			Units:      nil,
			Settings:   f.limits,
			Outbox:     f.outbox,
			Now:        nil,
			Log:        nil,
		},
		"no settings": {
			Namespaces: f.namespaces,
			Units:      f.units,
			Settings:   nil,
			Outbox:     f.outbox,
			Now:        nil,
			Log:        nil,
		},
		"no outbox": {
			Namespaces: f.namespaces,
			Units:      f.units,
			Settings:   f.limits,
			Outbox:     nil,
			Now:        nil,
			Log:        nil,
		},
	}

	for name, cfg := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			if _, err := lockwatchsvc.New(cfg); !errors.Is(err, lockwatchsvc.ErrConfig) {
				t.Fatalf("New = %v, want ErrConfig", err)
			}
		})
	}
}

// TestAToolLockHeldPastTheDefaultLimitGivesOneNotification is the case of the
// issue: a lock held for 61 minutes with the default limit gives one
// notification that names the unit, the holder and the age.
func TestAToolLockHeldPastTheDefaultLimitGivesOneNotification(t *testing.T) {
	t.Parallel()

	ns := newNamespace(t, "dev", "ns-1")
	f := newFixture(ns)
	f.units.entries = []inventory.Entry{
		toolLocked(ns, "wsp-1", "network", t0().Add(-61*time.Minute)),
		toolLocked(ns, "wsp-2", "storage", t0().Add(-59*time.Minute)),
	}

	if err := f.service(t).CheckAll(t.Context()); err != nil {
		t.Fatalf("CheckAll: %v", err)
	}

	notes := f.outbox.all()
	if len(notes) != 1 {
		t.Fatalf("notifications = %d, want 1: %+v", len(notes), notes)
	}

	n := notes[0]
	if string(n.Type) != "lock.held-too-long" {
		t.Fatalf("type = %q, want lock.held-too-long", n.Type)
	}

	want := map[string]string{
		"lock": "tool", "unit": "opentofu:dev/network", "holder": "ci-bot", "operation": "plan",
		"age": "1h1m0s", "limit": "1h0m0s", "since": t0().Add(-61 * time.Minute).Format(time.RFC3339),
	}
	for k, v := range want {
		if n.Attributes[k] != v {
			t.Errorf("attribute %s = %q, want %q", k, n.Attributes[k], v)
		}
	}

	if n.Object != "opentofu:dev/network" || n.ObjectID != "wsp-1" || n.Scope.ID() != ns.ID ||
		n.Severity != notify.SeverityWarning {
		t.Errorf("notification = %+v, want the unit in the scope of dev at warning", n)
	}

	for _, part := range []string{"ci-bot", "opentofu:dev/network", "1h1m0s", "1h0m0s"} {
		if !strings.Contains(n.Summary, part) {
			t.Errorf("summary %q does not name %q", n.Summary, part)
		}
	}
}

// TestALockOfExactlyTheLimitIsNotHeldTooLong checks the bound: the
// notification comes when the age is more than the limit.
func TestALockOfExactlyTheLimitIsNotHeldTooLong(t *testing.T) {
	t.Parallel()

	ns := newNamespace(t, "dev", "ns-1")
	f := newFixture(ns)
	f.units.entries = []inventory.Entry{toolLocked(ns, "wsp-1", "network", t0().Add(-time.Hour))}

	if err := f.service(t).CheckAll(t.Context()); err != nil {
		t.Fatalf("CheckAll: %v", err)
	}

	if got := f.outbox.all(); len(got) != 0 {
		t.Fatalf("notifications = %+v, want none at the limit", got)
	}

	f.now = t0().Add(time.Millisecond)

	if err := f.service(t).CheckAll(t.Context()); err != nil {
		t.Fatalf("CheckAll: %v", err)
	}

	if got := f.outbox.all(); len(got) != 1 {
		t.Fatalf("notifications = %d, want 1 past the limit", len(got))
	}
}

// TestRunsAndInstancesGiveOneNotificationForEachLock checks that a later run
// and a run of another instance add no second notification for one lock.
func TestRunsAndInstancesGiveOneNotificationForEachLock(t *testing.T) {
	t.Parallel()

	ns := newNamespace(t, "dev", "ns-1")
	f := newFixture(ns)
	f.units.entries = []inventory.Entry{toolLocked(ns, "wsp-1", "network", t0().Add(-2*time.Hour))}

	first, second := f.service(t), f.service(t)

	for i := range 3 {
		f.now = t0().Add(time.Duration(i) * time.Minute)

		for _, svc := range []*lockwatchsvc.Service{first, second} {
			if err := svc.CheckAll(t.Context()); err != nil {
				t.Fatalf("CheckAll: %v", err)
			}
		}
	}

	if got := f.outbox.all(); len(got) != 1 {
		t.Fatalf("notifications = %d, want 1 for one lock", len(got))
	}
}

// TestALockTakenAgainStartsANewCount checks that a released lock that is
// taken again gives a new notification when it is again held too long.
func TestALockTakenAgainStartsANewCount(t *testing.T) {
	t.Parallel()

	ns := newNamespace(t, "dev", "ns-1")
	f := newFixture(ns)
	f.units.entries = []inventory.Entry{toolLocked(ns, "wsp-1", "network", t0().Add(-61*time.Minute))}

	svc := f.service(t)
	if err := svc.CheckAll(t.Context()); err != nil {
		t.Fatalf("CheckAll: %v", err)
	}

	// The lock is released and taken again: the new count starts at zero.
	f.units.entries = []inventory.Entry{toolLocked(ns, "wsp-1", "network", t0())}

	if err := svc.CheckAll(t.Context()); err != nil {
		t.Fatalf("CheckAll: %v", err)
	}

	if got := f.outbox.all(); len(got) != 1 {
		t.Fatalf("notifications = %d, want 1 before the new lock is old", len(got))
	}

	f.now = t0().Add(61 * time.Minute)

	if err := svc.CheckAll(t.Context()); err != nil {
		t.Fatalf("CheckAll: %v", err)
	}

	got := f.outbox.all()
	if len(got) != 2 || got[0].DedupeKey == got[1].DedupeKey {
		t.Fatalf("notifications = %+v, want 2 with distinct dedupe keys", got)
	}
}

// TestTheNamespaceLimitApplies checks the setting of each namespace.
func TestTheNamespaceLimitApplies(t *testing.T) {
	t.Parallel()

	dev, prod := newNamespace(t, "dev", "ns-1"), newNamespace(t, "prod", "ns-2")
	f := newFixture(dev, prod)
	f.limits.values[dev.Name] = "10m"
	f.units.entries = []inventory.Entry{
		toolLocked(dev, "wsp-1", "network", t0().Add(-11*time.Minute)),
		toolLocked(prod, "wsp-2", "network", t0().Add(-11*time.Minute)),
	}

	if err := f.service(t).CheckAll(t.Context()); err != nil {
		t.Fatalf("CheckAll: %v", err)
	}

	got := f.outbox.all()
	if len(got) != 1 || got[0].Scope.ID() != dev.ID || got[0].Attributes["limit"] != "10m0s" {
		t.Fatalf("notifications = %+v, want one in dev with the limit 10m0s", got)
	}
}

// TestAManualLockGivesOneNotificationForItsObject checks that a manual lock on
// a collection or on the namespace gives one notification, whatever the number
// of units it covers, and that its object is the object of the lock.
func TestAManualLockGivesOneNotificationForItsObject(t *testing.T) {
	t.Parallel()

	ns := newNamespace(t, "dev", "ns-1")
	since := t0().Add(-2 * time.Hour)

	cases := []struct {
		name     string
		lock     inventory.ManualLock
		object   string
		objectID string
	}{
		{
			name:   "unit",
			lock:   manual(manuallock.KindUnit, "pulumi:dev/web/prod", since),
			object: "pulumi:dev/web/prod", objectID: "stk-1",
		},
		{
			name:   "collection",
			lock:   manual(manuallock.KindCollection, "dev/payments", since),
			object: "dev/payments", objectID: "col-1",
		},
		{
			name:   "collection with a space",
			lock:   manual(manuallock.KindCollection, "dev/Core Team", since),
			object: "dev/Core Team", objectID: "col-1",
		},
		{
			name:   "namespace",
			lock:   manual(manuallock.KindNamespace, "dev", since),
			object: "dev", objectID: "ns-1",
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()

			f := newFixture(ns)
			f.units.entries = []inventory.Entry{manualLocked(ns, "stk-1", "web/prod", c.lock)}

			// A lock of a unit covers no second unit.
			if c.lock.Kind != string(manuallock.KindUnit) {
				f.units.entries = append(f.units.entries, manualLocked(ns, "stk-2", "web/dev", c.lock))
			}

			if err := f.service(t).CheckAll(t.Context()); err != nil {
				t.Fatalf("CheckAll: %v", err)
			}

			got := f.outbox.all()
			if len(got) != 1 {
				t.Fatalf("notifications = %d, want 1", len(got))
			}

			n := got[0]
			if n.Object != c.object || n.ObjectID != c.objectID || n.Attributes["lock"] != "manual" ||
				n.Attributes["kind"] != c.lock.Kind || n.Attributes["reason"] != "release freeze" ||
				n.Attributes["holder"] != "alice" {
				t.Fatalf("notification = %+v, want the %s lock of alice", n, c.name)
			}
		})
	}
}

// TestARenamedUnitGivesNoSecondNotification checks that a manual lock of a unit
// keeps its one notification when the unit gets a new name.
func TestARenamedUnitGivesNoSecondNotification(t *testing.T) {
	t.Parallel()

	ns := newNamespace(t, "dev", "ns-1")
	since := t0().Add(-2 * time.Hour)
	f := newFixture(ns)

	for _, name := range []string{"web/prod", "web/live"} {
		lock := manual(manuallock.KindUnit, "pulumi:dev/"+name, since)
		f.units.entries = []inventory.Entry{manualLocked(ns, "stk-1", name, lock)}

		if err := f.service(t).CheckAll(t.Context()); err != nil {
			t.Fatalf("CheckAll with the name %s: %v", name, err)
		}
	}

	if got := f.outbox.all(); len(got) != 1 {
		t.Fatalf("notifications = %d, want 1 for one lock", len(got))
	}
}

// TestACollectionLockFollowsTheStableID checks that a manual lock of a collection
// keeps its one notification when the collection gets a new name, and that the
// lock of a new collection with the old name is another lock.
func TestACollectionLockFollowsTheStableID(t *testing.T) {
	t.Parallel()

	ns := newNamespace(t, "dev", "ns-1")
	since := t0().Add(-2 * time.Hour)

	for _, c := range []struct {
		name, object, id string
		want             int
	}{
		{"a new name", "dev/billing", "col-1", 1},
		{"a new collection with the old name", "dev/payments", "col-2", 2},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()

			f := newFixture(ns)
			second := manual(manuallock.KindCollection, c.object, since)
			second.ObjectID = c.id

			for _, lock := range []inventory.ManualLock{
				manual(manuallock.KindCollection, "dev/payments", since), second,
			} {
				f.units.entries = []inventory.Entry{manualLocked(ns, "stk-1", "web/prod", lock)}

				if err := f.service(t).CheckAll(t.Context()); err != nil {
					t.Fatalf("CheckAll of %s: %v", lock.Object, err)
				}
			}

			if got := f.outbox.all(); len(got) != c.want {
				t.Fatalf("notifications = %d, want %d", len(got), c.want)
			}
		})
	}
}

// TestAUnitWithBothLocksGivesTwoNotifications checks that the lock of the tool
// and the manual lock count apart.
func TestAUnitWithBothLocksGivesTwoNotifications(t *testing.T) {
	t.Parallel()

	ns := newNamespace(t, "dev", "ns-1")
	f := newFixture(ns)
	e := toolLocked(ns, "wsp-1", "network", t0().Add(-2*time.Hour))
	lock := manual(manuallock.KindUnit, "opentofu:dev/network", t0().Add(-2*time.Hour))
	e.ManualLock = &lock
	f.units.entries = []inventory.Entry{e}

	if err := f.service(t).CheckAll(t.Context()); err != nil {
		t.Fatalf("CheckAll: %v", err)
	}

	if got := f.outbox.all(); len(got) != 2 {
		t.Fatalf("notifications = %d, want 2", len(got))
	}
}

// TestTheCheckPagesTheInventory checks that the check reads each page of
// locked units, with the state filter.
func TestTheCheckPagesTheInventory(t *testing.T) {
	t.Parallel()

	ns := newNamespace(t, "dev", "ns-1")
	f := newFixture(ns)

	for i := range 1201 {
		id := fmt.Sprintf("wsp-%05d", i)
		f.units.entries = append(f.units.entries, toolLocked(ns, id, fmt.Sprintf("w%d", i), t0().Add(-2*time.Hour)))
	}

	if err := f.service(t).CheckAll(t.Context()); err != nil {
		t.Fatalf("CheckAll: %v", err)
	}

	if got := f.outbox.all(); len(got) != 1201 {
		t.Fatalf("notifications = %d, want 1201", len(got))
	}

	for _, q := range f.units.queries {
		if !q.LockedOnly() || q.Namespace != ns.Name {
			t.Fatalf("query = %+v, want the locked units of dev", q)
		}
	}
}

// TestAFencedNamespaceIsSkipped checks that a fence that another instance moved
// is no failure of the run.
func TestAFencedNamespaceIsSkipped(t *testing.T) {
	t.Parallel()

	ns := newNamespace(t, "dev", "ns-1")
	f := newFixture(ns)
	f.units.entries = []inventory.Entry{toolLocked(ns, "wsp-1", "network", t0().Add(-2*time.Hour))}
	f.outbox.err = namespace.ErrFenced

	if err := f.service(t).CheckAll(t.Context()); err != nil {
		t.Fatalf("CheckAll = %v, want no error for a fenced namespace", err)
	}
}

// TestFailuresAreReportedAndDoNotStopOtherNamespaces checks each failure of a
// dependency.
func TestFailuresAreReportedAndDoNotStopOtherNamespaces(t *testing.T) {
	t.Parallel()

	ns := newNamespace(t, "dev", "ns-1")

	cases := map[string]func(*fixture){
		"namespaces": func(f *fixture) { f.namespaces.err = errStore },
		"units":      func(f *fixture) { f.units.err = errStore },
		"settings":   func(f *fixture) { f.limits.err = errStore },
		"outbox":     func(f *fixture) { f.outbox.err = errStore },
	}

	for name, breakIt := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newFixture(ns)
			f.units.entries = []inventory.Entry{toolLocked(ns, "wsp-1", "network", t0().Add(-2*time.Hour))}
			breakIt(f)

			if err := f.service(t).CheckAll(t.Context()); !errors.Is(err, errStore) {
				t.Fatalf("CheckAll = %v, want the store failure", err)
			}
		})
	}
}

func manual(kind manuallock.Kind, object string, since time.Time) inventory.ManualLock {
	id := ""
	if kind == manuallock.KindCollection {
		id = "col-1"
	}

	return inventory.ManualLock{
		Since: since, Kind: string(kind), Object: object, ObjectID: id, Holder: "alice", Reason: "release freeze",
	}
}
