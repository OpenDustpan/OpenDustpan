package postgres

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"opendustpan.org/opendustpan/internal/store/codec"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/db"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
)

var _ principal.WorkingBreakGlassCounter = (*Store)(nil)

// enforceBeforeEnd runs principal.Enforce for the disable or the delete of the
// principal id, before the conditional write and in the same transaction, under
// the same lock. It returns ErrNoWorkingBreakGlass when id is the last enabled
// break-glass account of its scope, and nil for a principal that is not one.
//
// Defense in depth: the conditional write keeps the last account in its own
// statement, and the read after a refused write stays. This call stops the
// change alone, so it does not rely on either of them.
func enforceBeforeEnd(ctx context.Context, q *db.Queries, id string) error {
	return principal.Enforce(ctx, principal.NewBreakGlassChange(q, id, nil))
}

// enforceBeforeEndIn runs enforceBeforeEnd for the principal id when it belongs
// to the namespace ns ("" for the installation). A principal that does not
// exist in ns passes: the write finds no row and the caller reports it as not
// found.
func enforceBeforeEndIn(ctx context.Context, q *db.Queries, id string, ns namespace.Name) error {
	row, err := q.GetPrincipal(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}

	if err != nil {
		return fmt.Errorf("select principal before delete: %w", err)
	}

	if row.Namespace != ns.String() {
		return nil
	}

	// Defense in depth: read the source in the delete transaction before
	// ending memberships or grants. Do not rely on either service route.
	if principal.Source(row.Source) == principal.SourceBuiltin {
		return principal.ErrReservedSubject
	}

	return enforceBeforeEnd(ctx, q, id)
}

// CountWorkingBreakGlass implements principal.WorkingBreakGlassCounter. The
// count reads the rows of the account at the time at.
func (s *Store) CountWorkingBreakGlass(ctx context.Context, at time.Time) (int64, error) {
	return countWorkingBreakGlass(ctx, s.queries, at)
}

// CountWorkingBreakGlassInNamespace implements
// principal.WorkingBreakGlassCounter. It returns ErrInvalid for an empty ns:
// CountWorkingBreakGlass holds the installation scope.
func (s *Store) CountWorkingBreakGlassInNamespace(ctx context.Context, ns namespace.Name, at time.Time) (int64, error) {
	// Defense in depth: the service does not ask for an empty scope. This
	// check stays so that a new caller cannot read the installation count
	// through the namespace port. It does not rely on the caller.
	if ns == "" {
		return 0, fmt.Errorf("count working break-glass accounts of a namespace: %w", principal.ErrInvalid)
	}

	return countWorkingBreakGlassInNamespace(ctx, s.queries, ns, at)
}

// swapReader reads the working break-glass accounts in the swap transaction.
// The swap changes the data of the transaction, so the side of a read is the
// time of the call: SideBefore runs before the swap and SideAfter after it.
type swapReader struct {
	q  *db.Queries
	at time.Time
}

// BreakGlassScopes reads the namespaces of a side for the swap check.
func (r swapReader) BreakGlassScopes(ctx context.Context, _ principal.Side) ([]namespace.Name, error) {
	names, err := r.q.ListBreakGlassNamespaceScopes(ctx)
	if err != nil {
		return nil, fmt.Errorf("list the namespaces of the break-glass accounts: %w: %w",
			principal.ErrBreakGlassUnavailable, err)
	}

	out := make([]namespace.Name, 0, len(names))
	for _, name := range names {
		out = append(out, namespace.Name(name))
	}

	return out, nil
}

// WorkingInScope reads the working count of a scope for the swap check.
func (r swapReader) WorkingInScope(ctx context.Context, _ principal.Side, ns namespace.Name) (int64, error) {
	return countWorkingBreakGlassInNamespace(ctx, r.q, ns, r.at)
}

// checkBreakGlassPasswords refuses data that holds a break-glass account with
// a local password. A restore writes the break-glass flag and the passwords
// from the backup, so it is a write that can put the flag on a person with a
// password. It reads with the queries of one transaction, and fails closed
// when the count cannot run.
func checkBreakGlassPasswords(ctx context.Context, q *db.Queries) error {
	n, err := q.CountBreakGlassWithPassword(ctx)
	if err != nil {
		return fmt.Errorf("count break-glass accounts with a password: %w: %w",
			principal.ErrBreakGlassUnavailable, err)
	}

	if n > 0 {
		return fmt.Errorf("restore holds %d break-glass accounts with a local password: %w",
			n, principal.ErrBreakGlassPassword)
	}

	return nil
}

// countWorkingBreakGlass counts the working break-glass accounts of the
// installation at the time at with the queries of one transaction.
func countWorkingBreakGlass(ctx context.Context, q *db.Queries, at time.Time) (int64, error) {
	return countWorkingBreakGlassInNamespace(ctx, q, "", at)
}

