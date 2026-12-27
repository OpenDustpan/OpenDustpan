package access_test

import (
	"testing"

	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/principal"
)

// TestGrantEntryNamesTheNamespacePrincipal proves that the entries of a grant
// and of its revoke name a subject that is a service principal of a namespace,
// and name no other subject.
func TestGrantEntryNamesTheNamespacePrincipal(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	f.namespaceBot(t, "prn-ci-acme", "ci-deploy", "acme")
	f.person(t, "alice")

	check := func(step, name, home string) {
		t.Helper()

		got, err := f.store.List(t.Context(), "acme", audit.Page{Before: 0, Size: 1})
		if err != nil || len(got.Entries) != 1 {
			t.Fatalf("%s: newest entry: %d entries, %v", step, len(got.Entries), err)
		}

		values := map[string]string{}
		for _, c := range got.Entries[0].Changes {
			values[c.Key] = c.New
		}

		if values[principal.EntryNameKey] != name || values[principal.EntryNamespaceKey] != home {
			t.Errorf("%s: the entry names %q of %q, want %q of %q", step,
				values[principal.EntryNameKey], values[principal.EntryNamespaceKey], name, home)
		}
	}

	for _, tc := range []struct {
		subject    access.Subject
		name, home string
	}{
		{access.Subject{Kind: access.SubjectPrincipal, ID: "prn-ci-acme"}, "ci-deploy", "acme"},
		{prn("alice"), "", ""},
	} {
		g, err := f.svc.Grant(t.Context(), testEntry(), admin(), access.GrantInput{
			ExpiresAt: nil, Object: identity.NamespaceObject("acme"), Role: access.RoleViewer, Subject: tc.subject,
		})
		if err != nil {
			t.Fatalf("grant to %s: %v", tc.subject, err)
		}

		check("grant to "+tc.subject.String(), tc.name, tc.home)

		if _, err := f.svc.RevokeByID(t.Context(), testEntry(), admin(), g.ID); err != nil {
			t.Fatalf("revoke of %s: %v", tc.subject, err)
		}

		check("revoke of "+tc.subject.String(), tc.name, tc.home)
	}
}
