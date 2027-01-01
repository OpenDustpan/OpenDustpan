package gate

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// ListObjects returns the scope of inner. For an action on namespaces it leaves
// out each namespace whose access limits refuse p the action, as Authorize does.
// The scope of another action stays as it is: a limit can depend on the unit, so
// only a question for each object gives its answer. A limit that the server cannot
// read fails the whole list.
func (a limitedAuthorizer) ListObjects(
	ctx context.Context, p identity.Principal, action identity.Action,
) (identity.Scope, error) {
	scope, err := a.inner.ListObjects(ctx, p, action)
	if err != nil {
		return identity.Scope{}, fmt.Errorf("grants: %w", err)
	}

	if !onNamespaces(action) || a.svc.noLimits(ctx) {
		return scope, nil
	}

	names, err := a.svc.namespacesOf(ctx, scope)
	if err != nil {
		return identity.Scope{}, err
	}

	refused := make([]namespace.Name, 0, len(names))

	for _, ns := range names {
		err := a.svc.ProbeLimits(ctx, p, action, identity.NamespaceObject(ns))

		switch {
		case errors.Is(err, identity.ErrDenied):
			refused = append(refused, ns)
		case err != nil:
			return identity.Scope{}, err
		default:
		}
	}

	return scope.LeaveOut(refused...), nil
}

// onNamespaces reports whether the object of action is a namespace.
func onNamespaces(action identity.Action) bool {
	return strings.HasPrefix(string(action), "namespace:")
}

// namespacesOf returns the namespaces that scope covers: the named ones, or every
// namespace of the installation for a scope of every object.
func (s *Service) namespacesOf(ctx context.Context, scope identity.Scope) ([]namespace.Name, error) {
	if _, every := scope.EveryObjectExcept(); every {
		names, err := s.namespaces(ctx)
		if err != nil {
			return nil, fmt.Errorf("the namespaces of the access limits: %w", err)
		}

		return names, nil
	}

	names := make([]namespace.Name, 0, len(scope.Namespaces))
	for i := range scope.Namespaces {
		names = append(names, scope.Namespaces[i].Namespace())
	}

	return names, nil
}
