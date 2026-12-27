package access_test

import (
	"errors"
	"testing"

	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// errNameRead is the error of a failed read of a name.
var errNameRead = errors.New("read failed")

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

		if values[access.EntryNameKey] != name || values[access.EntryNamespaceKey] != home {
			t.Errorf("%s: the entry names %q of %q, want %q of %q", step,
				values[access.EntryNameKey], values[access.EntryNamespaceKey], name, home)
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

// TestNameEntryPrincipalKeepsTheTemplate proves that two entries of one
// template do not share their changes, and that a failed read of the name
// answers its error and no entry.
func TestNameEntryPrincipalKeepsTheTemplate(t *testing.T) {
	t.Parallel()

	e := testEntry()
	e.Object, e.Kind, e.Outcome = "principal:prn-1", audit.KindChange, audit.OutcomeSuccess
	e.Changes = make([]audit.Change, 1, 8)
	e.Changes[0] = audit.Change{Key: "cause", Old: nil, New: "test", Layer: "", TakesEffect: ""}

	named := func(name string) audit.Entry {
		got, err := access.NameEntryPrincipal(e, func(string) (string, namespace.Name, error) {
			return name, "acme", nil
		})
		if err != nil {
			t.Fatalf("name the entry: %v", err)
		}

		return got
	}

	first, second := named("one"), named("two")
	if first.Changes[1].New != "one" || second.Changes[1].New != "two" || len(e.Changes) != 1 {
		t.Errorf("entries of one template: %v, %v, template %v", first.Changes, second.Changes, e.Changes)
	}

	got, err := access.NameEntryPrincipal(e, func(string) (string, namespace.Name, error) {
		return "", "", errNameRead
	})
	if !errors.Is(err, errNameRead) || got.Object != "" {
		t.Errorf("failed read = %+v, %v; want no entry and the error", got, err)
	}
}
