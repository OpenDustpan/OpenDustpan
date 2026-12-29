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
// template do not share their changes, and that the template keeps its own. A
// template with a reserved key goes through the removal of that key first.
func TestNameEntryPrincipalKeepsTheTemplate(t *testing.T) {
	t.Parallel()

	for _, first := range []string{"cause", access.EntryNameKey} {
		e := namedTemplate(first)

		var got [2]string

		entries := [2]audit.Entry{nameTemplate(t, e, "one"), nameTemplate(t, e, "two")}
		for i := range entries {
			for _, c := range entries[i].Changes {
				if c.Key == access.EntryNameKey {
					got[i] = c.New
				}
			}
		}

		if got != [2]string{"one", "two"} {
			t.Errorf("template with %q: two entries hold the names %q, want one and two", first, got)
		}

		if len(e.Changes) != 2 || e.Changes[0].Key != first || e.Changes[1].Key != "ticket" {
			t.Errorf("template with %q changed to %v", first, e.Changes)
		}
	}
}

// TestNameEntryPrincipalFailsClosed proves that a failed read of the name
// answers its error and no entry.
func TestNameEntryPrincipalFailsClosed(t *testing.T) {
	t.Parallel()

	got, err := access.NameEntryPrincipal(namedTemplate("cause"), func(string) (string, namespace.Name, error) {
		return "", "", errNameRead
	})
	if !errors.Is(err, errNameRead) || got.Object != "" {
		t.Errorf("failed read = %+v, %v; want no entry and the error", got, err)
	}
}

// namedTemplate returns the entry of a successful change of the principal
// prn-1 with the changes first and "ticket", and with room for more changes.
func namedTemplate(first string) audit.Entry {
	e := testEntry()
	e.Namespace, e.Object, e.Kind, e.Outcome = "acme", "principal:prn-1", audit.KindChange, audit.OutcomeSuccess
	e.Changes = make([]audit.Change, 0, 8)

	for _, key := range []string{first, "ticket"} {
		e.Changes = append(e.Changes, audit.Change{Key: key, Old: nil, New: "test", Layer: "", TakesEffect: ""})
	}

	return e
}

// nameTemplate returns e as the entry of a principal of acme with that name.
func nameTemplate(t *testing.T, e audit.Entry, name string) audit.Entry {
	t.Helper()

	got, err := access.NameEntryPrincipal(e, func(string) (string, namespace.Name, error) {
		return name, "acme", nil
	})
	if err != nil {
		t.Fatalf("name the entry: %v", err)
	}

	return got
}
