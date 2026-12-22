package dustpan

import (
	"context"
	"errors"
	"fmt"

	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/tempadmin"
)

// personsWith lists the persons who can do an action through a stored grant.
// The access service meets it.
type personsWith interface {
	EachPersonWith(
		ctx context.Context, action identity.Action, obj identity.Object,
		visit func(principal.Principal) (bool, error),
	) error
}

// tempAdminLookup finds the record of a temporary administrator. The
// temporary administrator store of the server meets it.
type tempAdminLookup interface {
	GetTempAdmin(ctx context.Context, principalID string) (tempadmin.TempAdmin, error)
}

// gateManagers gives the persons who can manage the gates.
type gateManagers struct {
	// persons is nil for a store that keeps no grants: no person is a manager
	// then, and the caller decides.
	persons  personsWith
	subjects gate.SubjectSource
	// temporary is nil for a store that keeps no temporary administrators.
	temporary tempAdminLookup
}

var _ gate.ManagerSource = gateManagers{persons: nil, subjects: nil, temporary: nil}

// newGateManagers returns the managers of the store of cfg. grants is nil for a
// store that keeps no grants.
func newGateManagers(cfg *settings, grants *access.Service) gateManagers {
	m := gateManagers{persons: nil, subjects: principalSubjects{principals: principalStoreOf(cfg)}, temporary: nil}

	if grants != nil {
		m.persons = grants
	}

	if store, ok := cfg.namespaceStore.(tempAdminLookup); ok {
		m.temporary = store
	}

	return m
}

// EachManager implements gate.ManagerSource.
func (m gateManagers) EachManager(
	ctx context.Context, caller identity.Principal, action identity.Action, obj identity.Object,
	visit func(gate.Subject) (bool, error),
) error {
	found := false

	if m.persons != nil {
		err := m.persons.EachPersonWith(ctx, action, obj, func(p principal.Principal) (bool, error) {
			subject, ok, err := m.manager(ctx, p)
			if err != nil || !ok {
				return err == nil, err
			}

			found = true

			return visit(subject)
		})
		if err != nil {
			return fmt.Errorf("persons with %s: %w", action, err)
		}
	}

	if found {
		return nil
	}

	subject, err := m.subjects.Subject(ctx, caller)
	if err != nil {
		return fmt.Errorf("subject of the caller: %w", err)
	}

	if subject.BreakGlassAccount {
		return nil
	}

	temporary, err := m.isTemporary(ctx, subject.PrincipalID)
	if err != nil {
		return err
	}

	if temporary {
		return gate.ErrNoLastingManager
	}

	_, err = visit(subject)

	return err
}

// manager returns the subject of p with a session, and false when p does not
// count: a break-glass account or a temporary administrator.
func (m gateManagers) manager(ctx context.Context, p principal.Principal) (gate.Subject, bool, error) {
	var none gate.Subject

	temporary, err := m.isTemporary(ctx, p.ID)
	if err != nil || temporary {
		return none, false, err
	}

	var person identity.Principal

	person.Subject, person.Kind, person.Credential = p.Subject, identity.KindPerson, identity.CredentialSession

	subject, err := m.subjects.Subject(ctx, person)
	if err != nil {
		return none, false, err
	}

	return subject, !subject.BreakGlassAccount, nil
}

// isTemporary reports whether the principal id is a temporary administrator. A
// caller with no principal record has no id and is none.
func (m gateManagers) isTemporary(ctx context.Context, id string) (bool, error) {
	if m.temporary == nil || id == "" {
		return false, nil
	}

	_, err := m.temporary.GetTempAdmin(ctx, id)
	if errors.Is(err, tempadmin.ErrNotFound) {
		return false, nil
	}

	if err != nil {
		return false, fmt.Errorf("temporary administrator %q: %w", id, err)
	}

	return true, nil
}
