package principaltest

import (
	"context"
	"slices"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
)

// NamespaceStore is what the suite of the principals of a namespace needs:
// the principal port, the namespaces whose fences the writes check, and the
// audit log that the writes append to.
type NamespaceStore interface {
	principal.Store
	namespace.Store
	audit.Store
}

// NamespaceFactory returns a fresh, empty store for one subtest.
type NamespaceFactory func(t *testing.T) NamespaceStore

// RunNamespace executes the conformance suite of principal.NamespaceRecordStore
// against stores produced by newStore.
func RunNamespace(t *testing.T, newStore NamespaceFactory) {
	t.Helper()

	cases := []struct {
		test func(t *testing.T, s NamespaceStore)
		name string
	}{
		{name: "housekeeping subjects are reserved", test: testNamespaceHousekeepingReserved},
		{name: "a principal of a namespace round trips", test: testNamespacePrincipalRoundTrip},
		{name: "a write audits in the namespace and checks its fence", test: testNamespacePrincipalFence},
		{name: "a name is unique in its namespace only", test: testNamespaceNameUnique},
		{name: "a name is free again after the delete, with another subject", test: testNamespaceNameReuse},
		{name: "a row with the subject or the name of another principal is refused", test: testNamespaceSubjectForged},
		{name: "a principal of the installation cannot have the prefix", test: testInstallationSubjectPrefix},
		{name: "the list of a namespace is in the order of the names", test: testNamespaceListByName},
		{name: "the writes of the installation do not act on it", test: testInstallationWritesRefuse},
		{name: "update and delete act in its own namespace only", test: testNamespacePrincipalUpdateDelete},
		{name: "a principal of a namespace cannot join a group", test: testNamespacePrincipalNoGroup},
		{name: "an installation only query leaves out the principals of a namespace", test: testInstallationOnlyQuery},
		{name: "the namespace of a principal is empty or names a namespace that exists", test: testNamespaceReference},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			s := newStore(t)
			for _, ns := range []namespace.Name{"acme", "beta"} {
				mustCreateNamespace(t, s, ns)
			}

			tc.test(t, s)
		})
	}
}

// mustCreateNamespace stores the namespace ns with the failover version 1.
func mustCreateNamespace(t *testing.T, s NamespaceStore, ns namespace.Name) {
	t.Helper()

	err := s.CreateNamespace(t.Context(), namespace.Namespace{
		ID:        namespace.NewID(),
		CreatedAt: time.Unix(0, 0), Name: ns, PrimaryInstallation: "",
		Overrides: namespace.Overrides{Forced: false, Unlocked: false}, FailoverVersion: 1,
	})
	if err != nil {
		t.Fatalf("create namespace %q: %v", ns, err)
	}
}

// fenceOf returns the fence of the namespace ns with the failover version 1.
func fenceOf(ns namespace.Name) namespace.Fence {
	return namespace.Fence{Namespace: ns, FailoverVersion: 1}
}

// nsEntry returns entry() in the audit log of the namespace ns.
func nsEntry(ns namespace.Name) audit.Entry {
	e := entry()
	e.Namespace = ns

	return e
}

// AsNamespaceService returns p with the subject and the name that the server
// gives to a service principal of a namespace: the name is the subject of p,
// and the subject is made from the ID. It returns p unchanged when p is not a
// service or has no namespace. It checks nothing, so a test can also build a
// row that a store must refuse.
func AsNamespaceService(p principal.Principal) principal.Principal {
	if p.Namespace == "" || p.Kind != principal.KindService {
		return p
	}

	name := p.Subject
	p.Subject = principal.NamespaceSubjectPrefix + p.ID

	return p.WithStoredName(name)
}

// nsPrincipal returns a service principal of the namespace ns with the name
// name.
func nsPrincipal(id, name string, ns namespace.Name) principal.Principal {
	p := newPrincipal(id, name, principal.KindService)
	p.Namespace = ns

	return AsNamespaceService(p)
}

// mustCreateNamespacePrincipal stores p in its namespace.
func mustCreateNamespacePrincipal(t *testing.T, s NamespaceStore, p principal.Principal) {
	t.Helper()

	if err := s.CreateNamespacePrincipal(t.Context(), p, fenceOf(p.Namespace), nsEntry(p.Namespace)); err != nil {
		t.Fatalf("create principal %q in %q: %v", p.Subject, p.Namespace, err)
	}
}

