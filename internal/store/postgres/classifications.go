package postgres

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"opendustpan.org/opendustpan/internal/store/classificationstore"
	"opendustpan.org/opendustpan/internal/store/codec"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/db"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/principal"
)

var _ principal.ClassificationStore = (*Store)(nil)

// readClassifications runs fn in one read transaction.
func (s *Store) readClassifications(ctx context.Context, fn func(tx classificationstore.Tx) error) error {
	return s.inSnapshotTx(ctx, func(q *db.Queries) error { return fn(classificationTx{q: q}) })
}

// writeClassifications runs fn and appends the entry of w in one transaction: in the audit
// log of the namespace of the fence, or of the installation. fn may add
// changes to the entry. A write of the installation keeps the last site
// administrator.
// Each write takes the lock of the scope @server first, also a write
// of a namespace, so no rule write runs between the read of the rules and the
// write of an account.
func (s *Store) writeClassifications(
	ctx context.Context, w principal.ClassificationWrite, fn func(tx classificationstore.Tx, e *audit.Entry) error,
) error {
	e := w.Entry
	run := func(q *db.Queries) error { return fn(classificationTx{q: q}, &e) }

	if w.Fence.Namespace == "" {
		return s.inAuditedTxOf(ctx, &e, func(tx serverAuditTx) error {
			return guardSiteAdministrator(ctx, run)(tx.q)
		})
	}

	return s.inLockedFencedAuditedTxOf(ctx, w.Fence, &e, run)
}

// CreateExternalPrincipal implements principal.ClassificationStore.
func (s *Store) CreateExternalPrincipal(
	ctx context.Context, p principal.Principal, a principal.ExternalAccount, w principal.ClassificationWrite,
) (principal.ExternalPrincipal, error) {
	var out principal.ExternalPrincipal

	// Defense in depth: a service checks the account too. This check stays so
	// that no caller of the store keeps an account that is not valid.
	if err := principal.ValidateNewExternal(p, a); err != nil {
		return out, err
	}

	if err := classificationstore.CheckScope(w, p.Namespace); err != nil {
		return out, err
	}

	err := s.writeClassifications(ctx, w, func(tx classificationstore.Tx, e *audit.Entry) error {
		created, err := classificationstore.Create(ctx, tx, p, a, e)
		out = created

		return err
	})
	if err != nil {
		return principal.ExternalPrincipal{}, err
	}

	return out, nil
}

// GetExternalPrincipal implements principal.ClassificationStore.
func (s *Store) GetExternalPrincipal(ctx context.Context, id string) (principal.ExternalPrincipal, error) {
	var out principal.ExternalPrincipal

	err := s.readClassifications(ctx, func(tx classificationstore.Tx) error {
		p, err := classificationstore.Get(ctx, tx, id)
		out = p

		return err
	})

	return out, err
}

// GetExternalPrincipalByKey implements principal.ClassificationStore.
func (s *Store) GetExternalPrincipalByKey(
	ctx context.Context, key principal.ExternalKey,
) (principal.ExternalPrincipal, error) {
	var out principal.ExternalPrincipal

	err := s.readClassifications(ctx, func(tx classificationstore.Tx) error {
		p, err := classificationstore.GetByKey(ctx, tx, key)
		out = p

		return err
	})

	return out, err
}

// RenameExternalPrincipal implements principal.ClassificationStore.
func (s *Store) RenameExternalPrincipal(
	ctx context.Context, r principal.ExternalRename, w principal.ClassificationWrite,
) (principal.ExternalPrincipal, bool, error) {
	var out principal.ExternalPrincipal

	// Defense in depth: a service checks the username too. This check stays
	// so that no caller of the store keeps a username that is not valid.
	account := principal.ExternalAccount{
		Claims: nil, DirectoryGroups: nil, DirectoryUnits: nil, Username: r.Username, Key: r.Key,
	}
	if err := account.Validate(); err != nil {
		return out, false, err
	}

	if err := classificationstore.CheckScope(w, w.Fence.Namespace); err != nil {
		return out, false, err
	}

	err := s.writeClassifications(ctx, w, func(tx classificationstore.Tx, e *audit.Entry) error {
		p, err := classificationstore.Rename(ctx, tx, r, w.Fence.Namespace, e)
		out = p

		return err
	})
	if errors.Is(err, classificationstore.ErrUnchanged) {
		return out, false, nil
	}

	if err != nil {
		return principal.ExternalPrincipal{}, false, err
	}

	return out, true, nil
}

