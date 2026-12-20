package lockwatchsvc_test

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/lockwatchsvc"
	"opendustpan.org/opendustpan/pkg/inventory"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/notify"
	"opendustpan.org/opendustpan/pkg/setting"
)

// errStore is the failure of a fake store.
var errStore = errors.New("store failed")

// t0() is the time of the tests.
const t0Unix = 1797595200 // 2026-12-18T12:00:00Z

// t0() returns the time of the tests.
func t0() time.Time { return time.Unix(t0Unix, 0).UTC() }

// namespaces is a fake namespace list.
type namespaces struct {
	err error
	all []namespace.Namespace
}

func (n *namespaces) ListNamespaces(context.Context) ([]namespace.Namespace, error) {
	return slices.Clone(n.all), n.err
}

// units is a fake inventory. It answers the locked entries of the query
// namespace with inventory.PageUnits, so it pages as a store does. foreign
// rows are added to every answer, as a store with a broken filter would do.
type units struct {
	err     error
	entries []inventory.Entry
	foreign []inventory.Entry
	queries []inventory.UnitQuery
	mu      sync.Mutex
}

func (u *units) QueryUnits(_ context.Context, q inventory.UnitQuery) ([]inventory.Entry, error) {
	u.mu.Lock()
	u.queries = append(u.queries, q)
	u.mu.Unlock()

	if u.err != nil {
		return nil, u.err
	}

	return append(inventory.PageUnits(u.entries, q), u.foreign...), nil
}

// limits is a fake settings service: one value for each namespace, or the
// declared default.
type limits struct {
	err    error
	values map[namespace.Name]string
}

func (l *limits) Effective(_ context.Context, scope setting.Scope, key string) (setting.Item, error) {
	if l.err != nil {
		return setting.Item{}, l.err
	}

	if key != lockwatchsvc.SettingLimit {
		return setting.Item{}, setting.ErrUnknownKey
	}

	decl := lockwatchsvc.SettingDeclarations()[0]

	value, ok := l.values[scope.Namespace]
	if !ok {
		return setting.Effective(decl, nil, nil), nil
	}

	return setting.Effective(decl, &value, nil), nil
}

// outbox is a fake outbox that keeps one notification for each scope and
// dedupe key, as the port requires.
type outbox struct {
	err   error
	notes []notify.Notification
	calls int
	mu    sync.Mutex
}

func (o *outbox) Append(_ context.Context, fence namespace.Fence, ns []notify.Notification) error {
	o.mu.Lock()
	defer o.mu.Unlock()

	o.calls++

	if o.err != nil {
		return o.err
	}

	for i := range ns {
		if err := ns[i].Validate(); err != nil {
			return err
		}

		if ns[i].Scope.Name() != fence.Namespace {
			return notify.ErrInvalid
		}

		if slices.ContainsFunc(o.notes, func(n notify.Notification) bool {
			return n.Scope.ID() == ns[i].Scope.ID() && n.DedupeKey == ns[i].DedupeKey
		}) {
			continue
		}

		o.notes = append(o.notes, ns[i])
	}

	return nil
}

func (o *outbox) all() []notify.Notification {
	o.mu.Lock()
	defer o.mu.Unlock()

	return slices.Clone(o.notes)
}

// fixture holds the fakes of one test.
type fixture struct {
	namespaces *namespaces
	units      *units
	limits     *limits
	outbox     *outbox
	now        time.Time
}

func newFixture(nss ...namespace.Namespace) *fixture {
	return &fixture{
		namespaces: &namespaces{err: nil, all: nss},
		units:      &units{err: nil, entries: nil, foreign: nil, queries: nil, mu: sync.Mutex{}},
		limits:     &limits{err: nil, values: map[namespace.Name]string{}},
		outbox:     &outbox{err: nil, notes: nil, calls: 0, mu: sync.Mutex{}},
		now:        t0(),
	}
}

// service returns a new service on the fakes of f. Two services of one
// fixture share the fakes, as two instances share one database.
func (f *fixture) service(t *testing.T) *lockwatchsvc.Service {
	t.Helper()

	svc, err := lockwatchsvc.New(lockwatchsvc.Config{
		Namespaces: f.namespaces, Units: f.units, Settings: f.limits, Outbox: f.outbox,
		Now: func() time.Time { return f.now }, Log: nil,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	return svc
}

// newNamespace returns a namespace with a fixed ID.
func newNamespace(t *testing.T, name, id string) namespace.Namespace {
	t.Helper()

	n, err := namespace.ParseName(name)
	if err != nil {
		t.Fatalf("ParseName(%q): %v", name, err)
	}

	return namespace.Namespace{
		CreatedAt: t0(), ID: namespace.ID(id), Name: n, PrimaryInstallation: "",
		Overrides: namespace.Overrides{Forced: false, Unlocked: false}, FailoverVersion: 1,
	}
}

// toolLocked returns a unit of ns with a lock of the tool taken at since.
func toolLocked(ns namespace.Namespace, id, name string, since time.Time) inventory.Entry {
	e := entry(ns, "opentofu", id, name)
	e.Lock = &inventory.Lock{Since: since, Holder: "ci-bot", Operation: "plan"}

	return e
}

// manualLocked returns a unit of ns that a manual lock covers.
func manualLocked(ns namespace.Namespace, id, name string, lock inventory.ManualLock) inventory.Entry {
	e := entry(ns, "pulumi", id, name)
	e.ManualLock = &lock

	return e
}

// entry returns a live unit of ns with no lock.
func entry(ns namespace.Namespace, tool, id, name string) inventory.Entry {
	return inventory.Entry{
		LastChanged: t0(), Namespace: ns.Name, Tool: tool, Name: name, UnitID: id, DisplayName: name, Status: "",
		ResourceCount: nil, Lock: nil, LastRelease: nil, ManualLock: nil, Collection: "",
		Labels: map[string]string{},
	}
}