// testNamespaceReference checks that a principal of the installation reads
// back with an empty namespace, and that a write for a namespace that has no
// row stores nothing.
func testNamespaceReference(t *testing.T, s NamespaceStore) {
	t.Helper()

	ctx := t.Context()

	person := newPrincipal("prn-1", "alice", principal.KindPerson)
	mustCreatePrincipal(t, s, person)

	got, err := s.GetPrincipal(ctx, "prn-1")
	if err != nil || got.Namespace != "" {
		t.Fatalf("principal of the installation = %+v, %v; want an empty namespace", got, err)
	}

	ghost := nsPrincipal("prn-2", "ci-ghost", "ghost")
	if err = s.CreateNamespacePrincipal(ctx, ghost, fenceOf("ghost"), nsEntry("ghost")); err == nil {
		t.Fatal("create in a namespace that has no row: err = nil, want a refusal")
	}

	if _, err = s.GetPrincipal(ctx, "prn-2"); err == nil {
		t.Fatal("a refused write stored the principal of a namespace that has no row")
	}
}

// testInstallationOnlyQuery checks that Query.InstallationOnly keeps the
// principals of a namespace out of the rows and out of the total.
func testInstallationOnlyQuery(t *testing.T, s NamespaceStore) {
	t.Helper()

	mustCreateNamespacePrincipal(t, s, nsPrincipal("prn-1", "ci-deploy", "acme"))
	mustCreatePrincipal(t, s, newPrincipal("prn-2", "alice", principal.KindPerson))

	cases := []struct {
		name string
		only bool
		want []string
	}{
		{name: "installation only", only: true, want: withSeededSubjects("alice")},
		{
			name: "every principal",
			only: false,
			want: withSeededSubjects("alice", principal.NamespaceSubjectPrefix+"prn-1"),
		},
	}

	for _, tc := range cases {
		q := all()
		q.InstallationOnly = tc.only

		rows, total, err := s.ListPrincipals(t.Context(), q, "", "")
		if err != nil {
			t.Fatalf("%s: list: %v", tc.name, err)
		}

		if total != int64(len(tc.want)) {
			t.Fatalf("%s: total = %d, want %d", tc.name, total, len(tc.want))
		}

		equalStrings(t, tc.name, subjects(rows), tc.want)
	}
}

// withSeededSubjects returns the subjects of the principals that the baseline
// seeds and the subjects extra, in subject order. The seeded principals belong
// to the installation, so each list of the installation holds them.
func withSeededSubjects(extra ...string) []string {
	out := append(housekeepingSubjects(), extra...)
	slices.Sort(out)

	return out
}

func testNamespacePrincipalRoundTrip(t *testing.T, s NamespaceStore) {
	t.Helper()

	ctx := t.Context()
	p := nsPrincipal("prn-1", "ci-deploy", "acme")
	mustCreateNamespacePrincipal(t, s, p)
	mustCreatePrincipal(t, s, newPrincipal("prn-2", "alice", principal.KindPerson))

	for _, read := range []func() (principal.Principal, error){
		func() (principal.Principal, error) { return s.GetPrincipal(ctx, "prn-1") },
		func() (principal.Principal, error) { return s.GetPrincipalBySubject(ctx, p.Subject) },
	} {
		got, err := read()
		if err != nil || got != p {
			t.Fatalf("read principal = %+v, %v; want %+v", got, err, p)
		}
	}

	checkNamespaceLists(t, s, p)
}

// checkNamespaceLists checks that p, a principal of acme, is in the list of
// acme and of the installation, and not in the list of beta.
func checkNamespaceLists(t *testing.T, s NamespaceStore, p principal.Principal) {
	t.Helper()

	ctx := t.Context()

	rows, total, err := s.ListNamespacePrincipals(ctx, "acme", all())
	if err != nil || total != 1 || len(rows) != 1 || rows[0] != p {
		t.Fatalf("principals of acme = %+v, %d, %v; want only %q", rows, total, err, p.ID)
	}

	rows, total, err = s.ListNamespacePrincipals(ctx, "beta", all())
	if err != nil || total != 0 || len(rows) != 0 {
		t.Fatalf("principals of beta = %+v, %d, %v; want none", rows, total, err)
	}

	rows, total, err = s.ListPrincipals(ctx, all(), "", "")
	if err != nil || total != 2+seededPrincipals() || !slices.Contains(rows, p) {
		t.Fatalf("principals of the installation = %+v, %d, %v; want both, with the namespace", rows, total, err)
	}
}