// countWorkingBreakGlassInNamespace counts the working break-glass accounts of
// the scope ns at the time at. An empty ns is the installation scope, which
// reads the grants on the installation object; a namespace reads the grants on
// its namespace object.
func countWorkingBreakGlassInNamespace(
	ctx context.Context, q *db.Queries, ns namespace.Name, at time.Time,
) (int64, error) {
	objectKind := grantObjectKindInstallation
	if ns != "" {
		objectKind = grantObjectKindNamespace
	}

	n, err := q.CountWorkingBreakGlassPrincipals(ctx, db.CountWorkingBreakGlassPrincipalsParams{
		Namespace:  string(ns),
		AtMs:       codec.Millis(at),
		ObjectKind: objectKind,
	})
	if err != nil {
		return 0, fmt.Errorf("count working break-glass accounts: %w: %w", principal.ErrBreakGlassUnavailable, err)
	}

	return n, nil
}

// The object kinds that the count reads, as the grants store them.
const (
	grantObjectKindInstallation = "installation"
	grantObjectKindNamespace    = "namespace"
)

// writeCounter reads the working break-glass count in the transaction of a
// write. It implements the reader of principal.NewBreakGlassWrite.
type writeCounter struct {
	q  *db.Queries
	at time.Time
}

// CountWorkingInScope reads the working count of the scope ns at the time of
// the counter. An empty ns is the installation.
func (c writeCounter) CountWorkingInScope(ctx context.Context, ns namespace.Name) (int64, error) {
	return countWorkingBreakGlassInNamespace(ctx, c.q, ns, c.at)
}

// guardBreakGlassGrant wraps the revoke of the grant id. For a grant that can
// make a break-glass account work, it counts the working accounts of the scope
// of the grant before and after the change, in the same transaction, and
// returns principal.ErrNoWorkingBreakGlass when the change lowers the count
// below the floor. For any other grant it runs the change and counts nothing.
//
// Defense in depth: the service and the HTTP handler do not check the floor
// for a revoke. This guard stops the write alone, so a new caller of the store
// cannot skip it.
func (s *Store) guardBreakGlassGrant(
	ctx context.Context, id string, change func(q *db.Queries) error,
) func(q *db.Queries) error {
	return func(q *db.Queries) error {
		row, err := q.GetGrant(ctx, id)
		if err != nil {
			// A missing grant is the business of the change, which returns
			// access.ErrNotFound. Any other read error fails closed.
			if errors.Is(err, pgx.ErrNoRows) {
				return change(q)
			}

			return fmt.Errorf("select grant: %w", err)
		}

		scope, counts := principal.WorkingGrantScope(
			row.ObjectKind,
			row.Role,
			principal.HasCondition(row.Condition.Valid),
			namespace.Name(row.Namespace),
		)
		if !counts {
			return change(q)
		}

		guard := principal.NewBreakGlassWrite(writeCounter{q: q, at: s.now()}, scope)

		if err := principal.Enforce(ctx, guard); err != nil {
			return fmt.Errorf("check the break-glass floor: %w", err)
		}

		if err := change(q); err != nil {
			return err
		}

		if err := principal.Enforce(ctx, guard); err != nil {
			return fmt.Errorf("check the break-glass floor: %w", err)
		}

		return nil
	}
}

// guardBreakGlassGroup wraps a write that ends a membership of the group id:
// the removal of a member and the deletion of the group. It reads the current
// grants of the group. For each scope where the group holds a grant that makes
// a break-glass account work, and only when a break-glass person is an active
// member, it counts the working accounts before and after the change, in the
// same transaction. It returns principal.ErrNoWorkingBreakGlass when the
// change lowers the count of a scope below the floor, and the change stays
// out of the commit. For any other group it runs the change and counts
// nothing. A failed read denies the write.
//
// The guard of the last site administrator is the inner part of the change, so
// when both rules refuse, its error comes first.
//
// Defense in depth: the service and the HTTP handler do not check the floor
// for a group write. This guard stops the write alone, so a new caller of the
// store cannot skip it.
func (s *Store) guardBreakGlassGroup(
	ctx context.Context, id string, change func(tx serverAuditTx) error,
) func(tx serverAuditTx) error {
	return func(tx serverAuditTx) error {
		q := tx.q

		scopes, err := breakGlassGroupScopes(ctx, q, id)
		if err != nil {
			return err
		}

		if len(scopes) == 0 {
			return change(tx)
		}

		guards, err := s.enforceBeforeGroupWrite(ctx, q, scopes)
		if err != nil {
			return err
		}

		if err := change(tx); err != nil {
			return err
		}

		return enforceAfterGroupWrite(ctx, guards)
	}
}

// enforceBeforeGroupWrite starts one floor guard for each scope and checks it
// before the write.
func (s *Store) enforceBeforeGroupWrite(
	ctx context.Context, q *db.Queries, scopes []namespace.Name,
) ([]*principal.BreakGlassChange, error) {
	counter := writeCounter{q: q, at: s.now()}
	guards := make([]*principal.BreakGlassChange, 0, len(scopes))

	for _, scope := range scopes {
		guard := principal.NewBreakGlassWrite(counter, scope)
		if err := principal.Enforce(ctx, guard); err != nil {
			return nil, fmt.Errorf("check the break-glass floor: %w", err)
		}

		guards = append(guards, guard)
	}

	return guards, nil
}

