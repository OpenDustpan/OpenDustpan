package postgres

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"

	"opendustpan.org/opendustpan/internal/store/postgres/internal/db"
	"opendustpan.org/opendustpan/pkg/principal"
)

// principalNamespaceFixture sends raw SQL to the database of an isolated
// store.
type principalNamespaceFixture struct {
	st *Store
}

func (f principalNamespaceFixture) queries() *db.Queries { return db.New(f.st.pool) }

func (f principalNamespaceFixture) exec(t *testing.T, query string, args ...any) error {
	t.Helper()

	_, err := f.st.pool.Exec(t.Context(), query, args...)
	if err != nil {
		return fmt.Errorf("exec: %w", err)
	}

	return nil
}

func (f principalNamespaceFixture) mustExec(t *testing.T, query string, args ...any) {
	t.Helper()

	if err := f.exec(t, query, args...); err != nil {
		t.Fatalf("exec %q: %v", query, err)
	}
}

func (f principalNamespaceFixture) wantForeignKey(t *testing.T, what, query string, args ...any) {
	t.Helper()

	if err := f.exec(t, query, args...); err == nil || !strings.Contains(err.Error(), "principals_namespace_id_fkey") {
		t.Errorf("%s: err = %v, want a refusal by the foreign key", what, err)
	}
}

func (f principalNamespaceFixture) namespaceOf(t *testing.T, id string) string {
	t.Helper()

	got, err := f.queries().GetPrincipalNamespace(t.Context(), id)
	if err != nil {
		t.Fatalf("namespace of principal %s: %v", id, err)
	}

	return got
}

const (
	pnNamespaceInsert = "INSERT INTO namespaces (name, primary_installation, failover_version, created_at_ms, id)" +
		" VALUES ($1, 'eu-west', 1, 0, $2)"
	pnPrincipalInsert = "INSERT INTO principals" +
		" (id, subject, display_name, kind, source, created_at_ms, updated_at_ms, namespace_id)" +
		" VALUES ($1, $2, 'Check', 'person', 'local', 1000, 1000, $3)"
	pnNamedInsert = "INSERT INTO principals (id, subject, kind, source, created_at_ms, updated_at_ms, namespace_id, name)" +
		" VALUES ($1, $2, $3, 'local', 1000, 1000, $4, $5)"
	pnPrincipalUpdate   = "UPDATE principals SET namespace_id = $1 WHERE id = 'prn-ns-install'"
	pnNamespaceDelete   = "DELETE FROM namespaces WHERE id = $1"
	pnNamespaceChangeID = "UPDATE namespaces SET id = $1 WHERE id = $2"
	pnNamespaceRename   = "UPDATE namespaces SET name = $1 WHERE id = $2"
)

// TestPrincipalNamespaceRefusesMissingNamespace sends a hostile namespace
// reference straight to the database, as a restored backup or a write that
// skipped the store would. The column principals.namespace_id holds NULL for
// the installation or the stable ID of a namespace that exists. A name is not
// a reference: the name of a namespace that exists is refused too. It fails
// when the foreign key is removed from the baseline. Defense in depth: the
// fence check of the service and the check of a kept principal in a restore
// refuse the same rows; this test does not rely on them.
func TestPrincipalNamespaceRefusesMissingNamespace(t *testing.T) {
	t.Parallel()

	f := principalNamespaceFixture{st: agentChecksIsolated(t)}
	f.mustExec(t, pnNamespaceInsert, "pnfk-acme", "ns-pnfk-acme")

	// The empty string is not a namespace: only NULL means the installation.
	// The name of the namespace is a label, not its ID.
	for _, value := range []string{"", "no-such-namespace", " ", "pnfk-acme", "NS-PNFK-ACME", "ns-pnfk-acme "} {
		f.wantForeignKey(t, "insert with namespace ID "+value, pnPrincipalInsert, "prn-ns-bad", "ns-bad", value)
	}

	f.mustExec(t, pnPrincipalInsert, "prn-ns-install", "ns-install", nil)
	f.mustExec(t, pnPrincipalInsert, "prn-ns-acme", "ns-acme", "ns-pnfk-acme")

	for _, value := range []string{"", "no-such-namespace", "pnfk-acme"} {
		f.wantForeignKey(t, "update to namespace ID "+value, pnPrincipalUpdate, value)
	}
}

