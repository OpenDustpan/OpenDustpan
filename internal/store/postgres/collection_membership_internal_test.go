package postgres

import (
	"errors"
	"maps"
	"os"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/graph/graphtest"
	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/internal/pgtest"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/collection"
	"opendustpan.org/opendustpan/pkg/graph"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/inventory"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/workspace"
	"opendustpan.org/opendustpan/pkg/workspace/workspacetest"
)

// membershipURLEnv names the variable holding the PostgreSQL URL of the
// membership tests. The tests skip when it is empty.
const membershipURLEnv = "DUSTPAN_TEST_POSTGRES_URL"

// membershipFKName is the foreign key from the membership rows to their
// collection, under the name that the schema gives it.
const membershipFKName = "collection_members_namespace_collection_key_fkey"

// TestPurgeDeletesMembershipInTheFencedTransaction checks that a purge removes
// the membership of the unit only when its fence is current. A stale fence
// refuses the purge, and the membership stays with the deleted unit.
func TestPurgeDeletesMembershipInTheFencedTransaction(t *testing.T) {
	t.Parallel()

	s, ns, id := membershipSetup(t)
	e := membershipSoftDelete(t, s, ns)

	if got := membershipRows(t, s, id); got != 1 {
		t.Fatalf("memberships after delete = %d, want 1", got)
	}

	stale := namespace.Fence{Namespace: ns.Name, FailoverVersion: ns.FailoverVersion + 1}

	if err := s.PurgeWorkspace(t.Context(), id, stale, time.Time{}, e); !errors.Is(err, namespace.ErrFenced) {
		t.Fatalf("purge with a stale fence = %v, want ErrFenced", err)
	}

	if got := membershipRows(t, s, id); got != 1 {
		t.Fatalf("memberships after a refused purge = %d, want 1", got)
	}

	if err := s.PurgeWorkspace(t.Context(), id, ns.Fence(), time.Time{}, e); err != nil {
		t.Fatalf("purge: %v", err)
	}

	if got := membershipRows(t, s, id); got != 0 {
		t.Fatalf("memberships after purge = %d, want 0", got)
	}
}

// TestRestoreRemovesMembershipOfMissingCollection checks that a restore
// removes the membership of a unit whose collection no longer exists, so the
// restored unit points at no missing collection. The test drops the foreign
// key in its own schema to build that state, because the schema refuses it.
func TestRestoreRemovesMembershipOfMissingCollection(t *testing.T) {
	t.Parallel()

	s, ns, id := membershipSetup(t)
	membershipSoftDelete(t, s, ns)

	alter := "ALTER TABLE collection_members DROP CONSTRAINT " + membershipFKName
	if _, err := s.pool.Exec(t.Context(), alter); err != nil {
		t.Fatalf("drop foreign key: %v", err)
	}

	if _, err := s.pool.Exec(t.Context(), "DELETE FROM collections WHERE name_key = 'payments'"); err != nil {
		t.Fatalf("drop collection: %v", err)
	}

	if got := membershipRows(t, s, id); got != 1 {
		t.Fatalf("orphan memberships = %d, want 1", got)
	}

	graphtest.CheckMissingCollection(t, s, ns, id)

	restore := membershipEntry(time.UnixMilli(1_700_000_200_000).UTC(), ns.Name, "workspace:restore")
	if _, err := s.RestoreWorkspace(t.Context(), id, workspace.Name("web"), ns.Fence(), restore); err != nil {
		t.Fatalf("restore: %v", err)
	}

	if got := membershipRows(t, s, id); got != 0 {
		t.Fatalf("memberships after restore = %d, want 0", got)
	}
}

