package profile

import (
	"context"
	"errors"
	"fmt"

	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// namesLeftOut is the end of a refusal that names nothing of a stored profile.
const namesLeftOut = "this message leaves out names, because they need the action profile:read"

// refusalClasses returns the classes of a refused write whose text can name a
// part of a stored profile or another profile. The order is that of the answers
// of the API, so a hidden refusal keeps its status and its code.
func refusalClasses() []error {
	return []error{
		ErrProvider, ErrNeverStore, ErrFinal, ErrReference, ErrImportCycle, ErrInUse, ErrUnknownObject,
		ErrSchemaVersion, ErrLimit, ErrInvalid, ErrConflict,
	}
}

// hideNames returns the refusal err of a write on the profile id of ns for the
// caller. A caller with profile:read on the profile gets err. Any other caller gets
// a refusal of the same class that names no part of a stored document and no other
// profile. A check of profile:read that cannot answer hides the names too. An error
// that is no refusal stays as it is, because the API answers it with no text.
//
// Each refusal of a write calls it when its text can hold a name that the caller did
// not send.
func (s *Service) hideNames(ctx context.Context, a *Actor, ns namespace.Name, id ID, err error) error {
	hidden := withoutNames(err)
	if hidden == nil || s.requireProfile(ctx, a, ns, id, identity.ActionProfileRead) == nil {
		return err
	}

	return hidden
}

// hideRace returns the error err of the store for a create or a save of p. The store
// checks the reads again and answers ErrInvalid for a profile that is gone since the
// check of the service. That text has the ID of the profile, which a caller with no
// profile:read does not get. The text of any other refusal names only p.
func (s *Service) hideRace(ctx context.Context, a *Actor, p Profile, err error) error {
	if !errors.Is(err, ErrInvalid) {
		return err
	}

	return s.hideNames(ctx, a, p.Namespace, p.ID, err)
}

// withoutNames returns the refusal err with no name in its text, or nil when err is
// no refusal.
func withoutNames(err error) error {
	// First, because each of these three wraps a denial and has its own answer.
	if source, ok := errors.AsType[*SourceError](err); ok {
		return &SourceError{Path: "", err: source.err}
	}

	if errors.Is(err, ErrFlagChange) {
		return fmt.Errorf("%w and needs profile:manage: %s: %w", ErrFlagChange, namesLeftOut, identity.ErrDenied)
	}

	if _, ok := errors.AsType[*RoutingError](err); ok {
		return &RoutingError{Changes: nil, MissingIDs: nil}
	}

	for _, class := range refusalClasses() {
		if errors.Is(err, class) {
			return fmt.Errorf("%w: %s", class, namesLeftOut)
		}
	}

	return nil
}

// notRecorded returns the error for a refusal whose audit entry the fault stopped.
// It holds the refusal as text only, so the caller gets the fault and never a
// refusal with no entry. With no fault it returns the refusal.
func notRecorded(refusal, fault error) error {
	if fault == nil {
		return refusal
	}

	return fmt.Errorf("record the refusal (%s): %w", refusal.Error(), fault)
}