// enforceAfterGroupWrite checks each guard again after the write.
func enforceAfterGroupWrite(ctx context.Context, guards []*principal.BreakGlassChange) error {
	for _, guard := range guards {
		if err := principal.Enforce(ctx, guard); err != nil {
			return fmt.Errorf("check the break-glass floor: %w", err)
		}
	}

	return nil
}

// inBreakGlassGroupTx runs fn and appends e in the transaction of the write.
// When fn refuses with principal.ErrNoWorkingBreakGlass, it rolls the rows of
// fn back to a savepoint, appends the denied entry of the refusal in the same
// transaction, commits and returns the refusal. A failed append, of e or of
// the denied entry, rolls the whole transaction back and returns that error.
func (s *Store) inBreakGlassGroupTx(ctx context.Context, e audit.Entry, fn func(tx serverAuditTx) error) error {
	// Defense in depth: appendServerEntry checks the entry again in the
	// transaction, and the HTTP handler and the service check it too. This
	// check stays so that an invalid entry stops the write before the
	// transaction starts. It does not rely on those layers.
	if err := validServerEntry(e); err != nil {
		return err
	}

	w := &groupWrite{entry: e, fn: fn, refusal: nil}

	txErr := s.inServerAuditTxHandle(ctx, func(tx pgx.Tx, stx serverAuditTx) error {
		return w.run(ctx, tx, stx)
	})
	if txErr != nil {
		return txErr
	}

	return w.refusal
}

// groupWrite is one guarded group write: the rows of fn and the audit entry.
type groupWrite struct {
	fn      func(tx serverAuditTx) error
	refusal error
	entry   audit.Entry
}

// run runs fn and appends the entry inside a savepoint of tx. A returned
// error rolls the whole transaction back, so the error paths need no rollback
// of the savepoint. On a floor refusal it rolls the savepoint back, appends the
// denied entry and stores the refusal in w.refusal.
func (w *groupWrite) run(ctx context.Context, tx pgx.Tx, stx serverAuditTx) error {
	savepoint, err := tx.Begin(ctx)
	if err != nil {
		return fmt.Errorf("start the savepoint of the group write: %w", err)
	}

	fnErr := w.fn(stx)
	if fnErr == nil {
		if _, err := appendServerEntry(ctx, stx, w.entry); err != nil {
			return fmt.Errorf("append audit entry: %w", err)
		}

		if err := savepoint.Commit(ctx); err != nil {
			return fmt.Errorf("release the savepoint of the group write: %w", err)
		}

		return nil
	}

	if !errors.Is(fnErr, principal.ErrNoWorkingBreakGlass) {
		return fnErr
	}

	if err := savepoint.Rollback(ctx); err != nil {
		return fmt.Errorf("roll back the rows of the refused group write: %w", err)
	}

	w.refusal = fnErr

	return appendGroupRefusal(ctx, stx, w.entry)
}

// appendGroupRefusal appends the denied entry of a break-glass refusal.
func appendGroupRefusal(ctx context.Context, stx serverAuditTx, e audit.Entry) error {
	denied := e
	denied.Outcome = audit.OutcomeDenied
	denied.Reason = principal.ReasonNoWorkingBreakGlass

	// Defense in depth: appendServerEntry checks the entry again,
	// inBreakGlassGroupTx checks it before the transaction, and the HTTP
	// handler checks it too. This check stays so that a change of
	// appendServerEntry cannot let an invalid denied entry through. It does
	// not rely on those layers.
	if err := validServerEntry(denied); err != nil {
		return err
	}

	if _, err := appendServerEntry(ctx, stx, denied); err != nil {
		return fmt.Errorf("append the audit entry of the break-glass refusal: %w", err)
	}

	return nil
}

// breakGlassGroupScopes returns the scopes where the group id holds a current
// grant that makes a break-glass account work, in the order of the grants and
// with no repeat. It returns none when no break-glass person is an active
// member of the group. A failed read returns the error.
func breakGlassGroupScopes(ctx context.Context, q *db.Queries, id string) ([]namespace.Name, error) {
	rows, err := q.GrantsOfSubject(
		ctx,
		db.GrantsOfSubjectParams{SubjectKind: string(access.SubjectGroup), SubjectID: id},
	)
	if err != nil {
		return nil, fmt.Errorf("select grants of group: %w: %w", principal.ErrBreakGlassUnavailable, err)
	}

	var scopes []namespace.Name

	for i := range rows {
		scope, counts := principal.WorkingGrantScope(
			rows[i].ObjectKind,
			rows[i].Role,
			principal.HasCondition(rows[i].Condition.Valid),
			namespace.Name(rows[i].Namespace),
		)
		if counts && !slices.Contains(scopes, scope) {
			scopes = append(scopes, scope)
		}
	}

	if len(scopes) == 0 {
		return nil, nil
	}

	n, err := q.CountActiveBreakGlassMembers(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("count break-glass members of group: %w: %w", principal.ErrBreakGlassUnavailable, err)
	}

	if n == 0 {
		return nil, nil
	}

	return scopes, nil
}