// TestPrincipalNamespaceRestrictsDelete shows that the database refuses the
// delete of a namespace that holds a principal, and the change of its ID, so
// a principal never points to a missing namespace and a later namespace of
// the same name never inherits it. A rename keeps the reference. It fails
// when the foreign key is removed or given a cascade.
func TestPrincipalNamespaceRestrictsDelete(t *testing.T) {
	t.Parallel()

	f := principalNamespaceFixture{st: agentChecksIsolated(t)}
	f.mustExec(t, pnNamespaceInsert, "pnrd-acme", "ns-pnrd-acme")
	f.mustExec(t, pnPrincipalInsert, "prn-pnrd-acme", "pnrd-acme", "ns-pnrd-acme")

	f.wantForeignKey(t, "delete of a namespace that holds a principal", pnNamespaceDelete, "ns-pnrd-acme")
	f.wantForeignKey(
		t,
		"change of the ID of a namespace that holds a principal",
		pnNamespaceChangeID,
		"ns-pnrd-other",
		"ns-pnrd-acme",
	)

	f.mustExec(t, pnNamespaceRename, "pnrd-renamed", "ns-pnrd-acme")

	if got := f.namespaceOf(t, "prn-pnrd-acme"); got != "pnrd-renamed" {
		t.Fatalf("namespace of the principal after the rename = %q, want pnrd-renamed", got)
	}
}

// TestPrincipalQueriesKeepTheScope sends hostile namespace names straight to
// the queries that write a principal of one scope. The queries turn a name
// into the stable ID of its namespace. A name with no namespace becomes the
// empty ID, which no row holds, so it never matches a principal of the
// installation, and a principal of one namespace never matches the name of
// another. It fails when the empty ID becomes NULL, or when a query compares
// the name. Defense in depth: the service checks the fence of the namespace
// first; this test does not rely on it.
func TestPrincipalQueriesKeepTheScope(t *testing.T) {
	t.Parallel()

	f := principalNamespaceFixture{st: agentChecksIsolated(t)}
	q := f.queries()

	f.mustExec(t, pnNamespaceInsert, "pnks-acme", "ns-pnks-acme")
	f.mustExec(t, pnNamespaceInsert, "pnks-beta", "ns-pnks-beta")
	mustCreateScopedPrincipal(t, q, "prn-pnks-install", "")
	mustCreateScopedPrincipal(t, q, "prn-pnks-acme", "pnks-acme")

	if _, err := q.CreatePrincipal(t.Context(), scopedPrincipal("prn-pnks-ghost", "pnks-ghost")); err == nil {
		t.Error("create in a namespace that does not exist: err = nil, want a refusal")
	}

	cases := []struct{ id, ns string }{
		{"prn-pnks-install", "pnks-ghost"},
		{"prn-pnks-install", "pnks-acme"},
		{"prn-pnks-acme", ""},
		{"prn-pnks-acme", "pnks-beta"},
		{"prn-pnks-acme", "pnks-ghost"},
		{"prn-pnks-acme", "ns-pnks-acme"},
	}

	for _, tc := range cases {
		wantNoScopedWrite(t, q, tc.id, tc.ns)
	}

	for _, ns := range []string{"pnks-ghost", "pnks-beta", "ns-pnks-acme"} {
		if n := countInNamespace(t, q, ns); n != 0 {
			t.Errorf("count of namespace %q = %d, want 0", ns, n)
		}
	}

	n, err := q.UpdatePrincipal(t.Context(), db.UpdatePrincipalParams{
		DisplayName: "changed", UpdatedAtMs: 2000, ID: "prn-pnks-acme", Namespace: "pnks-acme",
	})
	if err != nil || n != 1 {
		t.Fatalf("update through its own namespace = %d, %v; want 1 row", n, err)
	}
}

// scopedPrincipal returns the parameters of a service principal of ns, or of
// the installation when ns is empty.
func scopedPrincipal(id, ns string) db.CreatePrincipalParams {
	subject, name := principal.NamespaceSubjectPrefix+id, id
	if ns == "" {
		subject, name = id, ""
	}

	return db.CreatePrincipalParams{
		ID: id, Subject: subject, DisplayName: "", Kind: "service", Source: "local",
		CreatedAtMs: 1000, UpdatedAtMs: 1000, Namespace: ns, BreakGlass: false, Name: name,
	}
}

// mustCreateScopedPrincipal writes a service principal of ns and checks that
// it reads back with ns.
func mustCreateScopedPrincipal(t *testing.T, q *db.Queries, id, ns string) {
	t.Helper()

	if _, err := q.CreatePrincipal(t.Context(), scopedPrincipal(id, ns)); err != nil {
		t.Fatalf("create principal %s of %q: %v", id, ns, err)
	}

	got, err := q.GetPrincipalNamespace(t.Context(), id)
	if err != nil || got != ns {
		t.Fatalf("namespace of principal %s = %q, %v; want %q", id, got, err, ns)
	}
}

