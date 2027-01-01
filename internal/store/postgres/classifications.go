package postgres

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"opendustpan.org/opendustpan/internal/serviceclass"
	"opendustpan.org/opendustpan/internal/signinpath"
	"opendustpan.org/opendustpan/internal/store/classificationstore"
	"opendustpan.org/opendustpan/internal/store/codec"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/db"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/session"
)

var _ serviceclass.Store = (*Store)(nil)

// readClassification runs fn in one read transaction.
func (s *Store) readClassification(ctx context.Context, fn func(tx classificationstore.Tx) error) error {
	return s.inSnapshotTx(ctx, func(q *db.Queries) error {
		return fn(classificationTx{q: q, facts: s.facts()})
	})
}

// errNoClassificationLock reports a connection with no search path. The lock of
// the rule writes has no key there.
var errNoClassificationLock = errors.New("the connection has no search path, so the lock has no key")

// writeClassification runs fn and appends e in one transaction. fn may add
// changes to the entry. The transaction takes the lock of the server audit
// scope, then the lock of the rule writes, before the first read. So a rule
// write and a first sign-in never miss each other, also with no rule.
func (s *Store) writeClassification(
	ctx context.Context, e audit.Entry, fn func(tx classificationstore.Tx, e *audit.Entry) error,
) error {
	return s.inAuditedTxOf(ctx, &e, func(tx serverAuditTx) error {
		// Defense in depth: the lock of the server audit scope orders these writes
		// too. This lock stays so that a write that moves to another audit scope
		// still waits for a rule write.
		if err := takeClassificationLock(ctx, tx.q); err != nil {
			return err
		}

		return fn(classificationTx{q: tx.q, facts: s.facts()}, &e)
	})
}

// takeClassificationLock takes the lock of the rule writes. It fails when the
// statement took no lock, so no write continues without it.
func takeClassificationLock(ctx context.Context, q *db.Queries) error {
	locks, err := q.LockServiceClassification(ctx)
	if err != nil {
		return fmt.Errorf("lock the service classification: %w", err)
	}

	if locks != 1 {
		return fmt.Errorf("lock the service classification: %w", errNoClassificationLock)
	}

	return nil
}

// ListClassificationRules implements serviceclass.RuleStore.
func (s *Store) ListClassificationRules(ctx context.Context) (serviceclass.RuleSet, error) {
	var out serviceclass.RuleSet

	err := s.readClassification(ctx, func(tx classificationstore.Tx) error {
		set, err := classificationstore.ListRules(ctx, tx)
		out = set

		return err
	})

	return out, err
}

// GetClassificationRule implements serviceclass.RuleStore.
func (s *Store) GetClassificationRule(
	ctx context.Context, id serviceclass.RuleID,
) (serviceclass.Rule, error) {
	var out serviceclass.Rule

	err := s.readClassification(ctx, func(tx classificationstore.Tx) error {
		r, err := classificationstore.GetRule(ctx, tx, id)
		out = r

		return err
	})

	return out, err
}

// PreviewClassificationRule implements serviceclass.RuleStore.
func (s *Store) PreviewClassificationRule(
	ctx context.Context, r serviceclass.Rule,
) (serviceclass.Matches, error) {
	var out serviceclass.Matches

	err := s.readClassification(ctx, func(tx classificationstore.Tx) error {
		m, err := classificationstore.Preview(ctx, tx, r)
		out = m

		return err
	})

	return out, err
}

// CreateClassificationRule implements serviceclass.RuleStore.
func (s *Store) CreateClassificationRule(
	ctx context.Context, r serviceclass.Rule, e audit.Entry,
) (serviceclass.Matches, error) {
	var out serviceclass.Matches

	err := s.writeClassification(ctx, e, func(tx classificationstore.Tx, e *audit.Entry) error {
		m, err := classificationstore.CreateRule(ctx, tx, r, e)
		out = m

		return err
	})
	if err != nil {
		return serviceclass.Matches{}, err
	}

	return out, nil
}

// UpdateClassificationRule implements serviceclass.RuleStore.
func (s *Store) UpdateClassificationRule(
	ctx context.Context, id serviceclass.RuleID, revision int64, w serviceclass.RuleWrite, e audit.Entry,
) (serviceclass.Rule, serviceclass.Matches, error) {
	var (
		out     serviceclass.Rule
		matches serviceclass.Matches
	)

	u := classificationstore.RuleUpdate{ID: id, Write: w, Revision: revision}

	err := s.writeClassification(ctx, e, func(tx classificationstore.Tx, e *audit.Entry) error {
		r, m, err := classificationstore.UpdateRule(ctx, tx, u, e)
		out, matches = r, m

		return err
	})
	if err != nil {
		return serviceclass.Rule{}, serviceclass.Matches{}, err
	}

	return out, matches, nil
}