func testNamespacePrincipalFence(t *testing.T, s NamespaceStore) {
	t.Helper()

	ctx := t.Context()
	p := nsPrincipal("prn-1", "ci-deploy", "acme")

	// A new store holds the install entries in @server. Count them first, so
	// that the check after the writes compares the chain before and after.
	before, err := s.List(ctx, audit.ServerScope, audit.Page{Size: audit.MaxPageSize, Before: 0})
	if err != nil {
		t.Fatalf("audit of the installation before the writes: %v", err)
	}

	stale := namespace.Fence{Namespace: "acme", FailoverVersion: 2}
	wantErr(t, "create with a stale fence", s.CreateNamespacePrincipal(ctx, p, stale, nsEntry("acme")),
		namespace.ErrFenced)
	wantErr(t, "create with the fence of another namespace",
		s.CreateNamespacePrincipal(ctx, p, fenceOf("beta"), nsEntry("beta")), principal.ErrInvalid)
	wantErr(t, "create with an entry of another namespace",
		s.CreateNamespacePrincipal(ctx, p, fenceOf("acme"), nsEntry("beta")), audit.ErrInvalidEntry)

	if _, getErr := s.GetPrincipal(ctx, "prn-1"); getErr == nil {
		t.Fatal("a refused write stored the principal")
	}

	mustCreateNamespacePrincipal(t, s, p)

	listing, err := s.List(ctx, "acme", audit.Page{Size: audit.MaxPageSize, Before: 0})
	if err != nil || len(listing.Entries) != 1 || listing.Entries[0].Object != entry().Object {
		t.Fatalf("audit of acme = %+v, %v; want the entry of the create", listing.Entries, err)
	}

	server, err := s.List(ctx, audit.ServerScope, audit.Page{Size: audit.MaxPageSize, Before: 0})
	if err != nil || len(server.Entries) != len(before.Entries) {
		t.Fatalf("audit of the installation = %d entries, %v; want the %d entries from before the writes",
			len(server.Entries), err, len(before.Entries))
	}
}

// testNamespaceNameUnique checks that the installation and each namespace can
// use one name, and that one namespace cannot use it two times.
func testNamespaceNameUnique(t *testing.T, s NamespaceStore) {
	t.Helper()

	mustCreatePrincipal(t, s, newPrincipal("prn-1", "ci-deploy", principal.KindService))
	mustCreateNamespacePrincipal(t, s, nsPrincipal("prn-2", "ci-deploy", "acme"))
	mustCreateNamespacePrincipal(t, s, nsPrincipal("prn-3", "ci-deploy", "beta"))

	err := s.CreateNamespacePrincipal(t.Context(), nsPrincipal("prn-4", "ci-deploy", "acme"), fenceOf("acme"),
		nsEntry("acme"))
	wantErr(t, "a name two times in one namespace", err, principal.ErrAlreadyExists)

	for id, ns := range map[string]namespace.Name{"prn-1": "", "prn-2": "acme", "prn-3": "beta"} {
		if got, getErr := s.GetPrincipal(t.Context(), id); getErr != nil || got.Namespace != ns {
			t.Errorf("principal %s = %+v, %v; want the namespace %q", id, got, getErr, ns)
		}
	}
}

// testNamespaceNameReuse checks that a principal that is made again gets a new
// subject, and that the subject of the deleted one names no principal.
func testNamespaceNameReuse(t *testing.T, s NamespaceStore) {
	t.Helper()

	ctx := t.Context()
	old := nsPrincipal("prn-1", "ci-deploy", "acme")
	mustCreateNamespacePrincipal(t, s, old)

	if err := s.DeleteNamespacePrincipal(ctx, old.ID, fenceOf("acme"), nsEntry("acme")); err != nil {
		t.Fatalf("delete: %v", err)
	}

	again := nsPrincipal("prn-2", "ci-deploy", "acme")
	mustCreateNamespacePrincipal(t, s, again)

	if again.Subject == old.Subject {
		t.Fatalf("both principals have the subject %q", old.Subject)
	}

	_, err := s.GetPrincipalBySubject(ctx, old.Subject)
	wantErr(t, "the subject of the deleted principal", err, principal.ErrNotFound)
}

