package namespace_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/namespace"
)

// idFake is a namespace.Store that keeps the
// namespaces that CreateNamespace receives.
type idFake struct {
	storeOnly

	created []namespace.Namespace
}

func (f *idFake) CreateNamespace(_ context.Context, ns namespace.Namespace) error {
	f.created = append(f.created, ns)

	return nil
}

func TestParseID(t *testing.T) {
	t.Parallel()

	cases := []struct {
		in   string
		want bool
	}{
		{in: "ns-abcdefghij234567klmn", want: true},
		{in: "ns-a", want: true},
		{in: "ns-" + strings.Repeat("a", 97), want: true},
		{in: "ns-" + strings.Repeat("a", 98), want: false},
		{in: "", want: false},
		{in: "ns-", want: false},
		{in: "acme", want: false},
		{in: "stk-abc", want: false},
		{in: "ns-a/b", want: false},
	}

	for _, tc := range cases {
		t.Run(tc.in, func(t *testing.T) {
			t.Parallel()

			id, err := namespace.ParseID(tc.in)
			if tc.want && (err != nil || id.String() != tc.in) {
				t.Fatalf("ParseID(%q) = %q, %v, want the ID", tc.in, id, err)
			}

			if !tc.want && !errors.Is(err, namespace.ErrInvalidID) {
				t.Fatalf("ParseID(%q): err = %v, want ErrInvalidID", tc.in, err)
			}
		})
	}
}

func TestNewIDIsValidAndUnique(t *testing.T) {
	t.Parallel()

	seen := make(map[namespace.ID]bool)

	for range 100 {
		id := namespace.NewID()
		if _, err := namespace.ParseID(id.String()); err != nil {
			t.Fatalf("NewID() = %q: %v", id, err)
		}

		if seen[id] {
			t.Fatalf("NewID() = %q twice", id)
		}

		seen[id] = true
	}
}

func TestCreateGivesANewIDToEachNamespace(t *testing.T) {
	t.Parallel()

	store := &idFake{storeOnly: storeOnly{}, created: nil}
	svc := openService(t, store)

	first, err := svc.Create(t.Context(), "acme")
	if err != nil {
		t.Fatalf("create: %v", err)
	}

	second, err := svc.Create(t.Context(), "acme")
	if err != nil {
		t.Fatalf("create again: %v", err)
	}

	if first.ID == second.ID {
		t.Fatalf("two creates of %q gave the same ID %q", "acme", first.ID)
	}

	if len(store.created) != 2 || store.created[0] != first || store.created[1] != second {
		t.Fatalf("stored namespaces = %+v, want %+v and %+v", store.created, first, second)
	}
}

func TestHasIDForm(t *testing.T) {
	t.Parallel()

	for range 20 {
		if id := namespace.NewID().String(); !namespace.HasIDForm(id) {
			t.Fatalf("HasIDForm(%q) = false for a new ID", id)
		}
	}

	for _, s := range []string{
		"", "ns-", "acme", "ns-acme", "ns-abcdefghij234567klm", "ns-abcdefghij234567klmno", "NS-abcdefghij234567klmn",
		"ns-Abcdefghij234567klmn", "ns-abcdefghij234567kl-n", "ns-abcdefghij234567kl/n", "ns-abcdefghij234567klmn\n",
		"xns-abcdefghij234567klmn",
	} {
		if namespace.HasIDForm(s) {
			t.Errorf("HasIDForm(%q) = true", s)
		}
	}
}

// TestNewNameRefusesIDForm proves that a new namespace cannot take a name with
// the form of an ID, and that the rule for a stored name still accepts it.
func TestNewNameRefusesIDForm(t *testing.T) {
	t.Parallel()

	const taken = "ns-abcdefghij234567klmn"

	if _, err := namespace.ParseNewName(taken); err == nil || !errors.Is(err, namespace.ErrInvalidName) ||
		!strings.Contains(err.Error(), "has the form of a namespace ID") {
		t.Errorf("ParseNewName(%q) = %v, want ErrInvalidName that gives the rule", taken, err)
	}

	for _, s := range []string{"", "../x", ".acme"} {
		if _, err := namespace.ParseNewName(s); !errors.Is(err, namespace.ErrInvalidName) {
			t.Errorf("ParseNewName(%q) = %v, want ErrInvalidName", s, err)
		}
	}

	for _, s := range []string{"acme", "ns-acme", "Acme_1.x"} {
		if name, err := namespace.ParseNewName(s); err != nil || name.String() != s {
			t.Errorf("ParseNewName(%q) = %q, %v, want the name", s, name, err)
		}
	}

	if _, err := namespace.ParseName(taken); err != nil {
		t.Errorf("ParseName of a stored name with the form of an ID = %v, want no error", err)
	}
}

// TestServiceRefusesNameWithIDForm proves that the service makes no namespace
// with a name that has the form of an ID.
func TestServiceRefusesNameWithIDForm(t *testing.T) {
	t.Parallel()

	const taken = "ns-abcdefghij234567klmn"

	store := &idFake{storeOnly: storeOnly{}, created: nil}
	svc := openService(t, store)

	if _, err := svc.New(taken); !errors.Is(err, namespace.ErrInvalidName) {
		t.Errorf("New(%q) = %v, want ErrInvalidName", taken, err)
	}

	if _, err := svc.Create(t.Context(), taken); !errors.Is(err, namespace.ErrInvalidName) || len(store.created) != 0 {
		t.Errorf("Create(%q) = %v and stored %d, want ErrInvalidName and 0", taken, err, len(store.created))
	}
}