// DeleteClassificationRule implements serviceclass.RuleStore.
func (s *Store) DeleteClassificationRule(
	ctx context.Context, id serviceclass.RuleID, revision int64, e audit.Entry,
) error {
	return s.writeClassification(ctx, e, func(tx classificationstore.Tx, e *audit.Entry) error {
		return classificationstore.DeleteRule(ctx, tx, id, revision, e)
	})
}

// GetExternalPrincipal implements serviceclass.PrincipalStore.
func (s *Store) GetExternalPrincipal(ctx context.Context, id string) (serviceclass.Principal, error) {
	var out serviceclass.Principal

	err := s.readClassification(ctx, func(tx classificationstore.Tx) error {
		p, err := classificationstore.Get(ctx, tx, id)
		out = p

		return err
	})

	return out, err
}

// CreateOnSignIn implements serviceclass.PrincipalStore.
func (s *Store) CreateOnSignIn(
	ctx context.Context, p principal.Principal, try serviceclass.Attempt, decide serviceclass.Decide, e audit.Entry,
) (serviceclass.SignInResult, error) {
	var out serviceclass.SignInResult

	in := classificationstore.SignIn{Decide: decide, Try: try}
	if err := in.Validate(); err != nil {
		return out, err
	}

	err := s.writeClassification(ctx, e, func(tx classificationstore.Tx, e *audit.Entry) error {
		r, err := classificationstore.Create(ctx, tx, p, in, e)
		out = r

		return err
	})
	if err != nil {
		return serviceclass.SignInResult{}, err
	}

	return out, nil
}

// ClassifyOnSignIn implements serviceclass.PrincipalStore. A sign-in that
// changes nothing is the usual case, so it takes no lock.
func (s *Store) ClassifyOnSignIn(
	ctx context.Context, subject string, try serviceclass.Attempt, decide serviceclass.Decide, e audit.Entry,
) (serviceclass.SignInResult, error) {
	var (
		out  serviceclass.SignInResult
		done bool
	)

	in := classificationstore.SignIn{Decide: decide, Try: try}
	if err := in.Validate(); err != nil {
		return out, err
	}

	err := s.readClassification(ctx, func(tx classificationstore.Tx) error {
		r, unchanged, err := classificationstore.PreviewSignIn(ctx, tx, subject, in)
		out, done = r, unchanged

		return err
	})
	if err != nil || done {
		return out, err
	}

	err = s.writeClassification(ctx, e, func(tx classificationstore.Tx, e *audit.Entry) error {
		r, applyErr := classificationstore.Apply(ctx, tx, subject, in, e)
		out = r

		return applyErr
	})
	if err != nil && !errors.Is(err, classificationstore.ErrUnchanged) {
		return serviceclass.SignInResult{}, err
	}

	return out, nil
}

// SetExternalOwner implements serviceclass.PrincipalStore.
func (s *Store) SetExternalOwner(ctx context.Context, id, ownerID string, e audit.Entry) error {
	return s.writeClassification(ctx, e, func(tx classificationstore.Tx, e *audit.Entry) error {
		return classificationstore.SetOwner(ctx, tx, id, ownerID, e)
	})
}

// RemoveClassification implements serviceclass.PrincipalStore.
func (s *Store) RemoveClassification(
	ctx context.Context, id string, reason serviceclass.Reason, e audit.Entry, check serviceclass.Check,
) (int64, error) {
	var factors int64

	r := classificationstore.Removal{Check: check, Reason: reason, ID: id}
	if err := r.Validate(); err != nil {
		return 0, err
	}

	err := s.writeClassification(ctx, e, func(tx classificationstore.Tx, e *audit.Entry) error {
		n, err := classificationstore.Unclassify(ctx, tx, r, e)
		factors = n

		return err
	})
	if err != nil {
		return 0, err
	}

	return factors, nil
}

// classificationTx implements classificationstore.Tx with one transaction. facts
// are the sign-in facts of the store.
type classificationTx struct {
	q     *db.Queries
	facts signinpath.Facts
}

var _ classificationstore.Tx = classificationTx{q: nil, facts: signinpath.Facts{}}

// Rules implements classificationstore.RuleRows.
func (t classificationTx) Rules(ctx context.Context) ([]classificationstore.RuleRow, error) {
	rows, err := t.q.ListServiceClassificationRules(ctx)

	return mapRows(rows, classificationRuleRow), err
}

// Rule implements classificationstore.RuleRows.
func (t classificationTx) Rule(ctx context.Context, id string) (classificationstore.RuleRow, bool, error) {
	row, err := t.q.GetServiceClassificationRule(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return classificationRuleRow(row), false, nil
	}

	return classificationRuleRow(row), err == nil, err
}

