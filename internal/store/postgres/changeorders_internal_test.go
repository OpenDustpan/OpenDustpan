package postgres

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/pgtest"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/changeorder"
	"opendustpan.org/opendustpan/pkg/changeorder/changeordertest"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/store/storetest"
)

// changeOrderFixture is the store under the change order suite, with the
// helper methods of the suite.
type changeOrderFixture struct {
	*Store

	mu  sync.Mutex
	seq int
}

func newChangeOrderFixture(s *Store) *changeOrderFixture {
	return &changeOrderFixture{Store: s, mu: sync.Mutex{}, seq: 0}
}

// MakeNamespace makes the namespace name.
func (f *changeOrderFixture) MakeNamespace(t *testing.T, name namespace.Name) namespace.Fence {
	t.Helper()

	return makeChangeOrderNamespace(t, f.Store, name)
}

// BumpFence raises the failover version of each namespace.
func (f *changeOrderFixture) BumpFence(t *testing.T, name namespace.Name) namespace.Fence {
	t.Helper()

	if _, err := f.BumpFailoverVersions(t.Context()); err != nil {
		t.Fatalf("bump failover versions: %v", err)
	}

	ns, err := f.GetNamespace(t.Context(), name)
	if err != nil {
		t.Fatalf("get namespace: %v", err)
	}

	return ns.Fence()
}

// AddUnit inserts an inventory row of the unit.
func (f *changeOrderFixture) AddUnit(t *testing.T, ns namespace.Name, tool, name string) identity.Object {
	t.Helper()

	f.mu.Lock()
	f.seq++
	id := fmt.Sprintf("unit-%s-%d", ns, f.seq)
	f.mu.Unlock()

	coExec(t, f.Store, `INSERT INTO inventory (namespace, tool, name, unit_id, display_name, last_changed_ms)
VALUES ($1, $2, $3, $4, $5, 1)`, ns.String(), tool, name, id, name)

	u, err := identity.UnitObject(tool, ns, name)
	if err != nil {
		t.Fatalf("UnitObject: %v", err)
	}

	return u.WithUnitID(id)
}

// DeleteUnit inserts the deleted row of the unit. Its inventory row stays.
func (f *changeOrderFixture) DeleteUnit(t *testing.T, u identity.Object) {
	t.Helper()
	coExec(t, f.Store, `INSERT INTO inventory_deleted (namespace, tool, unit_id, name, deleted_at_ms, purge_after_ms)
VALUES ($1, $2, $3, $4, 1, 2)`, u.Namespace().String(), u.Tool(), u.UnitID(), u.UnitName())
}

// RemakeNamespace makes the namespace name again under a new ID.
func (f *changeOrderFixture) RemakeNamespace(t *testing.T, name namespace.Name) namespace.Fence {
	t.Helper()

	return remakeChangeOrderNamespace(t, f.Store, name)
}

// DamageTitle writes a title with a newline past the store.
func (f *changeOrderFixture) DamageTitle(t *testing.T, id changeorder.ID) {
	t.Helper()
	coExec(t, f.Store, `UPDATE change_orders SET title = E'damaged\ntitle' WHERE id = $1`, id.String())
}

// AuditEntries returns the audit entries of ns.
func (f *changeOrderFixture) AuditEntries(t *testing.T, ns namespace.Name) []audit.Entry {
	t.Helper()

	return changeOrderEntries(t, f.Store, ns)
}

// makeChangeOrderNamespace makes the namespace name and returns its fence.
func makeChangeOrderNamespace(t *testing.T, s *Store, name namespace.Name) namespace.Fence {
	t.Helper()

	ns := namespace.Namespace{
		ID:                  namespace.NewID(),
		CreatedAt:           time.UnixMilli(1_700_000_000_000).UTC(),
		Name:                name,
		PrimaryInstallation: "eu-west",
		FailoverVersion:     1,
		Overrides:           namespace.Overrides{Forced: false, Unlocked: false},
	}
	if err := s.CreateNamespace(t.Context(), ns); err != nil {
		t.Fatalf("create namespace: %v", err)
	}

	return ns.Fence()
}

