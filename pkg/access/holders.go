package access

import (
	"context"
	"errors"
	"fmt"

	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/principal"
)

// holderWalk is one walk over the persons who hold an action on an object.
type holderWalk struct {
	action identity.Action
	object identity.Object
	visit  func(principal.Principal) (bool, error)
	// seen holds the ID of each principal that the walk decided.
	seen map[string]bool
}

// EachPersonWith calls visit for each person who can do action on obj through
// a stored grant, directly or as a member of a group. It gives each person
// once. It leaves out a disabled person and a principal that is not a person.
// It stops when visit returns false or an error, and returns that error.
//
// obj is the installation or a namespace, and ErrInvalid is the answer for
// each other object. The grants give the persons to ask about, and the
// Authorizer then decides about each one, so an ended grant, a confined grant
// and the reach of an installation grant count as they do for a call. The
// walk does not read the access limits, and a bootstrap administrator holds no
// stored grant.
func (s *Service) EachPersonWith(
	ctx context.Context, action identity.Action, obj identity.Object, visit func(principal.Principal) (bool, error),
) error {
	objects := []identity.Object{identity.ServerObject()}

	switch {
	case obj.IsServer():
	case obj.String() == identity.NamespaceObject(obj.Namespace()).String() && obj.Namespace() != "":
		objects = append(objects, obj)
	default:
		return fmt.Errorf("%w: list the persons with %s on %q", ErrInvalid, action, obj.String())
	}

	ids, err := s.authz.rolesWith(ctx, action)
	if err != nil {
		return err
	}

	roles := make(map[string]bool, len(ids))
	for _, id := range ids {
		roles[id] = true
	}

	w := &holderWalk{action: action, object: obj, visit: visit, seen: map[string]bool{}}

	for i := range objects {
		more, walkErr := s.walkGrants(ctx, w, objects[i], roles)
		if walkErr != nil || !more {
			return walkErr
		}
	}

	return nil
}

// walkGrants gives w the holders of the grants on obj with one of roles.
func (s *Service) walkGrants(
	ctx context.Context, w *holderWalk, obj identity.Object, roles map[string]bool,
) (bool, error) {
	q := GrantQuery{AfterSubject: "", AfterRole: "", Subject: "", Role: "", Limit: MaxLimit}

	for {
		listed, _, err := s.store.ListGrantsOn(ctx, obj, q)
		if err != nil {
			return false, fmt.Errorf("list grants on %q: %w", obj.String(), err)
		}

		for i := range listed {
			if !roles[listed[i].Grant.Role] {
				continue
			}

			more, err := s.walkSubject(ctx, w, listed[i].Grant.Subject)
			if err != nil || !more {
				return false, err
			}
		}

		if len(listed) < MaxLimit {
			return true, nil
		}

		last := listed[len(listed)-1].Grant
		q.AfterSubject, q.AfterRole = last.Subject.String(), last.Role
	}
}

// walkSubject gives w the principal of subject, or each member of its group.
// A record that ended after the read of the grant holds nothing.
func (s *Service) walkSubject(ctx context.Context, w *holderWalk, subject Subject) (bool, error) {
	if subject.Kind == SubjectGroup {
		return s.walkMembers(ctx, w, subject.ID)
	}

	p, err := s.directory.GetPrincipal(ctx, subject.ID)
	if errors.Is(err, principal.ErrNotFound) {
		return true, nil
	}

	if err != nil {
		return false, fmt.Errorf("read principal %q: %w", subject.ID, err)
	}

	return s.walkPerson(ctx, w, p)
}

// walkMembers gives w each member of the group with the ID groupID.
func (s *Service) walkMembers(ctx context.Context, w *holderWalk, groupID string) (bool, error) {
	q := principal.Query{After: "", Low: "", High: "", Limit: principal.MaxLimit, InstallationOnly: false}

	for {
		members, _, err := s.directory.ListMembers(ctx, groupID, q)
		if errors.Is(err, principal.ErrNotFound) {
			return true, nil
		}

		if err != nil {
			return false, fmt.Errorf("list members of group %q: %w", groupID, err)
		}

		for i := range members {
			more, err := s.walkPerson(ctx, w, members[i].Principal)
			if err != nil || !more {
				return false, err
			}
		}

		if len(members) < principal.MaxLimit {
			return true, nil
		}

		q.After = members[len(members)-1].Principal.Subject
	}
}

// walkPerson visits p when p is a person who can do the action of w. The
// Authorizer decides, so a suspended membership gives nothing.
func (s *Service) walkPerson(ctx context.Context, w *holderWalk, p principal.Principal) (bool, error) {
	if w.seen[p.ID] || p.Kind != principal.KindPerson || !p.DisabledAt.IsZero() {
		return true, nil
	}

	w.seen[p.ID] = true

	var caller identity.Principal

	caller.Subject, caller.Kind, caller.Credential = p.Subject, identity.KindPerson, identity.CredentialSession

	err := s.authz.Authorize(ctx, caller, w.action, w.object)
	if errors.Is(err, identity.ErrDenied) {
		return true, nil
	}

	if err != nil {
		return false, fmt.Errorf("decide %s on %q: %w", w.action, w.object.String(), err)
	}

	return w.visit(p)
}