// wantNoScopedWrite checks that the update and the delete of principal id
// through the namespace ns change no row.
func wantNoScopedWrite(t *testing.T, q *db.Queries, id, ns string) {
	t.Helper()

	n, err := q.UpdatePrincipal(t.Context(), db.UpdatePrincipalParams{
		DisplayName: "changed", UpdatedAtMs: 2000, ID: id, Namespace: ns,
	})
	if err != nil || n != 0 {
		t.Errorf("update %s through namespace %q = %d, %v; want 0 rows", id, ns, n, err)
	}

	n, err = q.DeletePrincipal(
		t.Context(),
		db.DeletePrincipalParams{DeletedAtMs: pgtype.Int8{Int64: 2000, Valid: true}, ID: id, Namespace: ns},
	)
	if err != nil || n != 0 {
		t.Errorf("delete %s through namespace %q = %d, %v; want 0 rows", id, ns, n, err)
	}
}

// countInNamespace counts the current principals of the namespace ns.
func countInNamespace(t *testing.T, q *db.Queries, ns string) int64 {
	t.Helper()

	n, err := q.CountNamespacePrincipals(t.Context(), db.CountNamespacePrincipalsParams{
		Low: "", High: "", Namespace: ns,
	})
	if err != nil {
		t.Fatalf("count of namespace %q: %v", ns, err)
	}

	return n
}

// TestWorkingBreakGlassCountOfAMissingNamespaceIsZero sends the name of a
// namespace that does not exist straight to the count of the working
// break-glass accounts. The count turns the name into the empty ID, which no
// row holds. The account of the installation below has an administration
// grant that names the missing namespace, written with SQL, so only the
// namespace filter of the principal keeps it out. It fails when a missing
// name turns into NULL, the ID of the installation. Defense in depth: the
// grant filter and the namespace service refuse the same case; this test
// does not rely on them.
func TestWorkingBreakGlassCountOfAMissingNamespaceIsZero(t *testing.T) {
	t.Parallel()

	f := principalNamespaceFixture{st: agentChecksIsolated(t)}

	f.mustExec(t, "INSERT INTO principals (id, subject, display_name, kind, source, created_at_ms, updated_at_ms,"+
		" namespace_id, break_glass) VALUES ('prn-bgm-install', 'bgm-install', '', 'person', 'local', 1000, 1000, NULL, true)")
	f.mustExec(t, "INSERT INTO passkeys (id, principal_id, name, credential_id, public_key, aaguid, created_at_ms)"+
		" VALUES ('pky-bgm-install', 'prn-bgm-install', 'key', '\\x03', '\\x04', '\\x00000000000000000000000000000000', 1000)")
	f.mustExec(t, "INSERT INTO grants (id, subject, subject_kind, subject_id, role, object, target, object_kind,"+
		" namespace, created_at_ms) VALUES ('grt-bgm-ghost', 'prn-bgm-install', 'principal', 'prn-bgm-install',"+
		" 'admin', 'namespace:bgm-ghost', '', 'namespace', 'bgm-ghost', 1000)")

	got, err := f.queries().CountWorkingBreakGlassPrincipals(t.Context(), db.CountWorkingBreakGlassPrincipalsParams{
		Namespace: "bgm-ghost", AtMs: 2000, ObjectKind: "namespace",
	})
	if err != nil || got != 0 {
		t.Fatalf("working count of the missing namespace = %d, %v; want 0", got, err)
	}
}