// membershipSetup returns a store in a fresh schema, with the namespace acme,
// the workspace web in the collection payments, and the ID of the workspace.
func membershipSetup(t *testing.T) (*Store, namespace.Namespace, workspace.ID) {
	t.Helper()

	ctx := t.Context()
	at := time.UnixMilli(1_700_000_000_000).UTC()

	s, err := Open(ctx, membershipURL(t))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}

	t.Cleanup(s.Close)

	ns := namespace.Namespace{
		ID:        namespace.NewID(),
		CreatedAt: at, Name: "acme", PrimaryInstallation: "eu-west", FailoverVersion: 1,
		Overrides: namespace.Overrides{Forced: false, Unlocked: false},
	}
	if createErr := s.CreateNamespace(ctx, ns); createErr != nil {
		t.Fatalf("create namespace: %v", createErr)
	}

	id := workspace.ID(ident.NewID("ws-"))
	w := workspace.Workspace{
		NamespaceID: "",
		CreatedAt:   at,
		UpdatedAt:   at,
		Lock:        workspace.Lock{LockedAt: time.Time{}, ID: "", Holder: "", Reason: "", TokenID: "", JobID: ""},
		LastRelease: workspace.NoRelease(),
		ID:          id,
		Ref:         workspace.Ref{Namespace: ns.Name, Name: workspace.Name("web")},
		Revision:    1,
		Overrides: namespace.Overrides{
			Forced:   false,
			Unlocked: false,
		},
		Origin:       identity.StateOrigin{Job: "", Commit: ""},
		InCollection: false,
	}
	if createErr := s.CreateWorkspace(ctx, w, ns.Fence()); createErr != nil {
		t.Fatalf("create workspace: %v", createErr)
	}

	svc, svcErr := collection.NewService(collection.Config{Store: s, Namespaces: s, Now: nil})
	if svcErr != nil {
		t.Fatalf("collection service: %v", svcErr)
	}

	payments := collection.Ref{Namespace: ns.Name, Name: collection.Name("payments")}
	paymentsCol, createErr := svc.Create(ctx, payments, membershipEntry(at, ns.Name, "collection:create"))
	if createErr != nil {
		t.Fatalf("create collection: %v", createErr)
	}

	unit := collection.UnitRef{Namespace: ns.Name, Tool: "opentofu", Name: "web"}
	move := collection.Move{Unit: unit, From: "", To: payments, ToID: paymentsCol.ID, EndsLock: false}
	if moveErr := svc.SetUnit(ctx, move, membershipEntry(at, ns.Name, "unit:move")); moveErr != nil {
		t.Fatalf("move into collection: %v", moveErr)
	}

	return s, ns, id
}

// membershipSoftDelete moves the workspace web to the deleted workspaces and
// returns the audit entry of the delete.
func membershipSoftDelete(t *testing.T, s *Store, ns namespace.Namespace) audit.Entry {
	t.Helper()

	e := membershipEntry(time.UnixMilli(1_700_000_100_000).UTC(), ns.Name, "workspace:delete")
	ref := workspace.Ref{Namespace: ns.Name, Name: workspace.Name("web")}
	d := inventory.Deletion{Entry: e, PurgeAfter: e.At.Add(time.Hour)}

	if err := workspacetest.ForceDelete(t.Context(), s, ref, ns.Fence(), d); err != nil {
		t.Fatalf("delete workspace: %v", err)
	}

	return e
}

// membershipRows returns the number of membership rows of the unit id.
func membershipRows(t *testing.T, s *Store, id workspace.ID) int {
	t.Helper()

	var n int

	err := s.pool.QueryRow(t.Context(), "SELECT COUNT(*) FROM collection_members WHERE unit_id = $1", string(id)).
		Scan(&n)
	if err != nil {
		t.Fatalf("count memberships: %v", err)
	}

	return n
}

// membershipEntry returns a valid audit entry of the action in namespace ns.
func membershipEntry(at time.Time, ns namespace.Name, action string) audit.Entry {
	return audit.Entry{
		At: at, Namespace: ns, Subject: "admin", IDPSubject: "", TokenID: "",
		Action: action, Object: string(ns) + "/web", Version: "", ValuePath: "", ValueCount: nil,
		SourceIP: "", UserAgent: "", Channel: audit.ChannelAPI, Kind: audit.KindChange,
		Outcome: audit.OutcomeSuccess, RequestID: "", PrevHash: "", Hash: "", Sequence: 0,
		Changes: nil, ObjectID: "",
		FenceVersion:  0,
		Reason:        "",
		PrincipalKind: "",
		JobID:         "",
		Origin:        nil,
	}
}

// membershipURL returns a URL for a migrated schema in a database of its own,
// cloned from the template database. It skips the test when the environment
// names no database.
func membershipURL(t *testing.T) string {
	t.Helper()

	base := os.Getenv(membershipURLEnv)
	if base == "" {
		t.Skipf("set %s to run the PostgreSQL membership tests", membershipURLEnv)
	}

	return pgtest.MigratedURL(t, base)
}