// remakeChangeOrderNamespace removes the namespace name and its inventory
// with the foreign key triggers off, as a purge would, and makes it again
// under the same name with a new ID. The change orders of the old namespace
// stay, so the test shows that the stable ID keeps them out of the new
// namespace.
func remakeChangeOrderNamespace(t *testing.T, s *Store, name namespace.Name) namespace.Fence {
	t.Helper()

	conn, err := s.pool.Acquire(t.Context())
	if err != nil {
		t.Fatalf("acquire a connection: %v", err)
	}

	defer conn.Release()

	for _, q := range []string{
		`SET session_replication_role = replica`,
		`DELETE FROM inventory WHERE namespace = '` + name.String() + `'`,
		`DELETE FROM namespaces WHERE name = '` + name.String() + `'`,
		`SET session_replication_role = DEFAULT`,
	} {
		if _, err := conn.Exec(t.Context(), q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}

	return makeChangeOrderNamespace(t, s, name)
}

// changeOrderEntries returns the audit entries of ns with their action.
func changeOrderEntries(t *testing.T, s *Store, ns namespace.Name) []audit.Entry {
	t.Helper()

	rows, err := s.pool.Query(t.Context(), `SELECT action FROM audit_entries WHERE namespace = $1 ORDER BY sequence`,
		ns.String())
	if err != nil {
		t.Fatalf("read audit entries: %v", err)
	}

	defer rows.Close()

	var out []audit.Entry

	for rows.Next() {
		var e audit.Entry
		if err := rows.Scan(&e.Action); err != nil {
			t.Fatalf("scan audit entry: %v", err)
		}

		e.Namespace = ns
		out = append(out, e)
	}

	if err := rows.Err(); err != nil {
		t.Fatalf("read audit entries: %v", err)
	}

	return out
}

func coExec(t *testing.T, s *Store, q string, args ...any) {
	t.Helper()

	if _, err := s.pool.Exec(t.Context(), q, args...); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
}

// openChangeOrderStore opens a store on a new migrated database. It skips
// the test when no database is set.
func openChangeOrderStore(t *testing.T) *Store {
	t.Helper()

	base := os.Getenv("DUSTPAN_TEST_POSTGRES_URL")
	if base == "" {
		t.Skip("set DUSTPAN_TEST_POSTGRES_URL to run")
	}

	return openStoreURL(t, pgtest.MigratedURL(t, base))
}

// TestChangeOrderConformance runs the change order suite against PostgreSQL.
func TestChangeOrderConformance(t *testing.T) {
	t.Parallel()

	changeordertest.RunStore(t, func(t *testing.T) changeorder.Store {
		t.Helper()

		return newChangeOrderFixture(openChangeOrderStore(t))
	})
}

// TestChangeOrderSchemaHostile writes rows past the adapter. The schema
// refuses each one alone.
func TestChangeOrderSchemaHostile(t *testing.T) {
	t.Parallel()

	const insert = `INSERT INTO change_orders (id, namespace_id, title, description, creator_id, creator_subject,
creator_kind, state, version, revision, close_reason, closed_at_ms, created_at_ms, updated_at_ms)
SELECT $1, id, $2, $3, 'prn-alice', 'alice', 'person', $4, $5, 1, $6, $7, 1, 1 FROM namespaces WHERE name = 'acme'`

	type row struct {
		title, description, state, reason string
		version                           int64
		closedAt                          any
	}

	good := row{title: "t", description: "", state: "planning", reason: "", version: 1, closedAt: nil}

	cases := map[string]func(r *row){
		"unknown state":             func(r *row) { r.state = "merged" },
		"title of 201 characters":   func(r *row) { r.title = strings.Repeat("a", 201) },
		"empty title":               func(r *row) { r.title = "" },
		"description of 16 KiB+1":   func(r *row) { r.description = strings.Repeat("d", changeorder.MaxDescription+1) },
		"closure with no reason":    func(r *row) { r.state, r.closedAt = "closed", int64(1) },
		"closure with blank reason": func(r *row) { r.state, r.reason, r.closedAt = "closed", "  ", int64(1) },
		"version 0":                 func(r *row) { r.version = 0 },
	}

	s := openChangeOrderStore(t)
	makeChangeOrderNamespace(t, s, "acme")

	ok := good
	_, err := s.pool.Exec(t.Context(), insert, string(changeorder.NewID()), ok.title, ok.description, ok.state,
		ok.version, ok.reason, ok.closedAt)
	if err != nil {
		t.Fatalf("insert a good row: %v", err)
	}

	for name, edit := range cases {
		r := good
		edit(&r)

		_, rowErr := s.pool.Exec(t.Context(), insert, string(changeorder.NewID()), r.title, r.description, r.state,
			r.version, r.reason, r.closedAt)
		if rowErr == nil {
			t.Errorf("%s: the schema took the row", name)
		}
	}
}

// concurrentFixture makes acme with the unit net and returns the fixture,
// the fence and the unit.
func concurrentFixture(t *testing.T) (*changeOrderFixture, namespace.Fence, identity.Object) {
	t.Helper()

	fx := newChangeOrderFixture(openChangeOrderStore(t))
	f := fx.MakeNamespace(t, "acme")
	net := fx.AddUnit(t, "acme", "pulumi", "net")

	return fx, f, net
}

func coEntry(action string) []audit.Entry {
	return []audit.Entry{{
		At: time.UnixMilli(1_800_000_000_000).UTC(), Namespace: "acme", Subject: "alice", IDPSubject: "", TokenID: "",
		Action: action, Object: "acme", Version: "", ValuePath: "", ValueCount: nil, Changes: nil, SourceIP: "",
		UserAgent: "", Channel: audit.ChannelAPI, Kind: audit.KindChange, Outcome: audit.OutcomeSuccess, RequestID: "",
		ObjectID: "", PrevHash: "", Hash: "", Sequence: 0, FenceVersion: 0, PrincipalKind: "", JobID: "", Reason: "",
		Origin: nil,
	}}
}

// TestChangeOrderConcurrentCreates runs creates at the same time on one
// unit. The lock of the creates of the namespace makes them count one
// after the other, so the store keeps the limit of open change orders of a
// unit.
func TestChangeOrderConcurrentCreates(t *testing.T) {
	t.Parallel()

	s, f, net := concurrentFixture(t)

	const tries = changeorder.MaxOpenPerUnit + 8

	var (
		wg      sync.WaitGroup
		mu      sync.Mutex
		created int
		limited int
	)

	for i := range tries {
		wg.Go(func() {
			o, err := changeorder.NewOrder(changeorder.Input{
				Namespace:   "acme",
				Title:       fmt.Sprintf("Order %d", i),
				Description: "",
				Units:       []identity.Object{net},
				Creator: changeorder.Actor{
					PrincipalID: "prn-alice",
					Subject:     "alice",
					Kind:        identity.KindPerson,
					Agent:       "",
				},
			}, time.UnixMilli(1_800_000_000_000))
			if err != nil {
				t.Errorf("NewOrder: %v", err)

				return
			}

			_, err = s.CreateChangeOrder(
				context.WithoutCancel(t.Context()),
				o,
				changeorder.Fenced{Fence: f, Entries: coEntry("test:create")},
			)

			mu.Lock()
			defer mu.Unlock()

			switch {
			case err == nil:
				created++
			case errors.Is(err, changeorder.ErrLimit):
				limited++
			default:
				t.Errorf("CreateChangeOrder: %v", err)
			}
		})
	}

	wg.Wait()

	if created != changeorder.MaxOpenPerUnit || limited != tries-changeorder.MaxOpenPerUnit {
		t.Fatalf("created %d, limited %d; want %d and %d", created, limited, changeorder.MaxOpenPerUnit,
			tries-changeorder.MaxOpenPerUnit)
	}
}

// TestChangeOrderCloseAndExpireAtOnce runs a close and an expiry of one
// idle change order at the same time, a few times. One of them ends it, and
// the audit log has one entry of the end.
func TestChangeOrderCloseAndExpireAtOnce(t *testing.T) {
	t.Parallel()

	const rounds = 5

	for range rounds {
		closeAndExpireOnce(t)
	}
}

// closeAndExpireOnce runs one round of TestChangeOrderCloseAndExpireAtOnce.
func closeAndExpireOnce(t *testing.T) {
	t.Helper()

	fx, f, net := concurrentFixture(t)
	alice := changeorder.Actor{PrincipalID: "prn-alice", Subject: "alice", Kind: identity.KindPerson, Agent: ""}

	o, err := changeorder.NewOrder(changeorder.Input{
		Namespace: "acme", Title: "Idle", Description: "", Creator: alice, Units: []identity.Object{net},
	}, time.UnixMilli(1_700_000_000_000))
	if err != nil {
		t.Fatalf("NewOrder: %v", err)
	}

	_, err = fx.CreateChangeOrder(t.Context(), o, changeorder.Fenced{Fence: f, Entries: coEntry("test:create")})
	if err != nil {
		t.Fatalf("CreateChangeOrder: %v", err)
	}

	later := time.UnixMilli(1_700_000_000_000).Add(changeorder.DefaultIdleTimeout + time.Hour)
	ctx := context.WithoutCancel(t.Context())

	var (
		wg   sync.WaitGroup
		errs [2]error
	)

	wg.Go(func() {
		_, errs[0] = fx.CloseChangeOrder(ctx, o.ID(), changeorder.Closure{By: alice, Reason: "Done.", At: later}, 1,
			changeorder.Fenced{Fence: f, Entries: coEntry("test:close")})
	})
	wg.Go(func() {
		_, errs[1] = fx.ExpireChangeOrder(
			ctx,
			o.ID(),
			later,
			changeorder.Fenced{Fence: f, Entries: coEntry("test:expire")},
		)
	})
	wg.Wait()

	passed := 0

	for _, e := range errs {
		switch {
		case e == nil:
			passed++
		case errors.Is(e, changeorder.ErrConflict), errors.Is(e, changeorder.ErrFinished):
		default:
			t.Fatalf("unexpected error: %v", e)
		}
	}

	ends := countEnds(t, fx)

	read, err := fx.GetChangeOrder(t.Context(), o.ID())
	if err != nil || !read.State().Terminal() || passed != 1 || ends != 1 {
		t.Fatalf("state %s, %d writes passed, %d end entries, %v; want one end", read.State(), passed, ends, err)
	}
}

// countEnds returns the count of the close and expiry entries of acme.
func countEnds(t *testing.T, fx *changeOrderFixture) int {
	t.Helper()

	ends := 0

	entries := fx.AuditEntries(t, "acme")
	for i := range entries {
		if entries[i].Action == "test:close" || entries[i].Action == "test:expire" {
			ends++
		}
	}

	return ends
}

// TestChangeOrderBackupRoundTrip takes a portable backup with one closed
// change order, restores it and reads the same change order. A backup with
// a damaged change order row fails its stage as corrupt.
func TestChangeOrderBackupRoundTrip(t *testing.T) {
	t.Parallel()

	t.Run("round trip", func(t *testing.T) {
		t.Parallel()

		fx := newChangeOrderFixture(openChangeOrderStore(t))
		o := storedClosedOrder(t, fx)

		files, sum, descs := storetest.PortableFiles(t, fx.Store)

		_, err := fx.StagePortable(t.Context(), storetest.PortableOpener(files), backup.WantOf(sum), descs,
			storetest.StageAs(t, fx.Store))
		if err != nil {
			t.Fatalf("stage the backup: %v", err)
		}

		if err = fx.ApplyStaging(t.Context()); err != nil {
			t.Fatalf("restore the backup: %v", err)
		}

		got, err := fx.GetChangeOrder(t.Context(), o.ID())
		if err != nil {
			t.Fatalf("GetChangeOrder after the restore: %v", err)
		}

		gc, closed := got.Closure()
		if got.Title() != o.Title() || got.State() != o.State() || got.Version() != o.Version() || !closed ||
			gc.Reason != "Done." || len(got.Current().Units()) != 2 {
			t.Fatalf("restored %+v, want %+v", got, o)
		}
	})

	t.Run("damaged row", func(t *testing.T) {
		t.Parallel()

		fx := newChangeOrderFixture(openChangeOrderStore(t))
		o := storedClosedOrder(t, fx)
		fx.DamageTitle(t, o.ID())

		files, sum, descs := storetest.PortableFiles(t, fx.Store)

		_, err := fx.StagePortable(t.Context(), storetest.PortableOpener(files), backup.WantOf(sum), descs,
			storetest.StageAs(t, fx.Store))
		if !errors.Is(err, backup.ErrCorrupt) {
			t.Fatalf("stage of a damaged change order = %v, want backup.ErrCorrupt", err)
		}
	})
}

// storedClosedOrder stores a change order of two units in acme and closes
// it.
func storedClosedOrder(t *testing.T, fx *changeOrderFixture) changeorder.Order {
	t.Helper()

	f := fx.MakeNamespace(t, "acme")
	alice := changeorder.Actor{PrincipalID: "prn-alice", Subject: "alice", Kind: identity.KindPerson, Agent: ""}

	units := []identity.Object{fx.AddUnit(t, "acme", "pulumi", "net"), fx.AddUnit(t, "acme", "opentofu", "db")}

	o, err := changeorder.NewOrder(changeorder.Input{
		Namespace: "acme", Title: "Rotate keys", Description: "Two units.", Creator: alice, Units: units,
	}, time.UnixMilli(1_800_000_000_000))
	if err != nil {
		t.Fatalf("NewOrder: %v", err)
	}

	entry := []audit.Entry{{
		At: time.UnixMilli(1_800_000_000_000).UTC(), Namespace: "acme", Subject: "alice", IDPSubject: "", TokenID: "",
		Action: "test:create", Object: "acme", Version: "", ValuePath: "", ValueCount: nil, Changes: nil,
		SourceIP: "", UserAgent: "", Channel: audit.ChannelAPI, Kind: audit.KindChange, Outcome: audit.OutcomeSuccess,
		RequestID: "", ObjectID: "", PrevHash: "", Hash: "", Sequence: 0, FenceVersion: 0, PrincipalKind: "",
		JobID: "", Reason: "", Origin: nil,
	}}

	if _, err = fx.CreateChangeOrder(t.Context(), o, changeorder.Fenced{Fence: f, Entries: entry}); err != nil {
		t.Fatalf("CreateChangeOrder: %v", err)
	}

	closed, err := fx.CloseChangeOrder(
		t.Context(),
		o.ID(),
		changeorder.Closure{By: alice, Reason: "Done.", At: time.UnixMilli(1_800_000_001_000)},
		1,
		changeorder.Fenced{Fence: f, Entries: entry},
	)
	if err != nil {
		t.Fatalf("CloseChangeOrder: %v", err)
	}

	return closed
}
