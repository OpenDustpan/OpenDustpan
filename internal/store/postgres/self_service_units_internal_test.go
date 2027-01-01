package postgres

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/internal/selfservice"
	"opendustpan.org/opendustpan/internal/selfservice/selfservicetest"
	"opendustpan.org/opendustpan/internal/selfservice/selfservicetest/requesttest"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/auditlock"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/db"
	"opendustpan.org/opendustpan/internal/store/selfservicestore"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/collection"
	"opendustpan.org/opendustpan/pkg/graph"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/outputshare"
)

// unitTxHarness is selfservicetest.UnitTxHarness over a Store.
type unitTxHarness struct {
	t *testing.T
	s *Store
}

func (h unitTxHarness) CreateNamespace(ctx context.Context, name namespace.Name) (namespace.Fence, error) {
	ns := internalNamespace(name)
	if err := h.s.CreateNamespace(ctx, ns); err != nil {
		return namespace.Fence{}, fmt.Errorf("create namespace: %w", err)
	}

	return ns.Fence(), nil
}

func (h unitTxHarness) InTx(ctx context.Context, fn func(tx selfservice.UnitTx) error) error {
	fence := namespace.Fence{Namespace: "payments", FailoverVersion: 1}

	return selfServiceRunner{s: h.s, units: nil}.WriteUnit(ctx, fence, func(tx selfservicestore.RequestTx) error {
		return fn(tx)
	})
}

func (h unitTxHarness) Unit(
	ctx context.Context, ns namespace.Name, tool, name string,
) (identity.Object, bool, error) {
	id, err := h.s.queries.GetInventoryUnit(
		ctx,
		db.GetInventoryUnitParams{Namespace: ns.String(), Tool: tool, Name: name},
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return identity.Object{}, false, nil
	}

	if err != nil {
		return identity.Object{}, false, fmt.Errorf("select inventory unit: %w", err)
	}

	o, err := identity.UnitObject(tool, ns, name)

	return o.WithUnitID(id), true, err
}

func (h unitTxHarness) CreateCollection(
	ctx context.Context, fence namespace.Fence, name collection.Name,
) (string, error) {
	c := collection.Collection{
		CreatedAt: time.UnixMilli(1_700_000_000_000).UTC(), ID: ident.NewID("col-"),
		Ref: collection.Ref{Namespace: fence.Namespace, Name: name},
	}

	var e audit.Entry

	e.At, e.Namespace, e.Subject = c.CreatedAt, fence.Namespace, "platform"
	e.Action, e.Object = "collection:create", fence.Namespace.String()+"/"+name.String()
	e.Channel, e.Kind, e.Outcome = audit.ChannelAPI, audit.KindChange, audit.OutcomeSuccess

	return c.ID, h.s.CreateCollection(ctx, c, fence, e)
}

func (h unitTxHarness) CollectionOf(ctx context.Context, u identity.Object) (collection.Name, error) {
	unit := graph.Unit{Namespace: u.Namespace(), Tool: u.Tool(), ID: u.UnitID()}
	held, err := h.s.GraphCollections(ctx, []graph.Unit{unit})

	return held[unit], err
}

func (h unitTxHarness) AuditEntries(ctx context.Context, ns namespace.Name) ([]audit.Entry, error) {
	listing, err := h.s.List(ctx, ns, audit.Page{Size: audit.MaxPageSize, Before: 0})
	slices.Reverse(listing.Entries)

	return listing.Entries, err
}

func TestSelfServiceUnitTxConformance(t *testing.T) {
	t.Parallel()

	selfservicetest.RunUnitTx(t, func(t *testing.T) selfservicetest.UnitTxHarness {
		t.Helper()

		return unitTxHarness{t: t, s: openForSavedViews(t)}
	})
}

// dyingUnitTx makes the unit as the store does, and then stops the server.
type dyingUnitTx struct {
	tx    pgx.Tx
	q     *db.Queries
	die   func()
	fence namespace.Fence
}

func (d dyingUnitTx) Provision(ctx context.Context, p *selfservice.Provision) (identity.Object, error) {
	locked, err := auditlock.Fence(ctx, auditlock.NewOpen(d.q), d.fence)
	if err != nil {
		return identity.Object{}, fmt.Errorf("lock the namespace: %w", err)
	}

	writer := selfServiceTx{tx: d.tx, q: d.q, units: nil, locked: locked, fence: d.fence, starts: nil}

	u, err := writer.Provision(ctx, p)
	if err == nil {
		d.die()
	}

	return u, err
}