// testNamespaceSubjectForged sends rows to the store as if the service
// checked nothing.
func testNamespaceSubjectForged(t *testing.T, s NamespaceStore) {
	t.Helper()

	good := nsPrincipal("prn-1", "ci-deploy", "acme")

	cases := []struct {
		want    error
		name    string
		subject string
		label   string
	}{
		{
			name:    "the subject of another ID",
			subject: "namespace-principal:prn-2",
			label:   "ci",
			want:    principal.ErrReservedSubject,
		},
		{name: "a chosen subject", subject: "alice", label: "ci", want: principal.ErrReservedSubject},
		{
			name:    "another letter case",
			subject: "Namespace-Principal:prn-1",
			label:   "ci",
			want:    principal.ErrReservedSubject,
		},
		{name: "no name", subject: good.Subject, label: "", want: principal.ErrInvalid},
		{name: "a name with a colon", subject: good.Subject, label: "local:alice", want: principal.ErrInvalid},
		{name: "a name with a slash", subject: good.Subject, label: "beta/ci", want: principal.ErrInvalid},
		{name: "a name with a line break", subject: good.Subject, label: "ci\n", want: principal.ErrInvalid},
	}

	for _, tc := range cases {
		p := good.WithStoredName(tc.label)
		p.Subject = tc.subject

		err := s.CreateNamespacePrincipal(t.Context(), p, fenceOf("acme"), nsEntry("acme"))
		wantErr(t, tc.name, err, tc.want)
	}

	rows, total, err := s.ListNamespacePrincipals(t.Context(), "acme", all())
	if err != nil || total != 0 {
		t.Fatalf("principals after refused writes = %+v, %d, %v; want none", rows, total, err)
	}
}

// testInstallationSubjectPrefix checks that no principal of the installation
// takes a subject with the prefix, in any letter case.
func testInstallationSubjectPrefix(t *testing.T, s NamespaceStore) {
	t.Helper()

	for _, subject := range []string{
		"namespace-principal:", "namespace-principal:prn-1", "NAMESPACE-PRINCIPAL:prn-1", "Namespace-principal:x",
	} {
		for _, kind := range []principal.Kind{principal.KindPerson, principal.KindService} {
			err := s.CreatePrincipal(t.Context(), newPrincipal("prn-1", subject, kind), entry())
			wantErr(t, string(kind)+" with the subject "+subject, err, principal.ErrReservedSubject)
		}
	}
}

// testNamespaceListByName checks the order, the cursor and the prefix of the
// list of a namespace. The IDs have the opposite order of the names.
func testNamespaceListByName(t *testing.T, s NamespaceStore) {
	t.Helper()

	for i, name := range []string{"ci-deploy", "ci-plan", "drift"} {
		mustCreateNamespacePrincipal(t, s, nsPrincipal("prn-"+string(rune('9'-i)), name, "acme"))
	}

	mustCreateNamespacePrincipal(t, s, nsPrincipal("prn-5", "ci-other", "beta"))

	page := func(after, low, high string, limit int) principal.Query {
		return principal.Query{After: after, Low: low, High: high, Limit: limit, InstallationOnly: false}
	}

	cases := []struct {
		name  string
		want  []string
		q     principal.Query
		total int64
	}{
		{name: "first page", q: page("", "", "", 2), want: []string{"ci-deploy", "ci-plan"}, total: 3},
		{name: "second page", q: page("ci-plan", "", "", 2), want: []string{"drift"}, total: 3},
		{name: "prefix", q: page("", "ci-", "ci.", 10), want: []string{"ci-deploy", "ci-plan"}, total: 2},
	}

	for _, tc := range cases {
		rows, total, err := s.ListNamespacePrincipals(t.Context(), "acme", tc.q)
		if err != nil || total != tc.total {
			t.Fatalf("%s: total = %d, %v; want %d", tc.name, total, err, tc.total)
		}

		names := make([]string, 0, len(rows))
		for i := range rows {
			names = append(names, rows[i].Name())
		}

		equalStrings(t, tc.name, names, tc.want)
	}
}

