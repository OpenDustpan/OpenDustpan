package access

import (
	"errors"
	"fmt"

	"opendustpan.org/opendustpan/pkg/principal"
)

// ErrGrantOutOfPurpose reports a grant to a housekeeping principal of a role
// that its purpose does not hold. An error with this sentinel is a
// *OutOfPurposeError.
var ErrGrantOutOfPurpose = errors.New("the role is not a role of the purpose of the housekeeping principal")

// OutOfPurposeError is the refusal of a grant to a housekeeping principal of
// a role that its purpose does not hold. Purpose is the name of the purpose,
// and Role the ID of the role of the refused grant.
type OutOfPurposeError struct {
	Purpose string
	Role    string
}

// Error implements error.
func (e *OutOfPurposeError) Error() string {
	return fmt.Sprintf("%s: the purpose %s does not hold the role %q", ErrGrantOutOfPurpose.Error(), e.Purpose, e.Role)
}

// Unwrap lets errors.Is match ErrGrantOutOfPurpose.
func (e *OutOfPurposeError) Unwrap() error { return ErrGrantOutOfPurpose }

// refuseHousekeepingRole refuses a grant of role to the principal p when p is
// a housekeeping principal, or looks like one, and the role is not a role of
// its purpose. The roles of a purpose are the rows of its purpose: its role on
// the installation and its role on each namespace. The object does not
// matter. A row that looks like a housekeeping principal and is not the
// built-in row of one purpose takes no grant: ErrInvalid, wrapped with
// principal.ErrReservedSubject. Each other principal passes.
func refuseHousekeepingRole(p principal.Principal, role Role) error {
	if !principal.IsHousekeepingPrincipal(p.ID, p.Subject, p.Source) {
		return nil
	}

	for _, purpose := range principal.HousekeepingPurposes() {
		if p.ID != purpose.ID() || !principal.IsBuiltinHousekeeping(p) {
			continue
		}

		if role.ID != "" && (role.ID == purpose.InstallationRole() || role.ID == purpose.NamespaceRole()) {
			return nil
		}

		return &OutOfPurposeError{Purpose: purpose.Name(), Role: role.ID}
	}

	return fmt.Errorf("%w: %q is not the built-in principal of a housekeeping purpose and takes no grant: %w",
		ErrInvalid, p.ID, principal.ErrReservedSubject)
}

// confineHousekeepingGrants keeps, for a caller with the subject of a
// housekeeping principal, only the direct grants to the principal of its
// purpose of a role of that purpose. A caller with the reserved prefix and no
// purpose keeps no grant. The grants of every other caller stay as they are.
//
// Defense in depth: the access service refuses a grant out of the purpose,
// and the principal service refuses a group membership of a housekeeping
// principal. This check stays so that a row of a restore, of another version
// or of a direct write of the database gives a housekeeping principal no
// action outside its purpose.
func confineHousekeepingGrants(subject string, grants []Grant) []Grant {
	if !principal.IsHousekeepingSubject(subject) {
		return grants
	}

	out := make([]Grant, 0, len(grants))

	for _, purpose := range principal.HousekeepingPurposes() {
		if purpose.Subject() != subject {
			continue
		}

		for i := range grants {
			g := grants[i]
			if g.Subject.Kind != SubjectPrincipal || g.Subject.ID != purpose.ID() || g.Role == "" {
				continue
			}

			if g.Role == purpose.InstallationRole() || g.Role == purpose.NamespaceRole() {
				out = append(out, g)
			}
		}
	}

	return out
}
