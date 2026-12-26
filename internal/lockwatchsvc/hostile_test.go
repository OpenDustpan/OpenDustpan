package lockwatchsvc_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/lockwatchsvc"
	"opendustpan.org/opendustpan/pkg/inventory"
	"opendustpan.org/opendustpan/pkg/manuallock"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/notify"
)

// TestParseLimitRefusesHostileValues sends each hostile value straight to the
// parser of the limit, the boundary check of the setting.
func TestParseLimitRefusesHostileValues(t *testing.T) {
	t.Parallel()

	hostile := []string{
		"", " ", "1h ", " 1h", "1h\n", "1h\r\nX-Injected: 1", "0", "0s", "-1h", "59s", "59.999s",
		"721h", "720h1ns", "9223372036854775807ns", "1e9h", "1d", "one hour", "1h;rm -rf /", "١h",
		strings.Repeat("9", 4096) + "h", "NaN", "+Inf",
	}

	for _, value := range hostile {
		t.Run(value, func(t *testing.T) {
			t.Parallel()

			if d, err := lockwatchsvc.ParseLimit(value); !errors.Is(err, lockwatchsvc.ErrLimit) {
				t.Fatalf("ParseLimit(%q) = %v, %v, want ErrLimit", value, d, err)
			}

			// The reason is one fixed text for each value, so the text of a
			// hostile value never reaches an answer or a log line.
			_, err := lockwatchsvc.ParseLimit(value)
			if _, fixed := lockwatchsvc.ParseLimit("garbage"); err.Error() != fixed.Error() {
				t.Fatalf("the error %q differs from the fixed reason %q", err, fixed)
			}
		})
	}

	good := map[string]time.Duration{
		"1m": time.Minute, "1h0m0s": time.Hour, "90m": 90 * time.Minute, "720h": lockwatchsvc.MaxLimit,
	}
	for value, want := range good {
		if got, err := lockwatchsvc.ParseLimit(value); err != nil || got != want {
			t.Errorf("ParseLimit(%q) = %v, %v, want %v", value, got, err, want)
		}
	}
}

// TestTheDeclarationRefusesHostileValues sends hostile values to the check of
// the declaration, the layer of the settings resource.
func TestTheDeclarationRefusesHostileValues(t *testing.T) {
	t.Parallel()

	decl := lockwatchsvc.SettingDeclarations()[0]

	if decl.Default != "1h0m0s" || decl.Key != "lock.heldTooLongLimit" || decl.Level != "namespace" {
		t.Fatalf("declaration = %+v, want lock.heldTooLongLimit of a namespace with the default 1h0m0s", decl)
	}

	if err := decl.Check(decl.Default); err != nil {
		t.Fatalf("the default fails its own check: %v", err)
	}

	for _, value := range []string{"", "0s", "-1m", "721h", "1h\n", "1 h"} {
		if err := decl.Check(value); err == nil {
			t.Errorf("Check(%q) = nil, want a refusal", value)
		}
	}
}

// TestAStoredLimitThatDoesNotParseSendsNothing is the layer of the check: a
// value that passed no check (a row of another version, a restored backup)
// fails the namespace closed and sends no notification.
func TestAStoredLimitThatDoesNotParseSendsNothing(t *testing.T) {
	t.Parallel()

	for _, value := range []string{"0s", "-1h", "garbage", "1s"} {
		t.Run(value, func(t *testing.T) {
			t.Parallel()

			ns := newNamespace(t, "dev", "ns-1")
			f := newFixture(ns)
			f.limits.values[ns.Name] = value
			f.units.entries = []inventory.Entry{toolLocked(ns, "wsp-1", "network", t0().Add(-2*time.Hour))}

			if err := f.service(t).CheckAll(t.Context()); !errors.Is(err, lockwatchsvc.ErrLimit) {
				t.Fatalf("CheckAll = %v, want ErrLimit", err)
			}

			if got := f.outbox.all(); len(got) != 0 {
				t.Fatalf("notifications = %+v, want none", got)
			}
		})
	}
}

// TestRowsOfAnotherNamespaceGiveNoNotification sends rows of another namespace
// straight to the check, as a store with a broken filter would answer them.
// Each one is refused, and the rows of the namespace still report.
func TestRowsOfAnotherNamespaceGiveNoNotification(t *testing.T) {
	t.Parallel()

	dev, prod := newNamespace(t, "dev", "ns-1"), newNamespace(t, "prod", "ns-2")
	old := t0().Add(-2 * time.Hour)
	noID := manual(manuallock.KindCollection, "dev/payments", old)
	noID.ObjectID = ""

	cases := map[string]inventory.Entry{
		"a manual lock of a collection with no ID":   manualLocked(dev, "stk-9", "web/prod", noID),
		"a tool lock of a unit of another namespace": toolLocked(prod, "wsp-9", "secret-net", old),
		"a manual lock on a unit of another namespace": manualLocked(dev, "stk-9", "web/prod",
			manual(manuallock.KindUnit, "pulumi:prod/web/prod", old)),
		"a manual lock on a collection of another namespace": manualLocked(dev, "stk-9", "web/prod",
			manual(manuallock.KindCollection, "prod/payments", old)),
		"a manual lock on another namespace": manualLocked(dev, "stk-9", "web/prod",
			manual(manuallock.KindNamespace, "prod", old)),
		"a manual lock of an unknown kind": manualLocked(dev, "stk-9", "web/prod",
			manual(manuallock.Kind("everything"), "dev", old)),
		"a manual lock with an object that does not parse": manualLocked(dev, "stk-9", "web/prod",
			manual(manuallock.KindCollection, "dev/\r\nbad", old)),
		"a manual lock of a collection that names a unit": manualLocked(dev, "stk-9", "web/prod",
			manual(manuallock.KindCollection, "pulumi:dev/web/prod", old)),
		"a manual lock of another unit than the row": manualLocked(dev, "stk-9", "web/prod",
			manual(manuallock.KindUnit, "pulumi:dev/web/other", old)),
		"a manual lock of a unit that names a collection": manualLocked(dev, "stk-9", "web/prod",
			manual(manuallock.KindUnit, "dev/web", old)),
		"a manual lock of a unit in a row with no ID": manualLocked(dev, "", "web/prod",
			manual(manuallock.KindUnit, "pulumi:dev/web/prod", old)),
		"a tool lock of a unit whose name does not parse": toolLocked(dev, "wsp-9", "bad\nname", old),
	}

	for name, row := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newFixture(dev)
			f.units.entries = []inventory.Entry{toolLocked(dev, "wsp-1", "network", old)}
			f.units.foreign = []inventory.Entry{row}

			if err := f.service(t).CheckAll(t.Context()); err == nil {
				t.Fatal("CheckAll = nil, want the refusal of the row")
			}

			wantOnlyDevLock(t, f.outbox.all(), dev)
		})
	}
}

// wantOnlyDevLock fails the test unless got holds only the lock of the dev
// unit, in the scope of dev.
func wantOnlyDevLock(t *testing.T, got []notify.Notification, dev namespace.Namespace) {
	t.Helper()

	if len(got) != 1 || got[0].ObjectID != "wsp-1" {
		t.Fatalf("notifications = %+v, want only the lock of the dev unit", got)
	}

	if strings.Contains(got[0].Object, "prod") || got[0].Scope.ID() != dev.ID {
		t.Fatalf("notification %+v names another namespace", got[0])
	}
}