// SetExternalPrincipalOwner implements principal.ClassificationStore.
func (s *Store) SetExternalPrincipalOwner(
	ctx context.Context, id, ownerID string, w principal.ClassificationWrite,
) error {
	if err := classificationstore.CheckScope(w, w.Fence.Namespace); err != nil {
		return err
	}

	return s.writeClassifications(ctx, w, func(tx classificationstore.Tx, e *audit.Entry) error {
		return classificationstore.SetOwner(ctx, tx, classificationstore.OwnerWrite{
			PrincipalID: id, OwnerID: ownerID, Namespace: w.Fence.Namespace,
		}, e)
	})
}

// RemoveClassification implements principal.ClassificationStore.
func (s *Store) RemoveClassification(ctx context.Context, id string, w principal.ClassificationWrite) error {
	if err := classificationstore.CheckScope(w, ""); err != nil {
		return err
	}

	return s.writeClassifications(ctx, w, func(tx classificationstore.Tx, e *audit.Entry) error {
		return classificationstore.Unclassify(ctx, tx, id, e)
	})
}

// ListClassificationRules implements principal.ClassificationStore.
func (s *Store) ListClassificationRules(
	ctx context.Context, scope principal.ClassificationScope,
) ([]principal.ClassificationRule, error) {
	if err := scope.Validate(); err != nil {
		return nil, err
	}

	var out []principal.ClassificationRule

	err := s.readClassifications(ctx, func(tx classificationstore.Tx) error {
		rules, err := classificationstore.ListRules(ctx, tx, scope.Namespace())
		out = rules

		return err
	})

	return out, err
}

// GetClassificationRule implements principal.ClassificationStore.
func (s *Store) GetClassificationRule(
	ctx context.Context, scope principal.ClassificationScope, id principal.ClassificationRuleID,
) (principal.ClassificationRule, error) {
	if err := scope.Validate(); err != nil {
		return principal.ClassificationRule{}, err
	}

	var out principal.ClassificationRule

	err := s.readClassifications(ctx, func(tx classificationstore.Tx) error {
		r, err := classificationstore.GetRule(ctx, tx, scope.Namespace(), id)
		out = r

		return err
	})

	return out, err
}

// PreviewClassificationRule implements principal.ClassificationStore.
func (s *Store) PreviewClassificationRule(
	ctx context.Context, r principal.ClassificationRule,
) (principal.ReclassifySet, error) {
	if err := r.Scope().Validate(); err != nil {
		return principal.ReclassifySet{}, err
	}

	var out principal.ReclassifySet

	err := s.readClassifications(ctx, func(tx classificationstore.Tx) error {
		set, err := classificationstore.Preview(ctx, tx, r)
		out = set

		return err
	})

	return out, err
}

// CreateClassificationRule implements principal.ClassificationStore.
func (s *Store) CreateClassificationRule(
	ctx context.Context, r principal.ClassificationRule, expectedDigest string, w principal.ClassificationWrite,
) (principal.ReclassifySet, error) {
	rw, err := classificationstore.CheckRule(r, expectedDigest, w)
	if err != nil {
		return principal.ReclassifySet{}, err
	}

	return s.writeClassificationRule(ctx, rw, w, classificationstore.CreateRule)
}

