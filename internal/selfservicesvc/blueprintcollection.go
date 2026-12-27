package selfservicesvc

import (
	"context"
	"errors"
	"fmt"

	"opendustpan.org/opendustpan/internal/selfservice"
	"opendustpan.org/opendustpan/pkg/collection"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// authorCollection returns the name of the collection id that the author p
// gives to a blueprint of ns, and "" for no collection. The author needs
// collection:read, so that nobody can test which collections exist with a
// publish. It gives nobody the right to make a unit in the collection: the
// requester needs that right at the submit.
func (s *Blueprints) authorCollection(
	ctx context.Context, p identity.Principal, ns namespace.Name, id string,
) (collection.Name, error) {
	if id == "" {
		return "", nil
	}

	name, err := s.collectionFor(ctx, p, ns, id)

	switch {
	case errors.Is(err, collection.ErrNotFound), errors.Is(err, identity.ErrDenied):
		// The cause stays in the error, so that the audit entry tells a denial from
		// a collection that does not exist. The answer has one text for both.
		return "", fmt.Errorf("%w: %w", selfservice.ErrBlueprintCollection, err)
	case err != nil:
		return "", err
	default:
		return name, nil
	}
}

// readableCollection returns the name of the collection id of ns, or "" when it
// does not exist or p cannot read it.
func (s *Blueprints) readableCollection(
	ctx context.Context, p identity.Principal, ns namespace.Name, id string,
) (collection.Name, error) {
	if id == "" {
		return "", nil
	}

	name, err := s.collectionFor(ctx, p, ns, id)
	if errors.Is(err, collection.ErrNotFound) || errors.Is(err, identity.ErrDenied) {
		return "", nil
	}

	return name, err
}

// collectionFor returns the name of the collection id of ns after it checked
// that p can read the collection.
func (s *Blueprints) collectionFor(
	ctx context.Context, p identity.Principal, ns namespace.Name, id string,
) (collection.Name, error) {
	// Defense in depth: the document check refuses such an ID too. This check
	// stays so that a stored row that a restore wrote never reaches the port.
	if err := collection.ValidateCollectionID(id); err != nil {
		return "", fmt.Errorf("collection of the blueprint: %w: %w", collection.ErrNotFound, err)
	}

	name, err := s.cfg.Collections.CollectionName(ctx, ns, id)
	if err != nil {
		return "", fmt.Errorf("read the collection of the blueprint: %w", err)
	}

	object := selfservice.Object{
		Unit: identity.CollectionObject(ns, name.String()).WithCollectionID(id),
		Kind: selfservice.ObjectCollection, Namespace: ns, Blueprint: "",
	}
	if err := s.cfg.Authorizer.Authorize(ctx, p, identity.ActionCollectionRead, object); err != nil {
		return "", fmt.Errorf("authorize the read of the collection of the blueprint: %w", err)
	}

	return name, nil
}
