package objectcontext_test

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/collection"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// The collection of the tests: acme/payments with a stable ID.
const (
	testCollection   = "payments"
	testCollectionID = "col-1"
)

// fakeCollections is a collection store that holds the collections of rows.
// The methods that the context routes never call come from the embedded nil
// interface and panic, so a test fails when a route starts to call one.
type fakeCollections struct {
	collection.Store

	rows  map[string]collection.Collection
	reads *atomic.Int64
}

// GetCollection answers the row of the name key, as the store reads it. A
// row can hold another namespace or name than the key, as a damaged store
// could answer.
func (f fakeCollections) GetCollection(_ context.Context, ref collection.Ref) (collection.Collection, error) {
	if f.reads != nil {
		f.reads.Add(1)
	}

	c, ok := f.rows[ref.Namespace.String()+"/"+ref.Name.Key()]
	if !ok {
		return collection.Collection{}, collection.ErrNotFound
	}

	return c, nil
}

// UnitCollection answers that no unit is in a collection, so the chain of a
// unit is the unit and its namespace, as with no collection service.
func (fakeCollections) UnitCollection(context.Context, collection.UnitRef, string) (collection.Ref, error) {
	return collection.Ref{}, collection.ErrNoCollection
}

// newCollections returns a collection service over rows. Nil rows hold the
// collection acme/payments. reads, when set, counts the reads of the store.
func newCollections(t *testing.T, rows map[string]collection.Collection, reads *atomic.Int64) *collection.Service {
	t.Helper()

	if rows == nil {
		rows = map[string]collection.Collection{
			"acme/" + testCollection: collectionRow(t, "acme", testCollection, testCollectionID),
		}
	}

	svc, err := collection.NewService(collection.Config{
		Store: fakeCollections{Store: nil, rows: rows, reads: reads}, Namespaces: fakeNamespaces{}, Now: nil,
	})
	if err != nil {
		t.Fatalf("collection service: %v", err)
	}

	return svc
}

// collectionRow returns a stored collection.
func collectionRow(t *testing.T, ns, name, id string) collection.Collection {
	t.Helper()

	n, err := namespace.ParseName(ns)
	if err != nil {
		t.Fatalf("namespace %q: %v", ns, err)
	}

	return collection.Collection{
		CreatedAt: time.Unix(0, 0).UTC(), ID: id,
		Ref: collection.Ref{Namespace: n, Name: collection.Name(name)},
	}
}
