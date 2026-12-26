package dustpan

import (
	"context"
	"log/slog"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/lockwatchsvc"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/inventory"
	"opendustpan.org/opendustpan/pkg/manuallock"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/notify"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/setting"
)

// watchedLocks is the ports of the lock check: one namespace, its locked
// units, the default limit, and an outbox that keeps the notifications.
type watchedLocks struct {
	entries []inventory.Entry
	notes   []notify.Notification
}

func (*watchedLocks) ListNamespaces(context.Context) ([]namespace.Namespace, error) {
	return []namespace.Namespace{liveShop()}, nil
}

func (w *watchedLocks) QueryUnits(_ context.Context, q inventory.UnitQuery) ([]inventory.Entry, error) {
	return inventory.PageUnits(w.entries, q), nil
}

func (*watchedLocks) Effective(context.Context, setting.Scope, string) (setting.Item, error) {
	return setting.Effective(lockwatchsvc.SettingDeclarations()[0], nil, nil), nil
}

func (w *watchedLocks) Append(_ context.Context, _ namespace.Fence, ns []notify.Notification) error {
	w.notes = append(w.notes, ns...)

	return nil
}

// TestManualLockNoticeReachesAReaderOfTheUnit proves, with the lock check and
// the reader together, that a person who can read a unit gets the notification
// of a manual lock on it. The grant follows the stable ID of the unit, so a
// person who can read only another unit with that name gets nothing.
func TestManualLockNoticeReachesAReaderOfTheUnit(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)

	var e inventory.Entry

	e.Tool, e.Namespace, e.Name, e.UnitID = "opentofu", "shop", "network", "ws-new"
	e.ManualLock = &inventory.ManualLock{
		Since: now.Add(-2 * time.Hour), Kind: string(manuallock.KindUnit), Object: "opentofu:shop/network",
		Holder: "bob", Reason: "release freeze",
	}

	w := &watchedLocks{entries: []inventory.Entry{e}, notes: nil}

	svc, err := lockwatchsvc.New(lockwatchsvc.Config{
		Namespaces: w, Units: w, Settings: w, Outbox: w, Now: func() time.Time { return now },
		Log: slog.New(slog.DiscardHandler),
	})
	if err != nil {
		t.Fatalf("lockwatchsvc.New: %v", err)
	}

	if err := svc.CheckAll(t.Context()); err != nil || len(w.notes) != 1 {
		t.Fatalf("CheckAll = %v with %d notifications, want one", err, len(w.notes))
	}

	alice := testPrincipal()
	alice.ID, alice.Subject, alice.Kind, alice.Namespace = "prn-alice", "alice", principal.KindPerson, "shop"

	for granted, want := range map[string]bool{"ws-new": true, "ws-old": false} {
		denials := &stubDenials{entries: nil, err: nil}
		r := &notifyReader{
			principals: stubPrincipals{p: alice, err: nil}, namespaces: stubNamespaces{ns: liveShop(), err: nil},
			authz: unitIDAuthz{unitID: granted}, denials: denials,
		}

		got, err := r.CanRead(t.Context(), alice.ID, w.notes[0])
		if err != nil || got != want {
			t.Errorf(
				"CanRead with a grant on %s = %t, %v (denials %+v), want %t",
				granted,
				got,
				err,
				denials.entries,
				want,
			)
		}
	}
}

// unitIDAuthz allows each action on a namespace, and each action on the unit
// with the stable ID unitID.
type unitIDAuthz struct{ unitID string }

func (a unitIDAuthz) Authorize(_ context.Context, _ identity.Principal, _ identity.Action, o identity.Object) error {
	if o.IsUnit() && o.UnitID() != a.unitID {
		return identity.ErrDenied
	}

	return nil
}

func (unitIDAuthz) ListObjects(_ context.Context, p identity.Principal, _ identity.Action) (identity.Scope, error) {
	return identity.AdminScope(p), nil
}