func classificationRuleRow(row db.ServiceClassificationRule) classificationstore.RuleRow {
	return classificationstore.RuleRow{
		ID: row.ID, Glob: row.Glob, Existing: row.ExistingPrincipals, OwnerID: row.OwnerID, CreatedBy: row.CreatedBy,
		CreatedAtMs: row.CreatedAtMs, UpdatedAtMs: row.UpdatedAtMs, Revision: row.Revision,
	}
}

// InsertRule implements classificationstore.RuleRows.
func (t classificationTx) InsertRule(ctx context.Context, row classificationstore.RuleRow) (int64, error) {
	return t.q.InsertServiceClassificationRule(ctx, db.InsertServiceClassificationRuleParams{
		ID: row.ID, Glob: row.Glob, ExistingPrincipals: row.Existing, OwnerID: row.OwnerID, CreatedBy: row.CreatedBy,
		CreatedAtMs: row.CreatedAtMs, UpdatedAtMs: row.UpdatedAtMs, Revision: row.Revision,
	})
}

// UpdateRule implements classificationstore.RuleRows.
func (t classificationTx) UpdateRule(
	ctx context.Context, row classificationstore.RuleRow, stored int64,
) (int64, error) {
	return t.q.UpdateServiceClassificationRule(ctx, db.UpdateServiceClassificationRuleParams{
		Glob: row.Glob, ExistingPrincipals: row.Existing, OwnerID: row.OwnerID, UpdatedAtMs: row.UpdatedAtMs,
		Revision: row.Revision, ID: row.ID, StoredRevision: stored,
	})
}

// DeleteRule implements classificationstore.RuleRows.
func (t classificationTx) DeleteRule(ctx context.Context, id string, revision int64) (int64, error) {
	return t.q.DeleteServiceClassificationRule(
		ctx, db.DeleteServiceClassificationRuleParams{ID: id, Revision: revision},
	)
}

// ByID implements classificationstore.PrincipalReads.
func (t classificationTx) ByID(ctx context.Context, id string) (classificationstore.PrincipalRow, bool, error) {
	row, err := t.q.GetExternalPrincipal(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return externalPrincipalRow(row), false, nil
	}

	return externalPrincipalRow(row), err == nil, err
}

// BySubject implements classificationstore.PrincipalReads.
func (t classificationTx) BySubject(
	ctx context.Context, subject string,
) (classificationstore.PrincipalRow, bool, error) {
	row, err := t.q.GetExternalPrincipalBySubject(ctx, subject)
	if errors.Is(err, pgx.ErrNoRows) {
		return externalPrincipalRow(row), false, nil
	}

	return externalPrincipalRow(row), err == nil, err
}

// Page implements classificationstore.PrincipalReads.
func (t classificationTx) Page(
	ctx context.Context, after string, limit int,
) ([]classificationstore.PrincipalRow, error) {
	rows, err := t.q.ListExternalPrincipals(ctx, db.ListExternalPrincipalsParams{
		After: after, RowLimit: rowLimit(limit),
	})

	return mapRows(rows, externalPrincipalRow[db.ListExternalPrincipalsRow]), err
}

// externalPrincipalRow maps any generated row of an external principal. The
// reads select the same columns, so sqlc generates one type for each of them.
func externalPrincipalRow[
	T db.GetExternalPrincipalRow | db.GetExternalPrincipalBySubjectRow | db.ListExternalPrincipalsRow,
](row T) classificationstore.PrincipalRow {
	r := db.GetExternalPrincipalRow(row)

	return classificationstore.PrincipalRow{
		Record: principalOf(principalFields{
			id: r.ID, subject: r.Subject, displayName: r.DisplayName, kind: r.Kind, source: r.Source,
			createdAtMs: r.CreatedAtMs, updatedAtMs: r.UpdatedAtMs, groupCount: r.GroupCount,
			disabledAtMs: r.DisabledAtMs.Int64, namespace: r.Namespace, breakGlass: r.BreakGlass,
			name: "", // These queries read only installation principals.
		}),
		Username: r.Username, RuleID: r.ClassificationRuleID, ClassifiedBy: r.ClassifiedBy, OwnerID: r.OwnerID,
		ClassifiedAtMs: r.ClassifiedAtMs, SignedIn: r.SignedIn, TempAdmin: r.TempAdmin, HasAccount: r.HasAccount,
	}
}

// RunCheck implements classificationstore.PrincipalReads.
func (t classificationTx) RunCheck(ctx context.Context, check serviceclass.Check, id string) error {
	return check(ctx, grantReads{q: t.q}, id)
}

