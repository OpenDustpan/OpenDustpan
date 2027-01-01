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

// errCollectionGone marks the exact answer about a collection that the namespace
// does not have, so that the audit entry has the reason in each case.
var errCollectionGone = errors.New("the namespace does not have the collection of the blueprint")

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
// errors are a *selfservice.CheckError when the blueprint names no collection, and
// when ns does not have it and who can read each collection of ns. They are a
// *CollectionDeniedError for a missing action, and for a collection that ns does
// not have and that who could not read.
func (s *Requests) collectionToFill(
	ctx context.Context, who identity.Principal, ns namespace.Name, id string,
) (collection.Name, error) {
	if id == "" {
		return "", collectionFailure(
			"The blueprint names no collection, so the server cannot create the stack or workspace." +
				" Ask its author to publish a version with the field collectionID.",
		)
	}

	name, err := s.collectionName(ctx, ns, id)
	if err != nil && !errors.Is(err, collection.ErrNotFound) {
		return "", err
	}

	return name, s.allowUnitIn(ctx, who, ns, name, id)
}

// collectionName returns the name of the collection id of ns. It returns
// collection.ErrNotFound when ns does not have it.
func (s *Requests) collectionName(ctx context.Context, ns namespace.Name, id string) (collection.Name, error) {
	// Defense in depth: the document check refuses such an ID too. This check
	// stays so that a stored row that a restore wrote never reaches the port.
	if err := collection.ValidateCollectionID(id); err != nil {
		return "", fmt.Errorf("collection of the new unit: %w: %w", collection.ErrNotFound, err)
	}

	name, err := s.cfg.Collections.CollectionName(ctx, ns, id)
	if err != nil {
		return "", fmt.Errorf("read the collection of the new unit: %w", err)
	}

	return name, nil
}

// allowUnitIn checks that who can make a unit in the collection name of ns. The
// refusal names the collection only to a requester who can read it.
//
// An empty name is a collection that ns does not have. Then the object of the
// checks is the namespace, and the same two checks run as for a denial. So a
// requester who could not read the collection gets the same answer after the
// same work, and cannot tell that a collection exists. One who can read each
// collection of ns learns that it is gone.
func (s *Requests) allowUnitIn(
	ctx context.Context, who identity.Principal, ns namespace.Name, name collection.Name, id string,
) error {
	missing := name == ""

	object := selfservice.Object{
		Unit: identity.Object{}, Kind: selfservice.ObjectNamespace, Namespace: ns, Blueprint: "",
	}
	if !missing {
		object.Kind = selfservice.ObjectCollection
		object.Unit = identity.CollectionObject(ns, name.String()).WithCollectionID(id)
	}

	allowed, err := s.allows(ctx, who, identity.ActionCollectionCreateUnit, object)
	if err != nil || (allowed && !missing) {
		return err
	}

	readable, err := s.allows(ctx, who, identity.ActionCollectionRead, object)
	if err != nil {
		return err
	}

	if readable && missing {
		return fmt.Errorf("%w: %w", errCollectionGone, collectionFailure(
			"The namespace does not have the collection that the blueprint names."+
				" Ask the author of the blueprint to publish a version with another collectionID.",
		))
	}

	denied := &CollectionDeniedError{
		Action: identity.ActionCollectionCreateUnit, Collection: "", missing: missing,
	}
	if readable {
		denied.Collection = name
	}

	return denied
}

// allows reports whether who has action on object. A fault is an error and no
// denial.
func (s *Requests) allows(
	ctx context.Context, who identity.Principal, action identity.Action, object selfservice.Object,
) (bool, error) {
	err := s.cfg.Authorizer.Authorize(ctx, who, action, object)

	switch {
	case errors.Is(err, identity.ErrDenied):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("authorize %s on the collection of the new unit: %w", action, err)
	default:
		return true, nil
	}
}

func collectionFailure(message string) error {
	return submitFailure([]selfservice.Failure{{
		Input: "", Code: selfservice.FailureCollection, Message: message,
	}})
}