func testInstallationWritesRefuse(t *testing.T, s NamespaceStore) {
	t.Helper()

	ctx := t.Context()
	p := nsPrincipal("prn-1", "ci-deploy", "acme")

	wantErr(t, "create through the installation", s.CreatePrincipal(ctx, p, entry()), principal.ErrInvalid)

	mustCreateNamespacePrincipal(t, s, p)

	p.DisplayName = "Renamed"
	wantErr(t, "update through the installation", s.UpdatePrincipal(ctx, p, entry()), principal.ErrNotFound)
	wantErr(t, "delete through the installation", s.DeletePrincipal(ctx, "prn-1", entry()), principal.ErrNotFound)

	if got, err := s.GetPrincipal(ctx, "prn-1"); err != nil || got.DisplayName != "Name of ci-deploy" {
		t.Fatalf("principal after refused writes = %+v, %v; want it unchanged", got, err)
	}
}

func testNamespacePrincipalUpdateDelete(t *testing.T, s NamespaceStore) {
	t.Helper()

	ctx := t.Context()
	p := nsPrincipal("prn-1", "ci-deploy", "acme")
	mustCreateNamespacePrincipal(t, s, p)

	other := p
	other.Namespace = "beta"
	other.DisplayName = "Moved"

	wantErr(t, "update in another namespace",
		s.UpdateNamespacePrincipal(ctx, other, fenceOf("beta"), nsEntry("beta")), principal.ErrNotFound)
	wantErr(t, "delete in another namespace",
		s.DeleteNamespacePrincipal(ctx, "prn-1", fenceOf("beta"), nsEntry("beta")), principal.ErrNotFound)

	p.DisplayName = "Deploy bot"
	p.UpdatedAt = at(5)

	if err := s.UpdateNamespacePrincipal(ctx, p, fenceOf("acme"), nsEntry("acme")); err != nil {
		t.Fatalf("update: %v", err)
	}

	if got, err := s.GetPrincipal(ctx, "prn-1"); err != nil || got != p {
		t.Fatalf("principal after update = %+v, %v; want %+v", got, err, p)
	}

	if err := s.DeleteNamespacePrincipal(ctx, "prn-1", fenceOf("acme"), nsEntry("acme")); err != nil {
		t.Fatalf("delete: %v", err)
	}

	wantErr(t, "read after delete", func() error { _, err := s.GetPrincipal(ctx, "prn-1"); return err }(),
		principal.ErrNotFound)
}

func testNamespacePrincipalNoGroup(t *testing.T, s NamespaceStore) {
	t.Helper()

	mustCreateNamespacePrincipal(t, s, nsPrincipal("prn-1", "ci-deploy", "acme"))
	mustCreateGroup(t, s, newGroup("grp-1", "ops"))

	m := principal.Membership{
		AddedAt: at(1), SuspendedAt: time.Time{}, GroupID: "grp-1", PrincipalID: "prn-1",
		Source: principal.MembershipSourceLocal, SourceID: "", State: principal.MembershipStateActive, Pinned: false,
	}
	allowCheck := principal.MemberCheck(func(_ context.Context, _ principal.GroupReads) error { return nil })
	wantErr(
		t,
		"membership of a principal of a namespace",
		s.AddMember(t.Context(), m, entry(), allowCheck, nil),
		principal.ErrInvalid,
	)
}

func testNamespaceHousekeepingReserved(t *testing.T, s NamespaceStore) {
	t.Helper()

	for _, subject := range []string{"housekeeping:", "housekeeping:x", "HOUSEKEEPING:token-sweep"} {
		p := nsPrincipal("prn-forged", "ci", "acme")
		p.Subject = subject
		err := s.CreateNamespacePrincipal(t.Context(), p, fenceOf(p.Namespace), nsEntry(p.Namespace))
		wantErr(t, "reserved namespace create", err, principal.ErrReservedSubject)
	}
}
