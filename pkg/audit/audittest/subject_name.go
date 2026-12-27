package audittest

import (
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/principal/principaltest"
)

// testSubjectName proves that the store takes the short name and the namespace
// of the subject from the principal row in the append. A caller cannot choose
// them, and an entry keeps them after the principal is deleted. It skips a
// store that keeps no principals.
func testSubjectName(t *testing.T, ts TestStore) {
	t.Helper()

	principals, ok := ts.Store.(principal.Store)
	if !ok {
		t.Skip("the store keeps no principals")
	}

	ns := newNamespace(t, ts.Store)

	first := namedService("prn-first", ns.Name)
	createService(t, principals, ns.Fence(), first)
	checkSubjectName(t, ts.Store, ns.Fence(), first.Subject, "ci-deploy")

	e := newEntry(ns.Name, "admin", "req-delete", now())
	if err := principals.DeleteNamespacePrincipal(t.Context(), first.ID, ns.Fence(), e); err != nil {
		t.Fatalf("delete principal: %v", err)
	}

	again := namedService("prn-again", ns.Name)
	createService(t, principals, ns.Fence(), again)

	checkSubjectName(t, ts.Store, ns.Fence(), again.Subject, "ci-deploy")
	checkSubjectName(t, ts.Store, ns.Fence(), first.Subject, "ci-deploy")

	// No row holds these subjects as a service principal of a namespace.
	for _, subject := range []string{
		"admin",
		"ci-deploy",
		first.ID,
		principal.NamespaceSubjectPrefix,
		principal.NamespaceSubjectPrefix + "prn-missing",
		"Namespace-Principal:prn-again",
	} {
		checkSubjectName(t, ts.Store, ns.Fence(), subject, "")
	}

	check, err := ts.Store.Check(t.Context(), ns.Name)
	if err != nil || !check.Valid {
		t.Fatalf("check = %+v, %v; want a valid chain", check, err)
	}
}

// checkSubjectName appends an entry of subject that claims another name and
// fails unless the answer and the stored entry hold name and its namespace.
// An empty name wants no namespace.
func checkSubjectName(t *testing.T, s Store, fence namespace.Fence, subject, name string) {
	t.Helper()

	home := fence.Namespace
	if name == "" {
		home = ""
	}

	e := newEntry(fence.Namespace, subject, "req-name", now()).WithSubjectName("forged", "forged-ns")
	appended := appendEntry(t, s, fence, e)

	listing, err := s.List(t.Context(), fence.Namespace, audit.Page{Size: 1, Before: 0})
	if err != nil || len(listing.Entries) != 1 {
		t.Fatalf("list: %d entries, %v", len(listing.Entries), err)
	}

	for _, got := range []*audit.Entry{&appended, &listing.Entries[0]} {
		if got.Subject != subject || got.SubjectName() != name || got.SubjectNamespace() != home {
			t.Errorf("entry of %q = %q of %q, want %q of %q",
				got.Subject, got.SubjectName(), got.SubjectNamespace(), name, home)
		}
	}
}

// namedService returns the service principal ci-deploy of ns with the ID id.
func namedService(id string, ns namespace.Name) principal.Principal {
	at := now()

	return principaltest.AsNamespaceService(principal.Principal{
		CreatedAt: at, UpdatedAt: at, DisabledAt: time.Time{}, ID: id, Subject: "ci-deploy", DisplayName: "",
		Kind: principal.KindService, Source: principal.SourceLocal, Namespace: ns, GroupCount: 0, BreakGlass: false,
	})
}

// createService stores p.
func createService(t *testing.T, s principal.Store, fence namespace.Fence, p principal.Principal) {
	t.Helper()

	err := s.CreateNamespacePrincipal(t.Context(), p, fence, newEntry(fence.Namespace, "admin", "req-create", now()))
	if err != nil {
		t.Fatalf("create principal: %v", err)
	}
}