// UpdateClassificationRule implements principal.ClassificationStore.
func (s *Store) UpdateClassificationRule(
	ctx context.Context, r principal.ClassificationRule, expectedDigest string, w principal.ClassificationWrite,
) (principal.ReclassifySet, error) {
	rw, err := classificationstore.CheckRule(r, expectedDigest, w)
	if err != nil {
		return principal.ReclassifySet{}, err
	}

	return s.writeClassificationRule(ctx, rw, w, classificationstore.UpdateRule)
}

// ruleWrite is the body of the transaction of a rule write.
type ruleWrite func(
	ctx context.Context, tx classificationstore.Tx, w classificationstore.RuleWrite, e *audit.Entry,
) (principal.ReclassifySet, error)

// writeClassificationRule runs body with the checked rule write rw.
func (s *Store) writeClassificationRule(
	ctx context.Context, rw classificationstore.RuleWrite, w principal.ClassificationWrite, body ruleWrite,
) (principal.ReclassifySet, error) {
	var out principal.ReclassifySet

	err := s.writeClassifications(ctx, w, func(tx classificationstore.Tx, e *audit.Entry) error {
		set, writeErr := body(ctx, tx, rw, e)
		out = set

		return writeErr
	})
	if err != nil {
		return principal.ReclassifySet{}, err
	}

	return out, nil
}

// DeleteClassificationRule implements principal.ClassificationStore.
func (s *Store) DeleteClassificationRule(
	ctx context.Context, scope principal.ClassificationScope, id principal.ClassificationRuleID, revision int64,
	w principal.ClassificationWrite,
) error {
	if err := scope.Validate(); err != nil {
		return err
	}

	if err := classificationstore.CheckScope(w, scope.Namespace()); err != nil {
		return err
	}

	return s.writeClassifications(ctx, w, func(tx classificationstore.Tx, _ *audit.Entry) error {
		return classificationstore.DeleteRule(ctx, tx, scope.Namespace(), id, revision)
	})
}

// classificationTx is classificationstore.Tx over the queries of one
// transaction.
type classificationTx struct {
	q *db.Queries
}

var _ classificationstore.Tx = classificationTx{q: nil}

// found reports whether a read of one row found it. No row is no error.
func found(err error) (bool, error) {
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}

	return err == nil, err
}

// InsertPrincipal implements classificationstore.Tx.
func (t classificationTx) InsertPrincipal(ctx context.Context, p principal.Principal) error {
	return insertPrincipal(ctx, t.q, p)
}

// SetAccount implements classificationstore.Tx. An account of a deleted
// principal is free, so the row of that principal goes first.
func (t classificationTx) SetAccount(ctx context.Context, id string, a principal.ExternalAccount) (int64, error) {
	err := t.q.DeleteAccountOfDeletedPrincipal(ctx, db.DeleteAccountOfDeletedPrincipalParams{
		ExternalSource: a.Key.Source(), ExternalID: a.Key.ID(),
	})
	if err != nil {
		return 0, err
	}

	n, err := t.q.InsertPrincipalExternalAccount(ctx, db.InsertPrincipalExternalAccountParams{
		ExternalSource: a.Key.Source(), ExternalID: a.Key.ID(), ExternalUsername: a.Username, ID: id,
	})
	if isUniqueViolation(err) {
		return 0, fmt.Errorf("%w: another principal has the external account", principal.ErrAlreadyExists)
	}

	return n, err
}

// SetName implements classificationstore.Tx.
func (t classificationTx) SetName(
	ctx context.Context, id, username, displayName string, atMs int64,
) (int64, error) {
	n, err := t.q.SetPrincipalExternalUsername(ctx, db.SetPrincipalExternalUsernameParams{
		ExternalUsername: username, ID: id,
	})
	if err != nil || n != 1 {
		return n, err
	}

	return t.q.SetExternalPrincipalName(ctx, db.SetExternalPrincipalNameParams{
		DisplayName: displayName, UpdatedAtMs: atMs, ID: id,
	})
}

