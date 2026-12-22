// Package classificationstore holds what the SQLite and PostgreSQL adapters
// of principal.ClassificationStore share: the form of a stored row and the
// steps of each write inside its transaction. A row is untrusted when it is
// read, because a backup, a restore or another version of the server can have
// written it.
package classificationstore

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"time"

	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
)

// ErrCorrupt reports a stored row that does not pass the checks of its type.
var ErrCorrupt = errors.New("stored classification data is not valid")

// matcherDoc is the JSON of the matcher column. Text is the glob, the name of
// the claim or the stable ID of the LDAP entry. Values belongs to a claim.
type matcherDoc struct {
	Text   string   `json:"text"`
	Values []string `json:"values,omitempty"`
}

// RuleRow is a rule as the database holds it. Namespace is the name of the
// namespace of the rule, and empty for the installation.
type RuleRow struct {
	ID          string
	Namespace   string
	Kind        string
	Matcher     string
	Existing    string
	OwnerID     string
	CreatedBy   string
	CreatedAtMs int64
	UpdatedAtMs int64
	Revision    int64
}

// RowOf returns the row of r.
func RowOf(r principal.ClassificationRule) (RuleRow, error) {
	f := r.Fields()

	doc, err := json.Marshal(matcherDoc{Text: f.Matcher.Text(), Values: f.Matcher.Values()})
	if err != nil {
		return RuleRow{}, fmt.Errorf("encode the matcher: %w", err)
	}

	return RuleRow{
		ID: string(f.ID), Namespace: f.Scope.Namespace().String(), Kind: string(f.Matcher.Kind()),
		Matcher: string(doc), Existing: string(f.Existing), OwnerID: f.OwnerID, CreatedBy: f.CreatedBy,
		CreatedAtMs: f.CreatedAt.UnixMilli(), UpdatedAtMs: f.UpdatedAt.UnixMilli(), Revision: f.Revision,
	}, nil
}

// Rule returns the rule of a stored row, or ErrCorrupt when the row does not
// pass the checks of a new rule.
func Rule(row RuleRow) (principal.ClassificationRule, error) {
	var none principal.ClassificationRule

	matcher, err := decodeMatcher(row.Kind, row.Matcher)
	if err != nil {
		return none, corruptRule(row.ID, err)
	}

	scope := principal.InstallationScope()
	if row.Namespace != "" {
		scope, err = principal.NamespaceScope(namespace.Name(row.Namespace))
		if err != nil {
			return none, corruptRule(row.ID, err)
		}
	}

	r, err := principal.NewClassificationRule(principal.ClassificationRuleFields{
		CreatedAt: time.UnixMilli(row.CreatedAtMs), UpdatedAt: time.UnixMilli(row.UpdatedAtMs), Matcher: matcher,
		Scope: scope, ID: principal.ClassificationRuleID(row.ID), OwnerID: row.OwnerID, CreatedBy: row.CreatedBy,
		Existing: principal.ExistingPrincipals(row.Existing), Revision: row.Revision,
	})
	if err != nil {
		return none, corruptRule(row.ID, err)
	}

	return r, nil
}

func corruptRule(id string, err error) error {
	return fmt.Errorf("%w: rule %q: %w", ErrCorrupt, id, err)
}

// decodeMatcher reads the JSON that RowOf wrote, through the constructor of
// the kind. It refuses a field that it does not know, text after the document,
// and values for a kind that has none.
func decodeMatcher(kind, text string) (principal.Matcher, error) {
	var (
		none principal.Matcher
		doc  matcherDoc
	)

	dec := json.NewDecoder(bytes.NewReader([]byte(text)))
	dec.DisallowUnknownFields()

	if err := dec.Decode(&doc); err != nil {
		return none, fmt.Errorf("matcher: %w", err)
	}

	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return none, fmt.Errorf("%w: text after the matcher", ErrCorrupt)
	}

	k := principal.MatcherKind(kind)
	if k == principal.MatcherClaim {
		return principal.ClaimMatcher(doc.Text, doc.Values)
	}

	if doc.Values != nil {
		return none, fmt.Errorf("%w: a matcher of the kind %q has no values", ErrCorrupt, kind)
	}

	if k == principal.MatcherGlob {
		return principal.GlobMatcher(doc.Text)
	}

	return principal.LDAPMatcher(k, doc.Text)
}

// ExternalRow is the principal of an external account as the database holds
// it.
type ExternalRow struct {
	Principal      principal.Principal
	ExternalSource string
	ExternalID     string
	Username       string
	RuleID         string
	ClassifiedBy   string
	OwnerID        string
	ClassifiedAtMs int64
}