// TestWorkspaceReadIgnoresMembershipOfAnotherNamespace proves that a
// membership row of the namespace other does not make a workspace of acme read
// as in a collection. The schema allows the row state: the row names one
// namespace, and the stable ID of the unit belongs to another.
func TestWorkspaceReadIgnoresMembershipOfAnotherNamespace(t *testing.T) {
	t.Parallel()

	s, ns, id := membershipSetup(t)
	ctx := t.Context()
	at := time.UnixMilli(1_700_000_000_000).UTC()

	other := namespace.Namespace{
		ID:        namespace.NewID(),
		CreatedAt: at, Name: "other", PrimaryInstallation: "eu-west", FailoverVersion: 1,
		Overrides: namespace.Overrides{Forced: false, Unlocked: false},
	}
	if err := s.CreateNamespace(ctx, other); err != nil {
		t.Fatalf("create namespace: %v", err)
	}

	svc, err := collection.NewService(collection.Config{Store: s, Namespaces: s, Now: nil})
	if err != nil {
		t.Fatalf("collection service: %v", err)
	}

	ref := collection.Ref{Namespace: other.Name, Name: collection.Name("elsewhere")}
	if _, err = svc.Create(ctx, ref, membershipEntry(at, other.Name, "collection:create")); err != nil {
		t.Fatalf("create collection: %v", err)
	}

	read := func(step string, want bool) {
		t.Helper()

		byName, nameErr := s.GetWorkspace(ctx, workspace.Ref{Namespace: ns.Name, Name: workspace.Name("web")})
		if nameErr != nil || byName.InCollection != want {
			t.Fatalf("%s: by name = %v, %v, want InCollection %v", step, byName.InCollection, nameErr, want)
		}

		byID, idErr := s.GetWorkspaceByID(ctx, id)
		if idErr != nil || byID.InCollection != want {
			t.Fatalf("%s: by ID = %v, %v, want InCollection %v", step, byID.InCollection, idErr, want)
		}
	}

	read("member of its own namespace", true)

	move := "UPDATE collection_members SET namespace = 'other', " +
		"collection_key = (SELECT name_key FROM collections WHERE namespace = 'other') WHERE unit_id = $1"
	if _, err = s.pool.Exec(ctx, move, string(id)); err != nil {
		t.Fatalf("move membership: %v", err)
	}

	read("member row of another namespace", false)
	graphtest.CheckMissingCollection(t, s, ns, id)
}

// TestWorkspaceReadIgnoresDeletedMembership proves that a workspace with no
// membership row reads as in no collection, by name and by ID.
func TestWorkspaceReadIgnoresDeletedMembership(t *testing.T) {
	t.Parallel()

	s, ns, id := membershipSetup(t)
	ctx := t.Context()

	if _, err := s.pool.Exec(ctx, "DELETE FROM collection_members WHERE unit_id = $1", string(id)); err != nil {
		t.Fatalf("delete membership: %v", err)
	}

	byName, err := s.GetWorkspace(ctx, workspace.Ref{Namespace: ns.Name, Name: workspace.Name("web")})
	if err != nil || byName.InCollection {
		t.Fatalf("by name = %v, %v, want InCollection false", byName.InCollection, err)
	}

	byID, err := s.GetWorkspaceByID(ctx, id)
	if err != nil || byID.InCollection {
		t.Fatalf("by ID = %v, %v, want InCollection false", byID.InCollection, err)
	}
}

func TestGraphCollections(t *testing.T) {
	t.Parallel()
	s, ns, _ := membershipSetup(t)
	entry := membershipEntry(time.UnixMilli(1_700_000_100_000).UTC(), ns.Name, "workspace:delete")
	graphtest.RunCollections(t, s, ns, entry)
}

func TestGraphCollectionsInvalidStoredName(t *testing.T) {
	t.Parallel()
	s, ns, id := membershipSetup(t)
	units := []graph.Unit{{Namespace: ns.Name, Tool: "opentofu", ID: string(id)}}
	for _, name := range []string{"canary/malformed", "CanaryMismatch"} {
		_, err := s.pool.Exec(
			t.Context(),
			"UPDATE collections SET name = $1 WHERE name_key = 'payments'",
			name,
		)
		if err != nil {
			t.Fatal(err)
		}
		got, err := s.GraphCollections(t.Context(), units)
		if got != nil || !errors.Is(err, collection.ErrInvalidName) ||
			err.Error() != collection.ErrInvalidName.Error() {
			t.Fatalf("invalid collection = %v, %v", got, err)
		}
	}
}

