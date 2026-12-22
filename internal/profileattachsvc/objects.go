package profileattachsvc

import (
	"context"
	"fmt"

	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/collection"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/profile"
)

// Collections lists the collections of a namespace. collection.Store satisfies
// it.
type Collections interface {
	ListCollections(ctx context.Context, ns namespace.Name) ([]collection.Collection, error)
}

// StoreObjects finds units and collections by stable ID in the stores.
type StoreObjects struct {
	units       access.Units
	collections Collections
}

var _ Objects = StoreObjects{units: nil, collections: nil}

// NewStoreObjects returns the finder over units and collections, or
// ErrMissingDependency.
func NewStoreObjects(units access.Units, collections Collections) (StoreObjects, error) {
	if units == nil || collections == nil {
		return StoreObjects{}, ErrMissingDependency
	}

	return StoreObjects{units: units, collections: collections}, nil
}

// ObjectByID implements Objects.
func (o StoreObjects) ObjectByID(
	ctx context.Context, ns namespace.Name, kind profile.AttachmentKind, id string,
) (identity.Object, error) {
	switch kind {
	case profile.AttachmentUnit:
		return o.unit(ctx, ns, id)
	case profile.AttachmentCollection:
		return o.collection(ctx, ns, id)
	default:
		return identity.Object{}, fmt.Errorf("%w: only a unit and a collection have a stable ID", profile.ErrInvalid)
	}
}

func (o StoreObjects) unit(ctx context.Context, ns namespace.Name, id string) (identity.Object, error) {
	found, err := o.units.UnitObjects(ctx, []string{id})
	if err != nil {
		return identity.Object{}, fmt.Errorf("read unit %s: %w", id, err)
	}

	// The read covers each namespace. A unit of another namespace answers as
	// a unit that does not exist.
	obj, ok := found[id]
	if !ok || obj.Namespace() != ns {
		return identity.Object{}, profile.ErrUnknownObject
	}

	return obj, nil
}

func (o StoreObjects) collection(ctx context.Context, ns namespace.Name, id string) (identity.Object, error) {
	all, err := o.collections.ListCollections(ctx, ns)
	if err != nil {
		return identity.Object{}, fmt.Errorf("list the collections of %s: %w", ns, err)
	}

	for i := range all {
		if all[i].ID == id && all[i].Ref.Namespace == ns {
			return identity.CollectionObject(ns, all[i].Ref.Name.String()).WithCollectionID(id), nil
		}
	}

	return identity.Object{}, profile.ErrUnknownObject
}