// SetOwner implements classificationstore.Tx.
func (t classificationTx) SetOwner(ctx context.Context, id, ownerID string, atMs int64) (int64, error) {
	n, err := t.q.SetPrincipalOwner(ctx, db.SetPrincipalOwnerParams{OwnerID: ownerID, ID: id})
	if err != nil || n != 1 {
		return n, err
	}

	return t.q.TouchExternalPrincipal(ctx, db.TouchExternalPrincipalParams{UpdatedAtMs: atMs, ID: id})
}

// Classify implements classificationstore.Tx.
func (t classificationTx) Classify(ctx context.Context, id string, c principal.Classification) (int64, error) {
	n, err := t.q.SetPrincipalClassification(ctx, db.SetPrincipalClassificationParams{
		RuleID: string(c.RuleID()), AtMs: codec.Millis(c.At()), ClassifiedBy: c.By(), ID: id,
	})
	if err != nil || n != 1 {
		return n, err
	}

	return t.setKind(ctx, id, principal.KindService, codec.Millis(c.At()))
}

// Unclassify implements classificationstore.Tx.
func (t classificationTx) Unclassify(ctx context.Context, id string, atMs int64) (int64, error) {
	n, err := t.q.ClearPrincipalClassification(ctx, id)
	if err != nil || n != 1 {
		return n, err
	}

	return t.setKind(ctx, id, principal.KindPerson, atMs)
}

// External implements classificationstore.Tx.
func (t classificationTx) External(ctx context.Context, id string) (classificationstore.ExternalRow, bool, error) {
	row, err := t.q.GetExternalPrincipal(ctx, id)
	ok, err := found(err)

	return externalRow(row), ok, err
}

// ExternalByKey implements classificationstore.Tx.
func (t classificationTx) ExternalByKey(
	ctx context.Context, key principal.ExternalKey,
) (classificationstore.ExternalRow, bool, error) {
	row, err := t.q.GetExternalPrincipalByKey(ctx, db.GetExternalPrincipalByKeyParams{
		ExternalSource: key.Source(), ExternalID: key.ID(),
	})
	ok, err := found(err)

	return externalRow(row), ok, err
}

// PersonRecords implements classificationstore.Tx.
func (t classificationTx) PersonRecords(ctx context.Context, id string) (int64, error) {
	return t.q.CountPersonRecords(ctx, id)
}

// Unclassified implements classificationstore.Tx.
func (t classificationTx) Unclassified(ctx context.Context, ns string) ([]classificationstore.ExternalRow, error) {
	rows, err := t.q.ListUnclassifiedExternalPrincipals(ctx, ns)

	return mapRows(rows, externalRow[db.ListUnclassifiedExternalPrincipalsRow]), err
}

// Owner implements classificationstore.Tx.
func (t classificationTx) Owner(ctx context.Context, id string) (classificationstore.OwnerRow, bool, error) {
	row, err := t.q.GetPrincipal(ctx, id)
	ok, err := found(err)

	return classificationstore.OwnerRow{
		Kind: row.Kind, Namespace: row.Namespace, Disabled: row.DisabledAtMs.Valid,
	}, ok, err
}

// Rules implements classificationstore.Tx.
func (t classificationTx) Rules(ctx context.Context, ns string) ([]classificationstore.RuleRow, error) {
	rows, err := t.q.ListServiceClassificationRules(ctx, ns)

	return mapRows(rows, classificationRuleRow[db.ListServiceClassificationRulesRow]), err
}

// Rule implements classificationstore.Tx.
func (t classificationTx) Rule(ctx context.Context, ns, id string) (classificationstore.RuleRow, bool, error) {
	row, err := t.q.GetServiceClassificationRule(ctx, db.GetServiceClassificationRuleParams{ID: id, Namespace: ns})
	ok, err := found(err)

	return classificationRuleRow(row), ok, err
}

