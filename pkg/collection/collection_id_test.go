package collection_test

import (
	"context"
	"errors"
	"testing"

	"opendustpan.org/opendustpan/pkg/collection"
	"opendustpan.org/opendustpan/pkg/identity"
)

// noCollections is a store with no collection. It fails the test for a name
// that is not valid, because the service must refuse the name before a read.
type noCollections struct {
	collection.Store

	t *testing.T
}

func (s noCollections) GetCollection(_ context.Context, ref collection.Ref) (collection.Collection, error) {
	if _, err := collection.ParseName(ref.Name.String()); err != nil {
		s.t.Errorf("the store got the name %q", ref.Name)
	}

	return collection.Collection{}, collection.ErrNotFound
}

// TestCollectionIDRefusesAnInvalidName asks for the ID of collections that no
// collection can be. Each one is an invalid object reference, so a caller
// answers it as a bad request. A valid name with no collection is no error.
func TestCollectionIDRefusesAnInvalidName(t *testing.T) {
	t.Parallel()

	store := noCollections{Store: nil, t: t}

	svc, err := collection.NewService(collection.Config{
		Store: store, Namespaces: placementNamespaces{Store: nil}, Now: nil,
	})
	if err != nil {
		t.Fatalf("collection service: %v", err)
	}

	for _, name := range []string{"", "zz", "web-", "a.b.c", "web/prod", "web\nprod", "' OR '1'='1"} {
		_, found, idErr := svc.CollectionID(t.Context(), identity.CollectionObject("acme", name))
		if found || !errors.Is(idErr, identity.ErrInvalidObject) || !errors.Is(idErr, collection.ErrInvalidName) {
			t.Errorf("CollectionID(%q) = %t, %v, want both errors of an invalid name", name, found, idErr)
		}
	}

	if _, found, idErr := svc.CollectionID(
		t.Context(),
		identity.CollectionObject("acme", "web"),
	); found ||
		idErr != nil {
		t.Errorf("CollectionID(web) = %t, %v, want false and no error", found, idErr)
	}
}
