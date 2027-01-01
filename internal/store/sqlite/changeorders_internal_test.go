package sqlite

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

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
VALUES (?, ?, ?, ?, ?, 1)`, ns.String(), tool, name, id, name)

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
VALUES (?, ?, ?, ?, 1, 2)`, u.Namespace().String(), u.Tool(), u.UnitID(), u.UnitName())
}

// RemakeNamespace makes the namespace name again under a new ID.
func (f *changeOrderFixture) RemakeNamespace(t *testing.T, name namespace.Name) namespace.Fence {
	t.Helper()

	return remakeChangeOrderNamespace(t, f.Store, name)
}

// DamageTitle writes a title with a newline past the store.
func (f *changeOrderFixture) DamageTitle(t *testing.T, id changeorder.ID) {
	t.Helper()
	coExec(t, f.Store, `UPDATE change_orders SET title = 'damaged' || char(10) || 'title' WHERE id = ?`, id.String())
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
// with the foreign keys off, as a purge would, and makes it again under the
// same name with a new ID. The change orders of the old namespace stay, so
// the test shows that the stable ID keeps them out of the new namespace.
func remakeChangeOrderNamespace(t *testing.T, s *Store, name namespace.Name) namespace.Fence {
	t.Helper()

	conn, err := s.conn.Conn(t.Context())
	if err != nil {
		t.Fatalf("open a connection: %v", err)
	}

	defer func() {
		if err := conn.Close(); err != nil {
			t.Errorf("close the connection: %v", err)
		}
	}()

	for _, q := range []string{
		`PRAGMA foreign_keys = OFF`,
		`DELETE FROM inventory WHERE namespace = '` + name.String() + `'`,
		`DELETE FROM namespaces WHERE name = '` + name.String() + `'`,
		`PRAGMA foreign_keys = ON`,
	} {
		if _, err := conn.ExecContext(t.Context(), q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}

	return makeChangeOrderNamespace(t, s, name)
}

// changeOrderEntries returns the audit entries of ns with their action.
func changeOrderEntries(t *testing.T, s *Store, ns namespace.Name) []audit.Entry {
	t.Helper()

	rows, err := s.conn.QueryContext(
		t.Context(),
		`SELECT action FROM audit_entries WHERE namespace = ? ORDER BY sequence`,
		ns.String(),
	)
	if err != nil {
		t.Fatalf("read audit entries: %v", err)
	}

	defer func() {
		if err := rows.Close(); err != nil {
			t.Errorf("close the rows: %v", err)
		}
	}()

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

	if _, err := s.conn.ExecContext(t.Context(), q, args...); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
}

// TestChangeOrderConformance runs the change order suite against SQLite.
func TestChangeOrderConformance(t *testing.T) {
	t.Parallel()

	changeordertest.RunStore(t, func(t *testing.T) changeorder.Store {
		t.Helper()

		return newChangeOrderFixture(openInternalTemplated(t))
	})
}

// TestChangeOrderSchemaHostile writes rows past the adapter. The schema
// refuses each one alone.
func TestChangeOrderSchemaHostile(t *testing.T) {
	t.Parallel()

	const insert = `INSERT INTO change_orders (id, namespace_id, title, description, creator_id, creator_subject,
creator_kind, state, version, revision, close_reason, closed_at_ms, created_at_ms, updated_at_ms)
SELECT ?, id, ?, ?, 'prn-alice', 'alice', 'person', ?, ?, 1, ?, ?, 1, 1 FROM namespaces WHERE name = 'acme'`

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

	s := openInternalTemplated(t)
	makeChangeOrderNamespace(t, s, "acme")

	ok := good
	_, err := s.conn.ExecContext(
		t.Context(),
		insert,
		string(changeorder.NewID()),
		ok.title,
		ok.description,
		ok.state,
		ok.version,
		ok.reason,
		ok.closedAt,
	)
	if err != nil {
		t.Fatalf("insert a good row: %v", err)
	}

	for name, edit := range cases {
		r := good
		edit(&r)

		_, rowErr := s.conn.ExecContext(
			t.Context(),
			insert,
			string(changeorder.NewID()),
			r.title,
			r.description,
			r.state,
			r.version,
			r.reason,
			r.closedAt,
		)
		if rowErr == nil {
			t.Errorf("%s: the schema took the row", name)
		}
	}
}

// TestChangeOrderBackupRoundTrip takes a portable backup with one closed
// change order, restores it and reads the same change order. A backup with
// a damaged change order row fails its stage as corrupt.
func TestChangeOrderBackupRoundTrip(t *testing.T) {
	t.Parallel()

	t.Run("round trip", func(t *testing.T) {
		t.Parallel()

		fx := newChangeOrderFixture(openInternalTemplated(t))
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

		fx := newChangeOrderFixture(openInternalTemplated(t))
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
