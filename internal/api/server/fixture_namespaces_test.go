package server_test

import (
	"testing"

	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// ipTestRemote is the client address of the test requests that need one.
const ipTestRemote = "192.0.2.10:1234"

// openIPAllowFixture opens a fresh SQLite store with the namespaces acme and
// beta and returns it with its namespace service.
func openIPAllowFixture(t *testing.T) (*sqlite.Store, *namespace.Service) {
	t.Helper()

	st := openRouteTestStore(t)

	nss, err := namespace.NewService(namespace.Config{Store: st, Now: nil, Installation: "test"})
	if err != nil {
		t.Fatalf("namespace service: %v", err)
	}

	for _, name := range []string{"acme", "beta"} {
		if _, createErr := nss.Create(t.Context(), namespace.Name(name)); createErr != nil {
			t.Fatalf("seed namespace %s: %v", name, createErr)
		}
	}

	return st, nss
}

// listNamespaceEntries returns the audit entries of the chain ns.
func listNamespaceEntries(t *testing.T, st *sqlite.Store, ns namespace.Name) []audit.Entry {
	t.Helper()

	listing, err := st.List(t.Context(), ns, audit.Page{Size: audit.DefaultPageSize, Before: 0})
	if err != nil {
		t.Fatalf("list audit entries: %v", err)
	}

	return listing.Entries
}
