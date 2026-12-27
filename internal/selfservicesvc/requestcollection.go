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

// CollectionDeniedError is the refusal of a requester that has the action on the
// blueprint, but cannot make a unit in the collection of the blueprint. It
// matches identity.ErrDenied.
type CollectionDeniedError struct {
	// Action is the missing action.
	Action identity.Action
	// Collection is the name of the collection, or empty when the requester
	// cannot read the collection.
	Collection collection.Name
}

func (e *CollectionDeniedError) Error() string {
	if e.Collection == "" {
		return fmt.Sprintf("the requester needs the action %s on the collection of the blueprint", e.Action)
	}

	return fmt.Sprintf("the requester needs the action %s on the collection %q", e.Action, e.Collection.String())
}

// Unwrap returns identity.ErrDenied.
func (*CollectionDeniedError) Unwrap() error { return identity.ErrDenied }

// unitCollection is the collection of a blueprint. The name is empty until the
// server found the collection.
type unitCollection struct {
	id   string
	name collection.Name
}

// checkNewUnit checks the collection of the unit of a create, and then its name.
// The order matters: a requester with no action on the collection does not learn
// from the check of the name which names are in use.
func (w *submit) checkNewUnit(ctx context.Context, name string) error {
	if err := w.checkCollection(ctx); err != nil {
		return err
	}

	return w.checkUnitName(ctx, name)
}

// checkCollection checks that the collection of the blueprint exists and that the
// requester can make a unit in it. It runs for each create, also for one that
// keeps the unit of a failed create: the store alone knows whether someone
// deleted that unit.
//
// The start of the revision runs it again, because a grant can end in between.
func (w *submit) checkCollection(ctx context.Context) error {
	w.collection.id = w.version.Blueprint.CollectionID

	var err error

	w.collection.name, err = w.svc.collectionToFill(
		ctx, w.actor.Principal, w.version.Ref().Namespace, w.collection.id,
	)

	return err
}

// collectionToFill returns the name of the collection id of ns, in which who can
// make a unit. It returns the name also with a denial, for the audit entry. The
// errors are a *selfservice.CheckError when the blueprint gives no collection
// that exists, and a *CollectionDeniedError for a missing action.
func (s *Requests) collectionToFill(
	ctx context.Context, who identity.Principal, ns namespace.Name, id string,
) (collection.Name, error) {
	if id == "" {
		return "", collectionFailure("The blueprint names no collection, so the server cannot make the unit." +
			" Ask its author to publish a version with the field collectionID.")
	}

	// Defense in depth: the document check refuses such an ID too. This check
	// stays so that a stored row that a restore wrote never reaches the port.
	if collection.ValidateCollectionID(id) != nil {
		return "", errNoCollection()
	}

	name, err := s.cfg.Collections.CollectionName(ctx, ns, id)
	if errors.Is(err, collection.ErrNotFound) {
		return "", errNoCollection()
	}

	if err != nil {
		return "", fmt.Errorf("read the collection of the new unit: %w", err)
	}

	return name, s.allowUnitIn(ctx, who, ns, name, id)
}

// allowUnitIn checks that who can make a unit in the collection name of ns. The
// refusal names the collection only to a requester who can read it.
func (s *Requests) allowUnitIn(
	ctx context.Context, who identity.Principal, ns namespace.Name, name collection.Name, id string,
) error {
	object := selfservice.Object{
		Unit: identity.CollectionObject(ns, name.String()).WithCollectionID(id),
		Kind: selfservice.ObjectCollection, Namespace: ns, Blueprint: "",
	}

	err := s.cfg.Authorizer.Authorize(ctx, who, identity.ActionCollectionCreateUnit, object)
	if err == nil {
		return nil
	}

	if !errors.Is(err, identity.ErrDenied) {
		return fmt.Errorf("authorize the new unit: %w", err)
	}

	denied := &CollectionDeniedError{Action: identity.ActionCollectionCreateUnit, Collection: ""}

	err = s.cfg.Authorizer.Authorize(ctx, who, identity.ActionCollectionRead, object)
	if err == nil {
		denied.Collection = name
	} else if !errors.Is(err, identity.ErrDenied) {
		return fmt.Errorf("authorize the read of the collection: %w", err)
	}

	return denied
}

func collectionFailure(message string) error {
	return submitFailure([]selfservice.Failure{{
		Input: "", Code: selfservice.FailureCollection, Message: message,
	}})
}

// errNoCollection has one text for a deleted collection and for one of another
// namespace.
func errNoCollection() error {
	return collectionFailure("The namespace does not have the collection that the blueprint names." +
		" Ask the author of the blueprint to publish a version with another collectionID.")
}