// CountRules implements classificationstore.Tx.
func (t classificationTx) CountRules(ctx context.Context, ns string) (int64, error) {
	return t.q.CountServiceClassificationRules(ctx, ns)
}

// InsertRule implements classificationstore.Tx.
func (t classificationTx) InsertRule(ctx context.Context, row classificationstore.RuleRow) (int64, error) {
	return t.q.InsertServiceClassificationRule(ctx, db.InsertServiceClassificationRuleParams{
		ID: row.ID, Namespace: row.Namespace, Kind: row.Kind, Matcher: row.Matcher, ExistingPrincipals: row.Existing,
		OwnerID: row.OwnerID, CreatedBy: row.CreatedBy, CreatedAtMs: row.CreatedAtMs, UpdatedAtMs: row.UpdatedAtMs,
		Revision: row.Revision,
	})
}

// UpdateRule implements classificationstore.Tx.
func (t classificationTx) UpdateRule(
	ctx context.Context, row classificationstore.RuleRow, storedRevision int64,
) (int64, error) {
	return t.q.UpdateServiceClassificationRule(ctx, db.UpdateServiceClassificationRuleParams{
		Kind: row.Kind, Matcher: row.Matcher, ExistingPrincipals: row.Existing, OwnerID: row.OwnerID,
		UpdatedAtMs: row.UpdatedAtMs, Revision: row.Revision, ID: row.ID, StoredRevision: storedRevision,
	})
}

// DeleteRule implements classificationstore.Tx.
func (t classificationTx) DeleteRule(ctx context.Context, id string, revision int64) (int64, error) {
	return t.q.DeleteServiceClassificationRule(ctx, db.DeleteServiceClassificationRuleParams{
		ID: id, Revision: revision,
	})
}

// setKind changes the kind of the principal id of an external account.
func (t classificationTx) setKind(ctx context.Context, id string, kind principal.Kind, atMs int64) (int64, error) {
	return t.q.SetExternalPrincipalKind(ctx, db.SetExternalPrincipalKindParams{
		Kind: string(kind), UpdatedAtMs: atMs, ID: id,
	})
}

// externalRow maps any generated row of an external principal to its shared
// form. The reads select the same columns.
func externalRow[T db.GetExternalPrincipalRow | db.GetExternalPrincipalByKeyRow |
	db.ListUnclassifiedExternalPrincipalsRow](row T) classificationstore.ExternalRow {
	r := db.GetExternalPrincipalRow(row)

	return classificationstore.ExternalRow{
		Principal: principalOf(principalFields{
			id: r.ID, subject: r.Subject, displayName: r.DisplayName, kind: r.Kind, source: r.Source,
			createdAtMs: r.CreatedAtMs, updatedAtMs: r.UpdatedAtMs, groupCount: r.GroupCount,
			disabledAtMs: r.DisabledAtMs.Int64, namespace: r.Namespace, breakGlass: r.BreakGlass,
		}),
		ExternalSource: r.ExternalSource, ExternalID: r.ExternalID, Username: r.ExternalUsername,
		RuleID: r.ClassificationRuleID, ClassifiedBy: r.ClassifiedBy, OwnerID: r.OwnerID,
		ClassifiedAtMs: r.ClassifiedAtMs,
	}
}

// classificationRuleRow maps any generated rule row to its shared form.
func classificationRuleRow[T db.GetServiceClassificationRuleRow | db.ListServiceClassificationRulesRow](
	row T,
) classificationstore.RuleRow {
	r := db.GetServiceClassificationRuleRow(row)

	return classificationstore.RuleRow{
		ID: r.ID, Namespace: r.Namespace, Kind: r.Kind, Matcher: r.Matcher, Existing: r.ExistingPrincipals,
		OwnerID: r.OwnerID, CreatedBy: r.CreatedBy, CreatedAtMs: r.CreatedAtMs, UpdatedAtMs: r.UpdatedAtMs,
		Revision: r.Revision,
	}
}
