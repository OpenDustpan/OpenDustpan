package principal_test

import (
	"context"
	"testing"

	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
)

// changeValue returns the new value of the change key of e, or an empty text.
func changeValue(e audit.Entry, key string) string {
	for _, c := range e.Changes {
		if c.Key == key {
			return c.New
		}
	}

	return ""
}

// newestEntry returns the newest entry of the audit log of ns.
func newestEntry(t *testing.T, st *sqlite.Store, ns namespace.Name) audit.Entry {
	t.Helper()

	got, err := st.List(t.Context(), ns, audit.Page{Before: 0, Size: 1})
	if err != nil || len(got.Entries) != 1 {
		t.Fatalf("newest entry of %q: %d entries, %v", ns, len(got.Entries), err)
	}

	return got.Entries[0]
}

// TestEntryAboutNamespacePrincipalNamesIt proves that each entry about a
// service principal of a namespace holds its name and its namespace, also
// after the delete.
func TestEntryAboutNamespacePrincipalNamesIt(t *testing.T) {
	t.Parallel()

	svc, st := openPrincipalService(t, nil)
	putNamespacePrincipal(t, st, "prn-other")

	p, err := svc.CreateNamespacePrincipal(t.Context(), testEntry(), "acme",
		principal.NamespaceInput{Name: "ci-deploy", DisplayName: ""})
	if err != nil {
		t.Fatalf("create: %v", err)
	}

	check := func(step string, scope namespace.Name) {
		t.Helper()

		e := newestEntry(t, st, scope)
		if e.Object != principal.Ref(p.ID) {
			t.Fatalf("%s: object = %q, want %q", step, e.Object, principal.Ref(p.ID))
		}

		name, home := changeValue(e, principal.EntryNameKey), changeValue(e, principal.EntryNamespaceKey)
		if name != "ci-deploy" || home != "acme" {
			t.Errorf("%s: the entry names %q of %q, want ci-deploy of acme", step, name, home)
		}
	}

	check("create", "acme")

	caller, display := reachAdminCaller(), "Deploy"

	for _, step := range []struct {
		name  string
		scope namespace.Name
		run   func(context.Context) error
	}{
		{"update", "acme", func(ctx context.Context) error {
			_, err := svc.UpdateNamespacePrincipal(ctx, testEntry(), "acme", p.ID, principal.Change{DisplayName: &display})

			return err
		}},
		{"disable", audit.ServerScope, func(ctx context.Context) error {
			return svc.DisablePrincipal(ctx, testEntry(), caller, p.ID)
		}},
		{"enable", audit.ServerScope, func(ctx context.Context) error {
			return svc.EnablePrincipal(ctx, testEntry(), caller, p.ID)
		}},
		{"delete", "acme", func(ctx context.Context) error {
			return svc.DeleteNamespacePrincipal(ctx, testEntry(), caller, "acme", p.ID)
		}},
	} {
		if err := step.run(t.Context()); err != nil {
			t.Fatalf("%s: %v", step.name, err)
		}

		check(step.name, step.scope)
	}
}

// TestNameInEntryKeepsTheCaller proves that the helper adds nothing for a
// principal with no name, and does not write into the changes of the caller.
func TestNameInEntryKeepsTheCaller(t *testing.T) {
	t.Parallel()

	e := testEntry()
	e.Changes = make([]audit.Change, 1, 8)
	e.Changes[0] = audit.Change{Key: "cause", Old: nil, New: "test", Layer: "", TakesEffect: ""}

	if got := principal.NameInEntry(e, "", "acme"); len(got.Changes) != 1 {
		t.Errorf("no name: %d changes, want 1", len(got.Changes))
	}

	first := principal.NameInEntry(e, "one", "acme")
	second := principal.NameInEntry(e, "two", "beta")

	if changeValue(first, principal.EntryNameKey) != "one" || changeValue(second, principal.EntryNameKey) != "two" {
		t.Errorf("two entries of one template share their changes: %v, %v", first.Changes, second.Changes)
	}
}
