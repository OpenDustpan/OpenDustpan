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
// matches identity.ErrDenied. A collection that the namespace does not have gives
// the same text as one that the requester cannot read, so the answer does not
// tell that the collection exists.
type CollectionDeniedError struct {
	// Action is the missing action.
	Action identity.Action
	// Collection is the name of the collection, or empty when the requester
	// cannot read the collection.
	Collection collection.Name
	// missing is true when the namespace does not have the collection. It is for
	// the audit entry only.
	missing bool
}

func (e *CollectionDeniedError) Error() string {
	if e.Collection == "" {
		return fmt.Sprintf("the namespace does not have the collection of the blueprint,"+
			" or the requester needs the action %s on it", e.Action)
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
// The start of the revision must run it again, because a grant can end in between.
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
// errors are a *selfservice.CheckError when the blueprint names no collection, and a
// *CollectionDeniedError for a missing action and for a collection that ns does
// not have.
func (s *Requests) collectionToFill(
	ctx context.Context, who identity.Principal, ns namespace.Name, id string,
) (collection.Name, error) {
	if id == "" {
		return "", submitFailure([]selfservice.Failure{{
			Input: "", Code: selfservice.FailureCollection,
			Message: "The blueprint names no collection, so the server cannot make the unit." +
				" Ask its author to publish a version with the field collectionID.",
		}})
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

	denied := &CollectionDeniedError{Action: identity.ActionCollectionCreateUnit, Collection: "", missing: false}

	err = s.cfg.Authorizer.Authorize(ctx, who, identity.ActionCollectionRead, object)
	if err == nil {
		denied.Collection = name
	} else if !errors.Is(err, identity.ErrDenied) {
		return fmt.Errorf("authorize the read of the collection: %w", err)
	}

	return denied
}

// errNoCollection is one error for a deleted collection, for one of another
// namespace and for an ID that is not valid.
func errNoCollection() error {
	return &CollectionDeniedError{Action: identity.ActionCollectionCreateUnit, Collection: "", missing: true}
}
