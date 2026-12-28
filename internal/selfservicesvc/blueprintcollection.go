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

// checkCollection checks the collection id that the author gives to the blueprint
// of the publish c, and keeps its name for the answer and for the audit entry.
// The author needs collection:read, so that nobody can test which collections
// exist with a publish. It gives nobody the right to make a unit in the
// collection: the requester needs that right at the submit.
func (c *operation) checkCollection(ctx context.Context, id string) error {
	if id == "" {
		return nil
	}

	name, err := c.service.collectionFor(ctx, c.principal, c.ref.Namespace, id)
	c.collectionID, c.collection = id, name

	// The answer has one text for a denial and for a collection that does not
	// exist. Only the audit entry tells them apart.
	switch {
	case errors.Is(err, identity.ErrDenied):
		c.reason = "the author does not have collection:read on the collection of the blueprint"
	case errors.Is(err, collection.ErrNotFound):
		c.reason = "the namespace does not have the collection of the blueprint"
	default:
		return err
	}

	return fmt.Errorf("%w: %w", selfservice.ErrBlueprintCollection, err)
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
// that p can read the collection. It returns the name also with a denial, for the
// audit entry.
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
		return name, fmt.Errorf("authorize the read of the collection of the blueprint: %w", err)
	}

	return name, nil
}
