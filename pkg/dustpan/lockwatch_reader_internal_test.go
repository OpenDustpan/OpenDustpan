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
		ObjectID: "ws-new", Holder: "bob", Reason: "release freeze",
	}

	note := lockNotice(t, e, now)
	for granted, want := range map[string]bool{"ws-new": true, "ws-old": false} {
		got := lockReader(t, note, stableIDAuthz{unitID: granted, collectionID: ""})
		if got.reads != want || !want && got.denied != string(identity.ActionUnitRead) {
			t.Errorf("CanRead with a grant on %q = %+v, want %t or a denied unit:read", granted, got, want)
		}
	}
}

// TestManualLockNoticeOfACollectionNeedsItsRead proves the same for a manual
// lock on a collection: a person who can read the namespace and not the
// collection gets nothing, and the denial names the read of the collection.
func TestManualLockNoticeOfACollectionNeedsItsRead(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)

	var e inventory.Entry

	e.Tool, e.Namespace, e.Name, e.UnitID, e.Collection = "opentofu", "shop", "network", "ws-new", "payments"
	e.ManualLock = &inventory.ManualLock{
		Since: now.Add(-2 * time.Hour), Kind: string(manuallock.KindCollection), Object: "shop/payments",
		ObjectID: "col-new", Holder: "bob", Reason: "release freeze",
	}

	note := lockNotice(t, e, now)
	for granted, want := range map[string]bool{"col-new": true, "col-old": false, "": false} {
		got := lockReader(t, note, stableIDAuthz{unitID: "", collectionID: granted})
		if got.reads != want || !want && got.denied != string(identity.ActionCollectionRead) {
			t.Errorf("CanRead with a grant on %q = %+v, want %t or a denied collection:read", granted, got, want)
		}
	}
}

// lockNotice runs the lock check on the unit e and returns its one notification.
func lockNotice(t *testing.T, e inventory.Entry, now time.Time) notify.Notification {
	t.Helper()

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

	return w.notes[0]
}

// lockAnswer is the answer of the reader: whether it allows the read, and the
// action of its denial entry.
type lockAnswer struct {
	reads  bool
	denied string
}

// lockReader asks whether alice, with the grants of authz, can read note.
func lockReader(t *testing.T, note notify.Notification, authz stableIDAuthz) lockAnswer {
	t.Helper()

	alice := testPrincipal()
	alice.ID, alice.Subject, alice.Kind, alice.Namespace = "prn-alice", "alice", principal.KindPerson, "shop"

	denials := &stubDenials{entries: nil, err: nil}
	r := &notifyReader{
		units:      nil,
		principals: stubPrincipals{p: alice, err: nil}, namespaces: stubNamespaces{ns: liveShop(), err: nil},
		authz: authz, denials: denials,
	}

	got, err := r.CanRead(t.Context(), alice.ID, note)
	if err != nil {
		t.Fatalf("CanRead with %+v: %v", authz, err)
	}

	answer := lockAnswer{reads: got, denied: ""}
	for i := range denials.entries {
		answer.denied += denials.entries[i].Action
	}

	return answer
}

// stableIDAuthz allows each action on a namespace, on the unit with the stable
// ID unitID and on the collection with the stable ID collectionID.
type stableIDAuthz struct{ unitID, collectionID string }

func (a stableIDAuthz) Authorize(_ context.Context, _ identity.Principal, _ identity.Action, o identity.Object) error {
	if o.IsUnit() && o.UnitID() != a.unitID || o.IsCollection() && o.CollectionID() != a.collectionID {
		return identity.ErrDenied
	}

	return nil
}

func (stableIDAuthz) ListObjects(_ context.Context, p identity.Principal, _ identity.Action) (identity.Scope, error) {
	return identity.AdminScope(p), nil
}
