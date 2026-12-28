package selfservicesvc_test

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"opendustpan.org/opendustpan/internal/selfservice"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/collection"
	"opendustpan.org/opendustpan/pkg/identity"
)

// collectionID is the ID of the collection databases of the tests.
const collectionID = "col-databases"

// namedChanges is the collection databases in an audit entry.
const namedChanges = `[{"key":"collection","new":"databases"},{"key":"collection-id","new":"col-databases"}]`

// collectionCase is a blueprint with a collection, and what the server finds.
type collectionCase struct {
	name string
	id   string
	// denied is the answer of the authorizer for the collection.
	denied error
	// failed is the error of the port.
	failed  error
	want    error
	outcome audit.Outcome
	// changes and reason are what the audit entry says about the collection.
	changes string
	reason  string
}

// TestPublishCollection proves that a publish needs a collection that exists in
// the namespace and that the author can read. A collection that the author
// cannot read has the text of one that does not exist.
func TestPublishCollection(t *testing.T) {
	t.Parallel()

	denied := fmt.Errorf("test collection: %w", identity.ErrDenied)

	for _, tc := range []collectionCase{
		{
			"not found", "col-gone", nil, nil, selfservice.ErrBlueprintCollection, audit.OutcomeFailure,
			`[{"key":"collection-id","new":"col-gone"}]`, "the namespace does not have the collection of the blueprint",
		},
		{
			"not readable", collectionID, denied, nil, selfservice.ErrBlueprintCollection, audit.OutcomeDenied, namedChanges,
			"the author does not have collection:read on the collection of the blueprint",
		},
		{
			"the store fails", collectionID, nil, errCollections, errCollections, audit.OutcomeFailure,
			`[{"key":"collection-id","new":"col-databases"}]`, "publish",
		},
		{
			"the authorizer fails", collectionID, errAuthorizer, nil, errAuthorizer, audit.OutcomeFailure,
			namedChanges, "publish",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newFixture(t)
			f.store.draft.CollectionID = tc.id
			f.authorizer.collection, f.collections.err = tc.denied, tc.failed

			_, err := f.service.Publish(t.Context(), f.principal, f.ref, 3)
			checkFailure(t, f, err, tc.want, tc.outcome)

			e := &f.audit.entries[0]
			if got := audit.EncodeChanges(e.Changes); got != tc.changes || e.Reason != tc.reason {
				t.Errorf("entry = %s, %q, want %s, %q", got, e.Reason, tc.changes, tc.reason)
			}

			if errors.Is(tc.want, selfservice.ErrBlueprintCollection) && errors.Is(err, identity.ErrDenied) {
				t.Fatalf("Publish() = %v, which tells that the collection exists", err)
			}

			if hidden := errors.Is(err, selfservice.ErrBlueprintCollection); f.store.writes != 0 ||
				hidden != errors.Is(tc.want, selfservice.ErrBlueprintCollection) {
				t.Fatalf("Publish() = %v with %d writes, want %v and no write", err, f.store.writes, tc.want)
			}
		})
	}
}

// TestPublishNamesTheCollection proves that a publish reads the collection as
// the author, with its stable ID, and gives its name back.
func TestPublishNamesTheCollection(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	f.store.draft.CollectionID = collectionID

	got, err := f.service.Publish(t.Context(), f.principal, f.ref, 3)
	if err != nil || got.Collection != "databases" || f.store.publication.Blueprint.CollectionID != collectionID {
		t.Fatalf("Publish() = %q, %v, want the collection databases", got.Collection, err)
	}

	checkCollectionRead(t, f)

	if e := &f.store.entries[0]; audit.EncodeChanges(e.Changes) != namedChanges || e.Reason != "publish" {
		t.Errorf("entry = %+v, want the changes %s", e, namedChanges)
	}
}

func checkCollectionRead(t *testing.T, f *fixture) {
	t.Helper()

	last := f.authorizer.calls[len(f.authorizer.calls)-1]
	if last.action != identity.ActionCollectionRead || last.principal != f.principal ||
		last.object.Kind != selfservice.ObjectCollection || last.object.Unit.CollectionName() != "databases" ||
		last.object.Unit.CollectionID() != collectionID || last.object.Unit.Namespace() != f.ref.Namespace {
		t.Fatalf("last authorization = %+v, want collection:read on the collection", last)
	}
}

// TestPublishWithNoCollection proves that a blueprint with no collection can be
// published, and that the server looks for none.
func TestPublishWithNoCollection(t *testing.T) {
	t.Parallel()

	f := newFixture(t)

	got, err := f.service.Publish(t.Context(), f.principal, f.ref, 3)
	if err != nil || got.Collection != "" || len(f.collections.calls) != 0 {
		t.Fatalf("Publish() = %q, %v after the reads %v", got.Collection, err, f.collections.calls)
	}
}

// TestReadVersionCollection proves that a version names its collection only to a
// caller who can read it, and that the version stays readable without the name.
func TestReadVersionCollection(t *testing.T) {
	t.Parallel()

	denied := fmt.Errorf("test collection: %w", identity.ErrDenied)

	for _, tc := range []struct {
		name   string
		id     string
		denied error
		want   collection.Name
	}{
		{"readable", collectionID, nil, "databases"},
		{"not readable", collectionID, denied, ""},
		{"not found", "col-gone", nil, ""},
		{"a hostile stored ID", "col-a' OR '1'='1", nil, ""},
		{"none", "", nil, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newFixture(t)
			f.store.published.Blueprint.CollectionID = tc.id
			f.authorizer.collection = tc.denied

			got, err := f.service.ReadVersion(t.Context(), f.principal, f.ref, 1)
			if err != nil || got.Collection != tc.want || got.Version.Number != 1 {
				t.Fatalf("ReadVersion() = %q, %v, want %q", got.Collection, err, tc.want)
			}

			if collection.ValidateCollectionID(tc.id) != nil && len(f.collections.calls) != 0 {
				t.Fatalf("the ID %q reached the port", tc.id)
			}
		})
	}
}

// TestReadVersionCollectionFailsClosed proves that a fault does not look like a
// collection that the caller cannot read.
func TestReadVersionCollectionFailsClosed(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		set  func(f *fixture)
		want error
	}{
		{"collections", func(f *fixture) { f.collections.err = errCollections }, errCollections},
		{"authorizer", func(f *fixture) { f.authorizer.collection = errAuthorizer }, errAuthorizer},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newFixture(t)
			f.store.published.Blueprint.CollectionID = collectionID
			tc.set(f)

			_, err := f.service.ReadVersion(context.WithoutCancel(t.Context()), f.principal, f.ref, 1)
			checkFailure(t, f, err, tc.want, audit.OutcomeFailure)
		})
	}
}
