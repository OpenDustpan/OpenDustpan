package dustpan

import (
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/collection"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// TestBlueprintCollections proves that a blueprint finds the collection of its
// own namespace by the stable ID, and never one of another namespace.
func TestBlueprintCollections(t *testing.T) {
	t.Parallel()

	at := time.Unix(0, 0)
	st := openCollectionStore(t)
	ns := createCollectionNamespace(t, st, at)

	collections, err := collection.NewService(collection.Config{Store: st, Namespaces: st, Now: nil})
	if err != nil {
		t.Fatalf("collection service: %v", err)
	}

	ref := collection.Ref{Namespace: ns.Name, Name: "databases"}

	made, err := collections.Create(t.Context(), ref, nsChange(at, ns.Name, "collection:acme/databases"))
	if err != nil {
		t.Fatalf("create collection: %v", err)
	}

	for _, tc := range []struct {
		name     string
		lookup   blueprintCollections
		ns       namespace.Name
		id       string
		want     collection.Name
		notFound bool
	}{
		{"by its ID", blueprintCollections{collections}, ns.Name, made.ID, "databases", false},
		{"from another namespace", blueprintCollections{collections}, "other", made.ID, "", true},
		{"by its name", blueprintCollections{collections}, ns.Name, "databases", "", true},
		{"an empty ID", blueprintCollections{collections}, ns.Name, "", "", true},
		{"no collection service", blueprintCollections{nil}, ns.Name, made.ID, "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got, err := tc.lookup.CollectionName(t.Context(), tc.ns, tc.id)
			if got != tc.want || errors.Is(err, collection.ErrNotFound) != tc.notFound || (err != nil) != tc.notFound {
				t.Fatalf("CollectionName() = %q, %v, want %q", got, err, tc.want)
			}
		})
	}
}
