package accesstest

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/namespace"
)

type integrityStore interface {
	access.Store
	access.RecordingCreator
	audit.Store
	namespace.Store
	ExecForTest(ctx context.Context, query string, args ...any) error
}

func testHousekeepingIntegrity(t *testing.T, newStore Factory) {
	t.Helper()
	for _, tc := range []struct {
		name, query string
		change      func(*access.Grant)
	}{
		{"person", "UPDATE principals SET kind = 'person' WHERE id = 'prn-housekeeping-saved-view-cleanup'", nil},
		{"missing", "DELETE FROM principals WHERE id = 'prn-housekeeping-saved-view-cleanup'", nil},
		{"deleted", "UPDATE principals SET deleted_at_ms = 1 WHERE id = 'prn-housekeeping-saved-view-cleanup'", nil},
		{"subject", "UPDATE principals SET subject = 'hostile' WHERE id = 'prn-housekeeping-saved-view-cleanup'", nil},
		{"source", "UPDATE principals SET source = 'local' WHERE id = 'prn-housekeeping-saved-view-cleanup'", nil},
		{
			"namespace",
			"UPDATE principals SET namespace_id = (SELECT id FROM namespaces WHERE name = 'beta'), " +
				"name = 'cleanup', subject = 'namespace-principal:' || id " +
				"WHERE id = 'prn-housekeeping-saved-view-cleanup'",
			nil,
		},
		{"break glass", "UPDATE principals SET break_glass = TRUE WHERE id = 'prn-housekeeping-saved-view-cleanup'", nil},
		{"another purpose", "", func(g *access.Grant) { g.Subject.ID = "prn-housekeeping-job-reconcile" }},
		{"wrong holder", "", func(g *access.Grant) { g.Subject.ID = "hostile" }},
		{"wrong kind", "", func(g *access.Grant) { g.Subject.Kind = access.SubjectGroup }},
		{"wrong role", "", func(g *access.Grant) { g.Role = access.RoleNamespaceAdmin }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s, ok := newStore(t).(integrityStore)
			if !ok {
				t.Skip("store has no test access to principal rows")
			}
			changePrincipalRow(t, s, tc.query)
			before, listErr := s.List(t.Context(), audit.ServerScope, audit.Page{Size: audit.MaxPageSize, Before: 0})
			if listErr != nil {
				t.Fatal(listErr)
			}
			ns := newNamespace("acme")
			grants := housekeepingNamespaceGrants(ns)
			if tc.change != nil {
				tc.change(savedViewGrant(t, grants))
			}
			d := newNamespaceDefault(ns.Name)
			err := s.CreateNamespaceWithGrants(t.Context(), ns, grants, d, d.Entry)
			wantIntegrityRefusal(t, s, grants, len(before.Entries), err)
			rec := audit.Conditional{Entry: lockEntry(ns.Name, at(10)), Differs: differAlways}
			err = s.CreateNamespaceWithGrantsRecording(
				t.Context(),
				ns,
				access.NamespaceGrants{Grants: grants, Default: d},
				d.Entry,
				rec,
			)
			wantIntegrityRefusal(t, s, grants, len(before.Entries), err)
		})
	}
}

// savedViewGrant returns the grant of the principal that the cases change.
func savedViewGrant(t *testing.T, grants []access.Grant) *access.Grant {
	t.Helper()
	i := slices.IndexFunc(grants, func(g access.Grant) bool {
		return g.Subject.ID == "prn-housekeeping-saved-view-cleanup"
	})
	if i < 0 {
		t.Fatal("no grant of the saved-view cleanup")
	}

	return &grants[i]
}

func changePrincipalRow(t *testing.T, s integrityStore, query string) {
	t.Helper()
	if err := s.CreateNamespace(t.Context(), newNamespace("beta")); err != nil {
		t.Fatal(err)
	}
	if query != "" {
		if err := s.ExecForTest(t.Context(), query); err != nil {
			t.Fatal("change principal row")
		}
	}
}

func wantIntegrityRefusal(t *testing.T, s integrityStore, grants []access.Grant, serverCount int, err error) {
	t.Helper()
	const name namespace.Name = "acme"
	if !errors.Is(err, access.ErrInvalid) ||
		strings.TrimPrefix(
			err.Error(),
			"transaction: ",
		) != "invalid role or grant: housekeeping principal prn-housekeeping-saved-view-cleanup" {
		t.Fatal("want ErrInvalid with the intended principal ID only")
	}
	if _, getErr := s.GetNamespace(t.Context(), name); !errors.Is(getErr, namespace.ErrNotFound) {
		t.Fatal("namespace after refusal")
	}
	for i := range grants {
		if _, getErr := s.GetGrant(t.Context(), grants[i].ID); !errors.Is(getErr, access.ErrNotFound) {
			t.Fatal("grant after refusal")
		}
	}
	wantNoNamespaceDefault(t, s, name)
	for _, scope := range []namespace.Name{name, audit.ServerScope} {
		list, listErr := s.List(t.Context(), scope, audit.Page{Size: audit.MaxPageSize, Before: 0})
		want := 0
		if scope == audit.ServerScope {
			want = serverCount
		}
		if listErr != nil || len(list.Entries) != want {
			t.Fatalf("unexpected audit in %s", scope)
		}
	}
}
