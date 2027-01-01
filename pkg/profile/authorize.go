package profile

import (
	"context"
	"errors"
	"fmt"

	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// ObjectOf returns the authorization object of the profile id in ns:
// profile/<namespace>/<prf-ID>. A grant on it follows the ID, so a rename
// keeps the grant. It returns ErrInvalid for an ID that is not a profile ID.
func ObjectOf(ns namespace.Name, id ID) (identity.Object, error) {
	obj, err := identity.ProfileObject(ns, string(id))
	if err != nil {
		return identity.Object{}, fmt.Errorf("%w: %w", ErrInvalid, err)
	}

	return obj, nil
}

// Object returns the object that a route on the profile ref of ns
// authorizes: the object of the live profile, and the namespace when no live
// profile has the name or the ID. So a caller with no access gets the same
// refusal whether the profile exists or not, and a caller that may read the
// namespace gets not found. It checks no action: the caller authorizes the
// object. It returns the store errors.
func (s *Service) Object(ctx context.Context, ns namespace.Name, ref Ref) (identity.Object, error) {
	p, err := s.store.Get(ctx, ns, ref)
	if errors.Is(err, ErrNotFound) {
		return identity.NamespaceObject(ns), nil
	}

	if err != nil {
		return identity.Object{}, fmt.Errorf("get profile %s: %w", ref, err)
	}

	return ObjectOf(ns, p.ID)
}

// SessionObject returns the object that a read of the open session id of
// ns authorizes for the caller p: the object of the root profile of the
// session, and the namespace when p has no live session with the ID. It
// checks no action: the caller authorizes the object.
func (s *Service) SessionObject(
	ctx context.Context, p identity.Principal, ns namespace.Name, id string,
) (identity.Object, error) {
	root, ok, err := s.sessionRoot(ctx, p, ns, id)
	if err != nil {
		return identity.Object{}, err
	}

	if !ok {
		return identity.NamespaceObject(ns), nil
	}

	return ObjectOf(ns, root)
}

// sessionRoot returns the root profile of the live open session id of ns
// that p owns, and false when there is none. A failed read answers its error:
// a check of the namespace in its place could deny a caller whose grant is on
// the profile only, and the denial ends the session.
func (s *Service) sessionRoot(
	ctx context.Context, p identity.Principal, ns namespace.Name, id string,
) (ID, bool, error) {
	// An ID that is not a session ID names no session. The read of the session
	// refuses it after the check of the namespace.
	sid, idErr := ParseSessionID(id)
	if errors.Is(idErr, ErrInvalid) || p.Subject == "" {
		return "", false, nil
	}

	if idErr != nil {
		return "", false, idErr
	}

	sess, err := s.sessions.Get(ctx, ns, sid, PrincipalOwner(p.Subject), s.now().UTC())
	if errors.Is(err, ErrNotFound) {
		return "", false, nil
	}

	if err != nil {
		return "", false, fmt.Errorf("read open session: %w", err)
	}

	return sess.Root(), true, nil
}

// requireOn checks action on obj.
func (s *Service) requireOn(ctx context.Context, a *Actor, obj identity.Object, action identity.Action) error {
	return authorizeOn(ctx, s.authz, a, obj, action)
}

// authorizeOn asks authz for action on obj.
func authorizeOn(
	ctx context.Context, authz identity.Authorizer, a *Actor, obj identity.Object, action identity.Action,
) error {
	if err := authz.Authorize(ctx, a.Principal, action, obj); err != nil {
		return fmt.Errorf("authorize %s: %w", action, err)
	}

	return nil
}

// quiet is an authorizer whose "no" gets no record. It is only for a question
// that refuses nothing.
type quiet struct {
	identity.Authorizer
}

// Authorize implements identity.Authorizer with a probe.
func (q quiet) Authorize(
	ctx context.Context, p identity.Principal, action identity.Action, obj identity.Object,
) error {
	return identity.Probe(ctx, q.Authorizer, p, action, obj)
}

// requireOpen checks profile:open on the profile id of ns.
func (s *Service) requireOpen(ctx context.Context, a *Actor, ns namespace.Name, id ID) error {
	obj, err := ObjectOf(ns, id)
	if err != nil {
		return err
	}

	return s.requireOn(ctx, a, obj, identity.ActionProfileOpen)
}

// requireProfile checks action on the profile id of ns.
func (s *Service) requireProfile(
	ctx context.Context, a *Actor, ns namespace.Name, id ID, action identity.Action,
) error {
	obj, err := ObjectOf(ns, id)
	if err != nil {
		return err
	}

	return s.requireOn(ctx, a, obj, action)
}

// findAuthorized reads the live profile that t names and checks action on it. A
// profile that does not exist checks action on the namespace first, so a
// caller with no access gets the refusal and learns nothing.
//
// Defense in depth: the route checks the action on the same object before
// the handler runs. This check stays at the point of use so that a new
// caller of the service cannot skip it, and it does not rely on the route.
func (s *Service) findAuthorized(ctx context.Context, a *Actor, t Target, action identity.Action) (Profile, error) {
	return s.findBy(ctx, s.authz, a, t, action)
}

// findBy is findAuthorized with the authorizer that it asks.
func (s *Service) findBy(
	ctx context.Context, authz identity.Authorizer, a *Actor, t Target, action identity.Action,
) (Profile, error) {
	p, err := s.store.Get(ctx, t.Namespace, t.Ref)
	if errors.Is(err, ErrNotFound) {
		if authErr := authorizeOn(ctx, authz, a, identity.NamespaceObject(t.Namespace), action); authErr != nil {
			return Profile{}, authErr
		}
	}

	if err != nil {
		return Profile{}, fmt.Errorf("get profile %s: %w", t.Ref, err)
	}

	obj, err := ObjectOf(t.Namespace, p.ID)
	if err != nil {
		return Profile{}, err
	}

	if err := authorizeOn(ctx, authz, a, obj, action); err != nil {
		return Profile{}, err
	}

	return p, nil
}