// External returns the principal of a stored row. It returns ErrCorrupt for a
// row with a key, a username, a classification or an owner that is not valid,
// for a classified principal that is not a service principal, and for a
// principal that no external account can have.
func External(row ExternalRow) (principal.ExternalPrincipal, error) {
	var none principal.ExternalPrincipal

	key, err := principal.NewExternalKey(row.ExternalSource, row.ExternalID)
	if err != nil {
		return none, corruptExternal(row.Principal.ID, err)
	}

	var at time.Time
	if row.ClassifiedAtMs != 0 {
		at = time.UnixMilli(row.ClassifiedAtMs)
	}

	c, err := principal.StoredClassification(principal.ClassificationRuleID(row.RuleID), at, row.ClassifiedBy)
	if err != nil {
		return none, corruptExternal(row.Principal.ID, err)
	}

	p := principal.ExternalPrincipal{
		Principal: row.Principal, Classification: c, Username: row.Username, OwnerID: row.OwnerID, Key: key,
	}

	if err := p.Account().Validate(); err != nil {
		return none, corruptExternal(row.Principal.ID, err)
	}

	// Defense in depth: the statements that classify change the kind in the
	// same transaction, and refuse a break-glass account. This check stays so
	// that a row of a restore or of another version never gives a person the
	// classification of a machine. It does not rely on those statements.
	if !c.IsZero() && (row.Principal.Kind != principal.KindService || row.Principal.BreakGlass) {
		return none, corruptExternal(row.Principal.ID, fmt.Errorf(
			"%w: a classified principal is a %q with break-glass %t", ErrCorrupt, row.Principal.Kind,
			row.Principal.BreakGlass,
		))
	}

	if row.OwnerID != "" && !principal.ValidID(row.OwnerID) {
		return none, corruptExternal(row.Principal.ID, fmt.Errorf("%w: the owner is not a principal ID", ErrCorrupt))
	}

	return p, nil
}

func corruptExternal(id string, err error) error {
	return fmt.Errorf("%w: principal %q: %w", ErrCorrupt, id, err)
}

// StagedRuleQuery and StagedPrincipalQuery read what CheckStagedRule and
// CheckStagedPrincipal check. Each %s is the table that its argument names:
// the rules and the namespaces, or the external principals and the
// principals. A rule whose namespace has no row has a NULL name with a set
// ID. An account whose principal has no row has a NULL kind.
const (
	StagedRuleQuery = "SELECT r.id, r.namespace_id, n.name, r.kind, r.matcher, r.existing_principals, r.owner_id, " +
		"r.created_by, r.created_at_ms, r.updated_at_ms, r.revision " +
		"FROM %s AS r LEFT JOIN %s AS n ON n.id = r.namespace_id"
	StagedPrincipalQuery = "SELECT x.principal_id, p.kind, p.break_glass, x.external_source, x.external_id, " +
		"x.external_username, x.classification_rule_id, x.classified_at_ms, x.classified_by, x.owner_id " +
		"FROM %s AS x LEFT JOIN %s AS p ON p.id = x.principal_id"
)

// Scan reads the columns of the current row of a query into dest.
type Scan func(dest ...any) error

// CheckStagedRule reads one row of StagedRuleQuery and returns ErrCorrupt when
// the server would not have stored it.
//
// Defense in depth: Rule checks each row again when a store reads it, and the
// table has a foreign key. This check stays so that a bad row fails the
// restore, and so that a rule whose namespace is missing never becomes a rule
// of the installation.
func CheckStagedRule(scan Scan) error {
	var (
		row          RuleRow
		nsID, nsName *string
	)

	err := scan(&row.ID, &nsID, &nsName, &row.Kind, &row.Matcher, &row.Existing, &row.OwnerID, &row.CreatedBy,
		&row.CreatedAtMs, &row.UpdatedAtMs, &row.Revision)
	if err != nil {
		return err
	}

	if nsID != nil {
		if nsName == nil || *nsName == "" {
			return corruptRule(row.ID, fmt.Errorf("%w: the namespace has no row", ErrCorrupt))
		}

		row.Namespace = *nsName
	}

	_, err = Rule(row)

	return err
}

// CheckStagedPrincipal reads one row of StagedPrincipalQuery and returns
// ErrCorrupt when the server would not have stored it.
//
// Defense in depth: External checks each row again when a store reads it, and
// the table has checks and a foreign key. This check stays so that a bad row fails the restore.
func CheckStagedPrincipal(scan Scan) error {
	var (
		row        ExternalRow
		kind       *string
		breakGlass *bool
	)

	err := scan(&row.Principal.ID, &kind, &breakGlass, &row.ExternalSource,
		&row.ExternalID, &row.Username, &row.RuleID, &row.ClassifiedAtMs, &row.ClassifiedBy, &row.OwnerID)
	if err != nil {
		return err
	}

	if kind == nil || breakGlass == nil {
		return corruptExternal(row.Principal.ID, fmt.Errorf("%w: the principal has no row", ErrCorrupt))
	}

	row.Principal.Kind, row.Principal.BreakGlass = principal.Kind(*kind), *breakGlass

	_, err = External(row)

	return err
}
