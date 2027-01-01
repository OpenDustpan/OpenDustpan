package profileattachsvc

import (
	"context"
	"errors"
	"fmt"

	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/profile"
)

// CoversUnit reports whether a job of the unit needs a location approval.
// It does not expose the identities of the attachments.
func (s *Service) CoversUnit(ctx context.Context, unit identity.Object) (bool, error) {
	atts, err := s.cfg.Attachments.AttachmentsFor(ctx, unit)
	if err != nil {
		return false, fmt.Errorf("profile attachments of the unit: %w", err)
	}

	return len(atts) != 0, nil
}

// LocationChecks are the checks of the caller for CheckLocation.
type LocationChecks struct {
	// Must checks an action that the change needs. It records each refusal.
	Must Check
	// May asks whether the caller holds an action. It records no refusal,
	// because the change can still pass, or the answer only chooses the text.
	May Check
	// First says that the unit has no location yet.
	First bool
}

// LocationDeniedError refuses a change of the code location of a unit that a
// profile covers. It wraps the denial of the missing action.
type LocationDeniedError struct {
	// Profile is the name of the first profile that the caller lacks an action
	// on, or empty when the caller may not read that profile.
	Profile profile.Name
	err     error
}

// Error says what the caller needs. It names the profile only when the caller may
// read it.
func (e *LocationDeniedError) Error() string {
	const actions = "you need the actions profile:attach and profile:open"

	if e.Profile == "" {
		return actions + " on each profile that covers this unit to change its code location"
	}

	return actions + " on the profile " + string(e.Profile) + " and profile:open on each profile that it imports" +
		" to change the code location of this unit"
}

// Unwrap returns the denial.
func (e *LocationDeniedError) Unwrap() error { return e.err }

// CheckLocation checks that the caller may give the profiles of unit to the code
// of another location, with the checks of an attach of each profile that covers
// the unit now. It returns the IDs of these attachments: the write of the location
// must refuse other ones. No attachment gives an empty list and no check.
//
// checks.First says that the unit has no location yet. For an attachment on the
// collection of the unit, collection:create-unit on the collection is then
// enough: such a caller can make a unit in the collection with any location.
//
// A profile that does not exist, or that reads a profile it cannot find, needs the
// actions on the whole namespace. It returns *LocationDeniedError for a refusal,
// profile.ErrInvalid for a stored attachment that fails its checks, and
// profile.ErrUnknownObject for a unit that is not live.
func (s *Service) CheckLocation(
	ctx context.Context, checks LocationChecks, unit identity.Object,
) ([]string, error) {
	atts, err := s.cfg.Attachments.AttachmentsFor(ctx, unit)
	if err != nil {
		return nil, fmt.Errorf("profile attachments of the unit: %w", err)
	}

	ids := make([]string, 0, len(atts))

	for i := range atts {
		att := &atts[i]
		ids = append(ids, string(att.ID()))

		if checks.First && att.Object().IsCollection() {
			may := checks.May(ctx, identity.ActionCollectionCreateUnit, att.Object())
			if may == nil {
				continue
			}

			if !errors.Is(may, identity.ErrDenied) {
				return nil, may
			}
		}

		if err := s.checkLocationProfile(ctx, checks, unit.Namespace(), att); err != nil {
			return nil, err
		}
	}

	return ids, nil
}

// checkLocationProfile checks the actions of an attach on the profile of att and
// on each profile that it reads.
func (s *Service) checkLocationProfile(
	ctx context.Context, checks LocationChecks, ns namespace.Name, att *profile.Attachment,
) error {
	p, err := s.cfg.Profiles.Get(ctx, ns, profile.RefByID(att.Profile()))
	if err != nil {
		return checkUnreadable(ctx, checks, ns, fmt.Errorf("get profile %s: %w", att.Profile(), err))
	}

	named := func(ctx context.Context, action identity.Action, obj identity.Object) error {
		return checks.must(ctx, action, obj, p)
	}

	if denied := onProfile(ctx, named, p, identity.ActionProfileAttach, identity.ActionProfileOpen); denied != nil {
		return denied
	}

	err = s.checkReads(ctx, named, p, att.Tag())
	if err == nil || errors.Is(err, identity.ErrDenied) {
		return err
	}

	return checkUnreadable(ctx, checks, ns, err)
}

// checkUnreadable needs the actions of an attach on the whole namespace when err
// says that the server cannot tell which profiles the unit gets. Any other error
// is the answer.
func checkUnreadable(ctx context.Context, checks LocationChecks, ns namespace.Name, err error) error {
	if !errors.Is(err, profile.ErrNotFound) && !errors.Is(err, profile.ErrInvalid) &&
		!errors.Is(err, profile.ErrReference) {
		return err
	}

	var none profile.Profile

	for _, action := range []identity.Action{identity.ActionProfileAttach, identity.ActionProfileOpen} {
		if denied := checks.must(ctx, action, identity.NamespaceObject(ns), none); denied != nil {
			return denied
		}
	}

	return nil
}

// must runs the check Must and turns a refusal into a *LocationDeniedError. The
// error names the profile p only when the caller may read it.
func (c LocationChecks) must(
	ctx context.Context,
	action identity.Action,
	obj identity.Object,
	p profile.Profile,
) error {
	err := c.Must(ctx, action, obj)
	if err == nil || !errors.Is(err, identity.ErrDenied) {
		return err
	}

	denied := &LocationDeniedError{Profile: "", err: err}
	if p.ID == "" {
		return denied
	}

	seen, objErr := profile.ObjectOf(p.Namespace, p.ID)
	if objErr == nil && c.May(ctx, identity.ActionProfileRead, seen) == nil {
		denied.Profile = p.Name
	}

	return denied
}
