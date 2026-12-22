package access

import (
	"context"
	"fmt"
	"slices"

	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// HoldsGrantIn reports whether p holds a current grant that applies to the
// namespace ns: a grant on ns, a grant on an object in ns, or a grant on the
// installation that gives an action on ns. A grant counts when p holds it
// directly or through a group. An administrator holds every action, so the
// answer is true. A guest, a principal with no record and the service principal
// of a namespace hold no stored grant, so the answer is false.
//
// The answer tells which audit log gets the entry of a refusal. It never allows
// an action. A failed read returns the error and false.
func (a *Authorizer) HoldsGrantIn(ctx context.Context, p identity.Principal, ns namespace.Name) (bool, error) {
	// The authorizer denies a reserved subject before the administrator shortcut,
	// so it holds nothing here too.
	if identity.IsNamespaceServiceSubject(p.Subject) {
		return false, nil
	}

	if p.Admin {
		return true, nil
	}

	subjects, err := a.subjectsOf(ctx, p)
	if err != nil {
		return false, err
	}

	for chunk := range slices.Chunk(subjects, MaxLimit) {
		held, chunkErr := a.anyGrantInside(ctx, chunk, ns)
		if chunkErr != nil || held {
			return held, chunkErr
		}
	}

	// A grant on the installation applies to ns only when its role and the
	// settings of the installation give an action there.
	found, err := a.Explain(ctx, p, identity.NamespaceObject(ns))
	if err != nil {
		return false, err
	}

	return len(found.Grants) > 0, nil
}

// anyGrantInside reports whether one of subjects holds a current grant on ns or
// on an object in ns.
func (a *Authorizer) anyGrantInside(ctx context.Context, subjects []Subject, ns namespace.Name) (bool, error) {
	grants, err := a.store.GrantsOfSubjects(ctx, subjects)
	if err != nil {
		return false, fmt.Errorf("read grants: %w", err)
	}

	// Defense in depth: the sweep ends an expired grant and the store refuses a
	// grant outside the namespace of its holder; these checks stay so that a row
	// that they missed does not count.
	grants, err = a.confineGrants(ctx, liveGrants(grants, a.clock()))
	if err != nil {
		return false, err
	}

	return slices.ContainsFunc(grants, func(g Grant) bool { return g.Object.Namespace() == ns }), nil
}