// TestPrincipalNameConstraint sends rows straight to the database, as a
// restored backup or a write that skipped the store would. It fails when the
// constraint principals_name or the index principals_namespace_name is removed
// from the baseline. Defense in depth: the service and the insert of the store
// refuse the same rows; this test does not rely on them.
func TestPrincipalNameConstraint(t *testing.T) {
	t.Parallel()

	f := principalNamespaceFixture{st: agentChecksIsolated(t)}
	f.mustExec(t, pnNamespaceInsert, "pnnc-acme", "ns-pnnc-acme")
	f.mustExec(t, pnNamespaceInsert, "pnnc-beta", "ns-pnnc-beta")

	const (
		acme = "ns-pnnc-acme"
		good = "namespace-principal:prn-pnnc-1"
	)

	cases := []struct {
		ns, label               any
		name, kind, id, subject string
	}{
		{
			name:    "the subject of another ID",
			kind:    "service",
			id:      "prn-pnnc-1",
			subject: "namespace-principal:prn-2",
			ns:      acme,
			label:   "ci",
		},
		{name: "a chosen subject", kind: "service", id: "prn-pnnc-1", subject: "pnnc-alice", ns: acme, label: "ci"},
		{name: "no name", kind: "service", id: "prn-pnnc-1", subject: good, ns: acme, label: nil},
		{name: "an empty name", kind: "service", id: "prn-pnnc-1", subject: good, ns: acme, label: ""},
		{name: "a person with a name", kind: "person", id: "prn-pnnc-1", subject: "pnnc-alice", ns: acme, label: "ci"},
		{name: "a person with the prefix", kind: "person", id: "prn-pnnc-1", subject: good, ns: acme, label: nil},
		{
			name:    "the installation with the prefix",
			kind:    "service",
			id:      "prn-pnnc-1",
			subject: good,
			ns:      nil,
			label:   nil,
		},
		{
			name:    "the prefix in another case",
			kind:    "person",
			id:      "prn-pnnc-1",
			subject: "Namespace-Principal:x",
			ns:      nil,
			label:   nil,
		},
	}

	for _, label := range []string{
		"admin\n\u202eevil:/x", "-ci", "ci deploy", "ci\n", "c\u0456", strings.Repeat("a", 129), "ci:x",
	} {
		err := f.exec(t, pnNamedInsert, "prn-pnnc-1", good, "service", acme, label)
		if err == nil || !strings.Contains(err.Error(), "principals_name") {
			t.Errorf("name %q: err = %v, want a refusal by the constraint", label, err)
		}
	}

	for _, tc := range cases {
		err := f.exec(t, pnNamedInsert, tc.id, tc.subject, tc.kind, tc.ns, tc.label)
		if err == nil || !strings.Contains(err.Error(), "principals_name") {
			t.Errorf("%s: err = %v, want a refusal by the constraint", tc.name, err)
		}
	}

	f.mustExec(t, pnNamedInsert, "prn-pnnc-1", good, "service", acme, "ci")
	f.mustExec(t, pnNamedInsert, "prn-pnnc-2", "namespace-principal:prn-pnnc-2", "service", "ns-pnnc-beta", "ci")

	for _, row := range [][]any{
		{"prn-pnnc-3", "namespace-principal:prn-pnnc-3", "service", acme, "ci"},
		{"prn-pnnc-4", "ci", "person", acme, nil},
	} {
		if err := f.exec(t, pnNamedInsert, row...); err == nil {
			t.Errorf("a second principal with the key ci in one namespace: %v is stored, want a refusal", row)
		}
	}
}

// TestTwoPrincipalsOfOneSubjectAreRefused removes the unique index on the
// subject and stores two principals with one subject. Each read of a caller
// must fail, and must not answer with one of the two.
func TestTwoPrincipalsOfOneSubjectAreRefused(t *testing.T) {
	t.Parallel()

	f := principalNamespaceFixture{st: agentChecksIsolated(t)}
	f.mustExec(t, "DROP INDEX principals_subject")
	f.mustExec(t, pnNamedInsert, "prn-pntw-1", "pntw-alice", "person", nil, nil)
	f.mustExec(t, pnNamedInsert, "prn-pntw-2", "pntw-alice", "person", nil, nil)

	const admin = `INSERT INTO temp_admins (principal_id, subject, expires_at_ms, created_at_ms, created_by, reason)
VALUES ($1, $2, $3, $4, $5, $6)`

	f.mustExec(t, admin, "prn-pntw-1", "pntw-alice", 2, 1, "host", "r")
	f.mustExec(t, admin, "prn-pntw-2", "pntw-alice", 2, 1, "host", "r")

	ctx := t.Context()
	reads := grantReads{q: f.queries()}

	for name, read := range map[string]func() error{
		"principal by subject": func() error { _, err := f.st.GetPrincipalBySubject(ctx, "pntw-alice"); return err },
		"subjects of a caller": func() error { _, err := f.st.SubjectsOf(ctx, "pntw-alice"); return err },
		"temporary admin":      func() error { _, err := f.st.GetTempAdminBySubject(ctx, "pntw-alice"); return err },
		"principal in a write": func() error { _, err := reads.GetPrincipalBySubject(ctx, "pntw-alice"); return err },
		"subjects in a write":  func() error { _, err := reads.SubjectsOf(ctx, "pntw-alice"); return err },
		"grant target":         func() error { _, err := reads.GrantTargetSubjects(ctx, "pntw-alice"); return err },
	} {
		if err := read(); !errors.Is(err, principal.ErrAmbiguousSubject) {
			t.Errorf("%s = %v, want ErrAmbiguousSubject", name, err)
		}
	}
}