// TestSelfServiceUnitCrash proves that a stop of the server between the write of
// a unit and the commit leaves no unit that no request owns.
func TestSelfServiceUnitCrash(t *testing.T) {
	t.Parallel()

	s := openForSavedViews(t)
	h := unitTxHarness{t: t, s: s}
	fence := ensureInternalNamespace(t, s, requesttest.Ours)
	requesttest.Publish(t, s.SelfServiceBlueprints(), fence)

	id, err := h.CreateCollection(t.Context(), fence, "databases")
	if err != nil {
		t.Fatalf("CreateCollection() = %v", err)
	}

	requesttest.RunCrash(t, &requesttest.Crash{
		Store: s.SelfServiceRequests(nil),
		Dying: func(die func()) selfservice.Store {
			return s.SelfServiceRequests(func(tx pgx.Tx) selfservice.UnitTx {
				return dyingUnitTx{tx: tx, q: s.queries.WithTx(tx), die: die, fence: fence}
			})
		},
		Count: func(ctx context.Context, table string) (int, error) {
			var n int

			if scanErr := s.pool.QueryRow(ctx, `SELECT COUNT(*) FROM `+table).Scan(&n); scanErr != nil {
				return 0, fmt.Errorf("count rows: %w", scanErr)
			}

			return n, nil
		},
		CollectionID: id,
		Fence:        fence,
	})
}

// newUnits returns a database for the cases of requesttest.Units.
func newUnits(t *testing.T) (*Store, *requesttest.Units) {
	t.Helper()

	s := openForSavedViews(t)
	h := unitTxHarness{t: t, s: s}
	fence := ensureInternalNamespace(t, s, requesttest.Ours)
	requesttest.Publish(t, s.SelfServiceBlueprints(), fence)

	id, err := h.CreateCollection(t.Context(), fence, "databases")
	if err != nil {
		t.Fatalf("CreateCollection() = %v", err)
	}

	// With this setting the create of a unit writes its first sharing rule.
	_, err = s.queries.SetNamespaceOutputSharingDefault(t.Context(), db.SetNamespaceOutputSharingDefaultParams{
		OutputSharingDefault: string(outputshare.DefaultNamespace), Name: requesttest.Ours.String(),
	})
	if err != nil {
		t.Fatalf("set the output sharing setting: %v", err)
	}

	return s, &requesttest.Units{
		Store: s.SelfServiceRequests(nil),
		Entries: func(ctx context.Context) ([]audit.Entry, error) {
			return h.AuditEntries(ctx, requesttest.Ours)
		},
		Lock:         s.PutLock,
		CollectionID: id,
		Fence:        fence,
	}
}

func TestSelfServiceUnitRule(t *testing.T) {
	t.Parallel()

	requesttest.RunUnitRule(t, func(t *testing.T) *requesttest.Units {
		t.Helper()

		_, u := newUnits(t)

		return u
	})
}

func TestSelfServiceUnitLocked(t *testing.T) {
	t.Parallel()

	_, u := newUnits(t)
	requesttest.RunUnitLocked(t, u)
}

// TestSelfServiceUnitWaitsForTheServerAuditLock proves that a change and a submit
// that make a unit wait for the lock of the scope @server before they take the
// namespace row. Each other create of a unit takes the two locks in this order,
// so another order could deadlock.
func TestSelfServiceUnitWaitsForTheServerAuditLock(t *testing.T) {
	t.Parallel()

	s, u := newUnits(t)

	writes := requesttest.UnitWrites(t, u)

	holder, err := s.pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin: %v", err)
	}

	t.Cleanup(func() {
		if endErr := holder.Rollback(context.WithoutCancel(t.Context())); endErr != nil {
			t.Errorf("roll back: %v", endErr)
		}
	})

	if err = takeServerAuditLock(t.Context(), s.queries.WithTx(holder)); err != nil {
		t.Fatalf("take the lock: %v", err)
	}

	for _, w := range writes {
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		waited := make(chan error, 1)

		go func() { waited <- w.Write(ctx) }()

		WaitUntilBlocked(t, holder, waited)

		// The write waits for the first lock, so nobody holds the namespace row.
		_, rowErr := s.pool.Exec(t.Context(),
			`SELECT 1 FROM namespaces WHERE name = $1 FOR UPDATE NOWAIT`, requesttest.Ours.String())
		if rowErr != nil {
			t.Errorf("%s took the namespace row before the lock of the scope @server: %v", w.Name, rowErr)
		}

		err = <-waited

		cancel()

		if err == nil || !strings.Contains(err.Error(), "lock server audit scope") {
			t.Errorf("%s = %v, want a wait for the lock of the scope @server", w.Name, err)
		}
	}
}
