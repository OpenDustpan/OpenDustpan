// Package classificationstore holds what the SQLite and PostgreSQL adapters of
// serviceclass.Store share: the form of a stored row and the steps of each write
// inside its transaction. A row is untrusted when it is read, because a backup, a
// restore or another version of the server can have written it.
package classificationstore

import (
	"fmt"

	"opendustpan.org/opendustpan/internal/serviceclass"
	"opendustpan.org/opendustpan/internal/store/codec"
	"opendustpan.org/opendustpan/pkg/principal"
)

// RuleRow is a rule as the database holds it.
type RuleRow struct {
	ID          string
	Glob        string
	Existing    string
	OwnerID     string
	CreatedBy   string
	CreatedAtMs int64
	UpdatedAtMs int64
	Revision    int64
}

// rowOf returns the row of r.
func rowOf(r serviceclass.Rule) RuleRow {
	f := r.Fields()

	return RuleRow{
		ID: string(f.ID), Glob: f.Glob.String(), Existing: string(f.Existing), OwnerID: f.OwnerID,
		CreatedBy:   f.CreatedBy,
		CreatedAtMs: codec.Millis(f.CreatedAt), UpdatedAtMs: codec.Millis(f.UpdatedAt), Revision: f.Revision,
	}
}

// ruleOf returns the rule of a stored row, or serviceclass.ErrRulesUnread when
// the row does not pass the checks of a new rule.
func ruleOf(row RuleRow) (serviceclass.Rule, error) {
	glob, err := serviceclass.NewGlob(row.Glob)
	if err != nil {
		return serviceclass.Rule{}, fmt.Errorf("%w: %w", serviceclass.ErrRulesUnread, err)
	}

	r, err := serviceclass.StoredRule(serviceclass.RuleFields{
		CreatedAt: codec.FromOptionalMillis(row.CreatedAtMs), UpdatedAt: codec.FromOptionalMillis(row.UpdatedAtMs),
		Glob: glob,
		ID:   serviceclass.RuleID(row.ID), OwnerID: row.OwnerID, CreatedBy: row.CreatedBy,
		Existing: serviceclass.ExistingPrincipals(row.Existing), Revision: row.Revision,
	})
	if err != nil {
		return serviceclass.Rule{}, fmt.Errorf("%w: %w", serviceclass.ErrRulesUnread, err)
	}

	return r, nil
}

// PrincipalRow is a principal of the installation with its external values as
// the database holds them. HasAccount reports whether the principal has a row
// of external values: without one, the values are zero.
type PrincipalRow struct {
	Record         principal.Principal
	Username       string
	RuleID         string
	ClassifiedBy   string
	OwnerID        string
	ClassifiedAtMs int64
	SignedIn       bool
	TempAdmin      bool
	HasAccount     bool
}

// principalOf returns the external principal of a stored row. It returns
// serviceclass.ErrPrincipalUnread for values that are not valid, for example a
// person with a classification.
func principalOf(row PrincipalRow) (serviceclass.Principal, error) {
	var none serviceclass.Principal

	// Defense in depth: the table refuses an empty username. This check stays so
	// that a restored row never makes a known account a new one.
	if row.HasAccount && row.Username == "" {
		return none, fmt.Errorf("%w: the username is empty", serviceclass.ErrPrincipalUnread)
	}

	c, err := serviceclass.StoredClassification(
		serviceclass.RuleID(row.RuleID), codec.FromOptionalMillis(row.ClassifiedAtMs), row.ClassifiedBy,
	)
	if err != nil {
		return none, fmt.Errorf("%w: %w", serviceclass.ErrPrincipalUnread, err)
	}

	p, err := serviceclass.NewPrincipal(serviceclass.Fields{
		Record: row.Record, Classification: c, Username: row.Username, OwnerID: row.OwnerID, SignedIn: row.SignedIn,
	})
	if err != nil {
		return none, fmt.Errorf("%w: %w", serviceclass.ErrPrincipalUnread, err)
	}

	return p, nil
}

// external reports whether an account of a sign-in provider has the principal
// of row. A principal with a row of external values counts too, whatever its
// subject is, so that values that are not valid are never left out.
func (row PrincipalRow) external() bool {
	kind := row.Record.Kind == principal.KindPerson || row.Record.Kind == principal.KindService

	return row.HasAccount || (kind && !row.Record.BreakGlass && row.Record.Source != principal.SourceBuiltin &&
		serviceclass.IsExternalSubject(row.Record.Subject))
}

// classifiable returns serviceclass.ErrNotClassifiable for a principal that no
// rule may change.
func (row PrincipalRow) classifiable() error {
	// Defense in depth: SignInPrincipal of the principal service refuses these
	// accounts, NewPrincipal refuses a break-glass account, and the statement
	// that changes the kind leaves them alone. This check stays so that the store
	// refuses the sign-in before a decision, whatever the caller is.
	switch {
	case row.Record.BreakGlass:
		return fmt.Errorf("%w: it is a break-glass account", serviceclass.ErrNotClassifiable)
	case row.TempAdmin:
		return fmt.Errorf("%w: it is a temporary administrator", serviceclass.ErrNotClassifiable)
	default:
		return nil
	}
}
