package classificationstore

import (
	"errors"
	"fmt"

	"opendustpan.org/opendustpan/internal/store/codec"
	"opendustpan.org/opendustpan/pkg/principal"
)

// ErrStagedRow reports a row of a staged backup that the server would not have
// stored.
var ErrStagedRow = errors.New("staged classification data is not valid")

// StagedRuleQuery and StagedPrincipalQuery read what CheckStagedRule and
// PrincipalCheck check. Each %s is the table that its argument names: the
// rules, or the access tokens, the external principals and the principals, in the
// order of the text. An external principal whose principal has no row has a NULL
// kind.
const (
	StagedRuleQuery = "SELECT r.id, r.glob, r.existing_principals, r.owner_id, r.created_by, r.created_at_ms, " +
		"r.updated_at_ms, r.revision FROM %s AS r"
	StagedPrincipalQuery = "SELECT x.principal_id, p.subject, p.kind, p.source, p.created_at_ms, p.updated_at_ms, " +
		"p.break_glass, p.namespace_id, x.username, x.classification_rule_id, x.classified_at_ms, x.classified_by, " +
		"x.owner_id, (SELECT COUNT(*) FROM %s AS t WHERE t.principal_id = x.principal_id AND t.revoked_at_ms IS NULL) " +
		"FROM %s AS x LEFT JOIN %s AS p ON p.id = x.principal_id"
)

// Scan reads the columns of the current row of a query into dest.
type Scan func(dest ...any) error

// CheckStagedRule reads one row of StagedRuleQuery. It returns ErrStagedRow for
// a rule that is not valid.
//
// Defense in depth: a store checks each rule again when it reads it, and the
// table has checks. This check stays so that a bad row fails the restore, and
// does not stop the first sign-ins after it.
func CheckStagedRule(scan Scan) error {
	var row RuleRow

	err := scan(&row.ID, &row.Glob, &row.Existing, &row.OwnerID, &row.CreatedBy, &row.CreatedAtMs, &row.UpdatedAtMs,
		&row.Revision)
	if err != nil {
		return err
	}

	if _, err := ruleOf(row); err != nil {
		return fmt.Errorf("%w: rule %q: %w", ErrStagedRow, row.ID, err)
	}

	return nil
}

// stagedPrincipal holds the columns of a principal, which are NULL when the
// principal has no row.
type stagedPrincipal struct {
	subject, kind, source, namespaceID *string
	createdAtMs, updatedAtMs           *int64
	breakGlass                         *bool
}

// record returns the principal id, or ErrStagedRow when it has no row or belongs
// to a namespace.
func (p *stagedPrincipal) record(id string) (principal.Principal, error) {
	var out principal.Principal

	// The join gives NULL in each column of a principal with no row. The other
	// columns are never NULL in a table.
	if p.subject == nil || p.kind == nil || p.source == nil || p.createdAtMs == nil || p.updatedAtMs == nil ||
		p.breakGlass == nil {
		return out, fmt.Errorf("%w: principal %q has no row", ErrStagedRow, id)
	}

	if p.namespaceID != nil {
		return out, fmt.Errorf("%w: principal %q belongs to a namespace", ErrStagedRow, id)
	}

	out.ID, out.Subject, out.Kind = id, *p.subject, principal.Kind(*p.kind)
	out.Source, out.BreakGlass = principal.Source(*p.source), *p.breakGlass
	out.CreatedAt, out.UpdatedAt = codec.FromMillis(*p.createdAtMs), codec.FromMillis(*p.updatedAtMs)

	return out, nil
}

// PrincipalCheck checks the staged external principals of one restore.
type PrincipalCheck struct {
	// DevDataGoes reports that the data of the dev sign-in in the staged area
	// never becomes live: the live installation is a production installation, so
	// a strip removes the data or the swap refuses it. On a dev installation
	// nothing removes it.
	DevDataGoes bool
}

// Row reads one row of StagedPrincipalQuery. It returns ErrStagedRow for an
// external principal that is not valid: a principal with no row or of a
// namespace, a person, an agent or a break-glass account with a classification,
// an owner with no classification, a service principal with an access token that
// is not revoked, or a value of another form.
//
// It checks the form of one row only. It does not find a changed backup whose
// row is valid, for example a service principal that the API made and that has
// a classification that no sign-in gave. A removal of that classification makes
// the principal a person. The caller of a restore decides whether the backup is
// trusted.
//
// Defense in depth: a store checks each row again when it reads it. This check
// stays so that a row that is not valid fails the restore, and does not stop the
// sign-ins after it.
func (c PrincipalCheck) Row(scan Scan) error {
	var (
		row PrincipalRow
		p   stagedPrincipal
		id  string
		// tokens counts the access tokens that are not revoked.
		tokens int64
	)

	err := scan(&id, &p.subject, &p.kind, &p.source, &p.createdAtMs, &p.updatedAtMs, &p.breakGlass,
		&p.namespaceID, &row.Username, &row.RuleID, &row.ClassifiedAtMs, &row.ClassifiedBy, &row.OwnerID, &tokens)
	if err != nil {
		return err
	}

	row.HasAccount = true

	row.Record, err = p.record(id)
	if err != nil {
		return err
	}

	// A dev subject is not one of a sign-in provider, so principalOf refuses it.
	// A row with a username alone passes when the data goes, so that the strip
	// can report it. It gives no classification and no owner.
	if c.DevDataGoes && principal.IsDevSubject(row.Record.Subject) && row.usernameOnly() {
		return nil
	}

	if _, err = principalOf(row); err != nil {
		return fmt.Errorf("%w: principal %q: %w", ErrStagedRow, id, err)
	}

	// A classification revokes each token of the principal, also an expired one,
	// and the store gives an external service principal no new token.
	if row.Record.Kind != principal.KindPerson && tokens != 0 {
		return fmt.Errorf(
			"%w: service principal %q has %d access tokens that are not revoked", ErrStagedRow, id, tokens,
		)
	}

	return nil
}

// usernameOnly reports whether the row has no classification and no owner.
func (row PrincipalRow) usernameOnly() bool {
	return row.RuleID == "" && row.ClassifiedAtMs == 0 && row.ClassifiedBy == "" && row.OwnerID == ""
}