// TestGraphCollectionsDeletedUnitOfAnotherNamespace proves that a deleted
// unit counts only in its own namespace. The membership and the collection
// are in acme, the unit has no inventory row in acme, and a deleted row with
// the same unit ID is in another namespace. The lookup in acme finds nothing.
// A deleted row in acme is the control: then the lookup finds the collection.
func TestGraphCollectionsDeletedUnitOfAnotherNamespace(t *testing.T) {
	t.Parallel()
	s, ns, id := membershipSetup(t)
	other := ns
	other.ID = namespace.NewID()
	other.Name = "other"
	if err := s.CreateNamespace(t.Context(), other); err != nil {
		t.Fatalf("create namespace: %v", err)
	}
	units := []graph.Unit{{Namespace: ns.Name, Tool: "opentofu", ID: string(id)}}
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := s.pool.Exec(t.Context(), query, args...); err != nil {
			t.Fatal(err)
		}
	}
	read := func(step string, want map[graph.Unit]collection.Name) {
		t.Helper()
		got, err := s.GraphCollections(t.Context(), units)
		if err != nil || !maps.Equal(got, want) {
			t.Fatalf("%s: collections = %v, %v, want %v", step, got, err, want)
		}
	}
	exec("DELETE FROM inventory WHERE unit_id = $1", string(id))
	read("no inventory row", map[graph.Unit]collection.Name{})
	insert := "INSERT INTO inventory_deleted (namespace, tool, unit_id, name, deleted_at_ms, purge_after_ms) " +
		"VALUES ($1, 'opentofu', $2, 'web', 1700000000000, 4102444800000)"
	exec(insert, "other", string(id))
	read("deleted row in another namespace", map[graph.Unit]collection.Name{})
	exec("DELETE FROM inventory_deleted WHERE unit_id = $1", string(id))
	exec(insert, string(ns.Name), string(id))
	read("deleted row in acme", map[graph.Unit]collection.Name{units[0]: "payments"})
}

// TestGraphCollectionsHostileRows writes rows that a restored backup can hold
// and checks that each one leaves the lookup of web unchanged: a second
// member unit, a live and a deleted unit of another tool, and a collection
// with the same key in another namespace.
func TestGraphCollectionsHostileRows(t *testing.T) {
	t.Parallel()
	s, ns, id := membershipSetup(t)
	web := graph.Unit{Namespace: ns.Name, Tool: "opentofu", ID: string(id)}
	asPulumi := graph.Unit{Namespace: ns.Name, Tool: "pulumi", ID: string(id)}
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := s.pool.Exec(t.Context(), query, args...); err != nil {
			t.Fatal(err)
		}
	}
	read := func(step string, units []graph.Unit, want map[graph.Unit]collection.Name) {
		t.Helper()
		got, err := s.GraphCollections(t.Context(), units)
		if err != nil || !maps.Equal(got, want) {
			t.Fatalf("%s: collections = %v, %v, want %v", step, got, err, want)
		}
	}
	webOnly := map[graph.Unit]collection.Name{web: "payments"}
	read("control", []graph.Unit{web}, webOnly)

	live := "INSERT INTO inventory (namespace, tool, name, unit_id, display_name, last_changed_ms) " +
		"VALUES ($1, $2, $3, $4, $3, 0)"
	exec(live, string(ns.Name), "opentofu", "api", "ws-api")
	exec("INSERT INTO collection_members (unit_id, namespace, collection_key, assigned_at_ms) "+
		"VALUES ($1, $2, 'payments', 0)", "ws-api", string(ns.Name))
	read("a second member unit", []graph.Unit{web}, webOnly)

	exec(live, string(ns.Name), "pulumi", "stack", "stk-stack")
	read("a live unit of another tool", []graph.Unit{asPulumi}, map[graph.Unit]collection.Name{})
	exec("DELETE FROM inventory WHERE unit_id = $1", "stk-stack")
	exec("INSERT INTO inventory_deleted (namespace, tool, unit_id, name, deleted_at_ms, purge_after_ms) "+
		"VALUES ($1, 'pulumi', 'stk-gone', 'gone', 0, 4102444800000)", string(ns.Name))
	read("a deleted unit of another tool", []graph.Unit{asPulumi}, map[graph.Unit]collection.Name{})

	other := ns
	other.ID = namespace.NewID()
	other.Name = "other"
	if err := s.CreateNamespace(t.Context(), other); err != nil {
		t.Fatalf("create namespace: %v", err)
	}
	exec("INSERT INTO collections (id, namespace, name_key, name, created_at_ms) " +
		"VALUES ('col-elsewhere', 'other', 'payments', 'payments', 0)")
	read("a collection with the same key in another namespace", []graph.Unit{web}, webOnly)
}