// InsertPrincipal implements classificationstore.PrincipalWrites.
func (t classificationTx) InsertPrincipal(ctx context.Context, p principal.Principal) error {
	return insertPrincipal(ctx, t.q, p)
}

// PutUsername implements classificationstore.PrincipalWrites.
func (t classificationTx) PutUsername(ctx context.Context, id, username string) (int64, error) {
	return t.q.PutExternalUsername(ctx, db.PutExternalUsernameParams{Username: username, ID: id})
}

// PutClassification implements classificationstore.PrincipalWrites.
func (t classificationTx) PutClassification(
	ctx context.Context, id, username string, c serviceclass.Classification,
) (int64, error) {
	return t.q.PutExternalClassification(ctx, db.PutExternalClassificationParams{
		Username: username, RuleID: string(c.RuleID()), AtMs: codec.Millis(c.At()), ClassifiedBy: c.By(), ID: id,
	})
}

// SetOwner implements classificationstore.PrincipalWrites.
func (t classificationTx) SetOwner(ctx context.Context, id, ownerID string) (int64, error) {
	return t.q.SetExternalOwner(ctx, db.SetExternalOwnerParams{OwnerID: ownerID, ID: id})
}

// ClearClassification implements classificationstore.PrincipalWrites.
func (t classificationTx) ClearClassification(ctx context.Context, id string) (int64, error) {
	return t.q.ClearExternalClassification(ctx, id)
}

// DeleteValues implements classificationstore.PrincipalWrites.
func (t classificationTx) DeleteValues(ctx context.Context, id string) (int64, error) {
	return t.q.DeleteExternalPrincipal(ctx, id)
}

// MakeService implements classificationstore.PrincipalWrites.
func (t classificationTx) MakeService(ctx context.Context, id string, atMs int64) (int64, error) {
	return t.q.MakePrincipalService(ctx, db.MakePrincipalServiceParams{AtMs: atMs, ID: id})
}

// MakePerson implements classificationstore.PrincipalWrites.
func (t classificationTx) MakePerson(ctx context.Context, id string, atMs int64) (int64, error) {
	return t.q.MakePrincipalPerson(ctx, db.MakePrincipalPersonParams{AtMs: atMs, ID: id})
}

// EndSessions implements classificationstore.PersonAccess.
func (t classificationTx) EndSessions(ctx context.Context, id string, atMs int64) (int64, error) {
	return t.q.EndSessionsOfPrincipal(ctx, db.EndSessionsOfPrincipalParams{
		AtMs: atMs, EndReason: string(session.ReasonEnded), ID: id,
	})
}

// RevokeTokens implements classificationstore.PersonAccess.
func (t classificationTx) RevokeTokens(ctx context.Context, id string, atMs int64) (int64, error) {
	return t.q.RevokePrincipalAccessTokens(
		ctx, db.RevokePrincipalAccessTokensParams{RevokedAtMs: atMs, PrincipalID: id},
	)
}

// Kept implements classificationstore.PersonAccess.
func (t classificationTx) Kept(ctx context.Context, id string, atMs int64) (classificationstore.Kept, error) {
	row, err := t.q.CountClassificationKeeps(ctx, db.CountClassificationKeepsParams{ID: id, AtMs: atMs})

	return classificationstore.Kept{
		Groups: row.MemberGroups, Grants: row.HeldGrants, Triggers: row.SavedTriggers,
		RunningJobs: row.RunningJobs, WaitingJobs: row.WaitingJobs,
	}, err
}

// AgentsWithNoSponsor implements classificationstore.PersonAccess.
func (t classificationTx) AgentsWithNoSponsor(ctx context.Context, id string) ([]string, error) {
	return t.q.ListAgentsWithNoActiveSponsor(ctx, id)
}

// Factors implements classificationstore.PersonAccess.
func (t classificationTx) Factors(ctx context.Context, id string) (int64, error) {
	return t.q.CountSignInFactors(ctx, id)
}

// KeepSiteAdministrator implements classificationstore.PersonAccess.
func (t classificationTx) KeepSiteAdministrator(ctx context.Context, change func() error) error {
	return guardSiteAdministrator(ctx, t.facts, func(*db.Queries) error { return change() })(t.q)
}

// IsClassified implements serviceclass.ClassReader.
func (s *Store) IsClassified(ctx context.Context, principalID string) (bool, error) {
	return isClassified(ctx, s.queries, principalID)
}

// isClassified reads with q whether the principal has a classification.
func isClassified(ctx context.Context, q *db.Queries, principalID string) (bool, error) {
	n, err := q.GetClassified(ctx, principalID)
	if err != nil {
		return false, fmt.Errorf("select the classification of a principal: %w", err)
	}

	return n != 0, nil
}
