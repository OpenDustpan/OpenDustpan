package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"time"

	"opendustpan.org/opendustpan/internal/store/codec"
	"opendustpan.org/opendustpan/internal/store/sqlite/internal/db"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
)

var _ principal.WorkingBreakGlassCounter = (*Store)(nil)

// CountWorkingBreakGlass implements principal.WorkingBreakGlassCounter. The
// count reads the rows of the account at the time at.
func (s *Store) CountWorkingBreakGlass(ctx context.Context, at time.Time) (int64, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	return countWorkingBreakGlass(ctx, s.conn, breakGlassSchemaMain, at)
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

	s.mu.RLock()
	defer s.mu.RUnlock()

	return countWorkingBreakGlassInNamespace(ctx, s.conn, breakGlassSchemaMain, ns, at)
}

// enforceBeforeEnd runs principal.Enforce for the disable or the delete of the
// principal id, before the conditional write and in the same transaction. It
// returns ErrNoWorkingBreakGlass when id is the last enabled break-glass
// account of its scope, and nil for a principal that is not one.
//
// Defense in depth: the conditional write keeps the last account in its own
// statement, and the read after a refused write stays. This call stops the
// change alone, so it does not rely on either of them.
func enforceBeforeEnd(ctx context.Context, q *db.Queries, id string) error {
	return principal.Enforce(ctx, principal.NewBreakGlassChange(q, id, nil))
}

// swapReader reads the working break-glass accounts in the swap transaction.
// In the restore connection, the live schema is the data before the swap and
// main is the staged file, which the swap leaves live.
type swapReader struct {
	tx *sql.Tx
	at time.Time
}

// schemaOf returns the schema that holds the data of the side.
func schemaOf(side principal.Side) (breakGlassSchema, error) {
	switch side {
	case principal.SideBefore:
		return breakGlassSchemaLive, nil
	case principal.SideAfter:
		return breakGlassSchemaMain, nil
	default:
		return "", fmt.Errorf("read the break-glass accounts: unknown side %d: %w",
			side, principal.ErrBreakGlassUnavailable)
	}
}

// BreakGlassScopes reads the namespaces of a side for the swap check.
func (r swapReader) BreakGlassScopes(ctx context.Context, side principal.Side) ([]namespace.Name, error) {
	schema, err := schemaOf(side)
	if err != nil {
		return nil, err
	}

	return breakGlassNamespaceScopes(ctx, r.tx, schema)
}

// WorkingInScope reads the working count of a scope for the swap check.
func (r swapReader) WorkingInScope(ctx context.Context, side principal.Side, ns namespace.Name) (int64, error) {
	schema, err := schemaOf(side)
	if err != nil {
		return 0, err
	}

	return countWorkingBreakGlassInNamespace(ctx, r.tx, schema, ns, r.at)
}

// replayStagedRevocations applies the journaled revocations to the staged
// file and refuses a swap that lowers the working break-glass count below the
// floor, or that puts in a break-glass account with a local password. It
// reads the clock of the store once for both counts.
func replayStagedRevocations(ctx context.Context, tx *sql.Tx, restore backup.RestoreID) error {
	nowMs, nowErr := storeNow(ctx, db.New(tx))
	if nowErr != nil {
		return nowErr
	}

	floor := principal.NewBreakGlassChange(nil, "", swapReader{tx: tx, at: codec.FromMillis(nowMs)})

	if err := principal.Enforce(ctx, floor); err != nil {
		return err
	}

	if err := replayRevocations(ctx, tx, restore); err != nil {
		return err
	}

	if err := checkBreakGlassPasswords(ctx, db.New(tx)); err != nil {
		return err
	}

	return principal.Enforce(ctx, floor)
}

// checkBreakGlassPasswords refuses data that holds a break-glass account with
// a local password. A restore writes the break-glass flag and the passwords
// from the backup, so it is a write that can put the flag on a person with a
// password. In the connection of a restore, q reads the staged file. It fails
// closed when the count cannot run.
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

// breakGlassSchema names a schema of the connection. Outside a restore, main
// is the database of the store. In the restore connection, main is the staged
// file and live is the live database that the restore attaches.
type breakGlassSchema string

const (
	breakGlassSchemaMain breakGlassSchema = "main"
	breakGlassSchemaLive breakGlassSchema = "live"
)

// The object kinds that the count reads. The installation scope reads the
// grants on the installation object. A namespace scope reads the grants on
// the namespace object of its own name.
const (
	grantObjectKindInstallation = "installation"
	grantObjectKindNamespace    = "namespace"
)

// workingBreakGlassQueryTemplate holds the text of the count for one schema.
// ?1 is the time in milliseconds, ?2 is the namespace of the scope (empty for
// the installation) and ?3 is the object kind of the grants of the scope. A
// principal row holds the namespace ID: the count reads the ID of the namespace
// called ?2. A name with no namespace gives the empty ID, which no row holds,
// so the count of a missing namespace is zero, never the installation count.
const workingBreakGlassQueryTemplate = `SELECT COUNT(*) FROM %[1]s.principals p
WHERE p.break_glass = 1
  AND p.kind = 'person'
  AND p.namespace_id IS (CASE WHEN CAST(?2 AS TEXT) = '' THEN NULL
    ELSE COALESCE((SELECT pn.id FROM %[1]s.namespaces pn WHERE pn.name = ?2), '') END)
  AND p.deleted_at_ms IS NULL
  AND p.disabled_at_ms IS NULL
  AND p.source = 'local'
  AND p.created_at_ms <= ?1
  AND EXISTS (
    SELECT 1 FROM %[1]s.passkeys pk
    WHERE pk.principal_id = p.id AND pk.suspended_at_ms = 0
      AND pk.created_at_ms <= ?1
  )
  AND EXISTS (
    SELECT 1 FROM %[1]s.grants g
    WHERE g.object_kind = ?3
      AND g.namespace = ?2
      AND (
        (g.object_kind = 'installation' AND g.role IN ('site-administrator', 'account-administrator'))
        OR (g.object_kind = 'namespace' AND g.role = 'admin')
      )
      AND g.revoked_at_ms IS NULL
      AND g.condition IS NULL
      AND g.created_at_ms <= ?1
      AND (
        (g.subject_kind = 'principal' AND g.subject_id = p.id)
        OR (g.subject_kind = 'group' AND EXISTS (
          SELECT 1 FROM %[1]s.group_members m
          JOIN %[1]s.principal_groups pg ON pg.id = m.group_id
          WHERE m.group_id = g.subject_id
            AND m.principal_id = p.id
            AND m.removed_at_ms IS NULL
            AND m.state = 'active'
            AND pg.deleted_at_ms IS NULL
            AND m.added_at_ms <= ?1
            AND pg.created_at_ms <= ?1
        ))
      )
  )`

// workingBreakGlassQuery returns the count query for a schema. The schema is
// one of the fixed constants, so no input reaches the text.
//
// The working break-glass accounts of one scope: an enabled local person of
// the scope with a passkey that is not suspended, and a current grant without
// a condition of an administration role on the scope, directly or through an
// active membership of a group that exists. The scope is the installation
// (empty namespace, grants on the installation) or one namespace (its
// principals, grants on its namespace object). The values come in as
// placeholders. The count does not read the IP allowlists: it does not count
// network reach.
func workingBreakGlassQuery(schema breakGlassSchema) (string, error) {
	switch schema {
	case breakGlassSchemaMain, breakGlassSchemaLive:
		return fmt.Sprintf(workingBreakGlassQueryTemplate, schema), nil
	default:
		return "", fmt.Errorf("count working break-glass accounts: unknown schema %q: %w",
			string(schema), principal.ErrBreakGlassUnavailable)
	}
}

// countWorkingBreakGlass counts the working break-glass accounts of the
// installation at the time at in the schema.
func countWorkingBreakGlass(ctx context.Context, q rowRunner, schema breakGlassSchema, at time.Time) (int64, error) {
	return countWorkingBreakGlassInNamespace(ctx, q, schema, "", at)
}

// breakGlassNamespacesQuery holds the text of the namespaces of one schema
// that hold a break-glass person. %[1]s is the schema. The installation is
// no row: its empty namespace is the scope of CountWorkingBreakGlass.
const breakGlassNamespacesQuery = `SELECT DISTINCT n.name FROM %[1]s.principals p
JOIN %[1]s.namespaces n ON n.id = p.namespace_id
WHERE p.break_glass = 1
  AND p.kind = 'person'
  AND p.deleted_at_ms IS NULL`

// breakGlassNamespaceScopes returns the namespaces of the schema that hold a
// break-glass person, in no order. The schema is one of the fixed constants,
// so no input reaches the text.
func breakGlassNamespaceScopes(ctx context.Context, tx *sql.Tx, schema breakGlassSchema) ([]namespace.Name, error) {
	var text string

	switch schema {
	case breakGlassSchemaMain, breakGlassSchemaLive:
		text = fmt.Sprintf(breakGlassNamespacesQuery, schema)
	default:
		return nil, fmt.Errorf("list the namespaces of the break-glass accounts: unknown schema %q: %w",
			string(schema), principal.ErrBreakGlassUnavailable)
	}

	rows, err := statementOf(text).query(ctx, tx)
	if err != nil {
		return nil, fmt.Errorf("list the namespaces of the break-glass accounts: %w: %w",
			principal.ErrBreakGlassUnavailable, err)
	}

	var (
		out     []namespace.Name
		scanErr error
	)

	func() {
		defer func() {
			if closeErr := rows.Close(); closeErr != nil && scanErr == nil {
				scanErr = fmt.Errorf("list the namespaces of the break-glass accounts: %w: %w",
					principal.ErrBreakGlassUnavailable, closeErr)
			}
		}()

		for rows.Next() {
			var ns string

			if err := rows.Scan(&ns); err != nil {
				scanErr = fmt.Errorf("scan a namespace of the break-glass accounts: %w: %w",
					principal.ErrBreakGlassUnavailable, err)

				return
			}

			out = append(out, namespace.Name(ns))
		}

		if err := rows.Err(); err != nil {
			scanErr = fmt.Errorf("list the namespaces of the break-glass accounts: %w: %w",
				principal.ErrBreakGlassUnavailable, err)
		}
	}()

	if scanErr != nil {
		return nil, scanErr
	}

	return out, nil
}

// countWorkingBreakGlassInNamespace counts the working break-glass accounts of
// the scope ns at the time at in the schema. An empty ns is the installation.
func countWorkingBreakGlassInNamespace(
	ctx context.Context, q rowRunner, schema breakGlassSchema, ns namespace.Name, at time.Time,
) (int64, error) {
	query, queryErr := workingBreakGlassQuery(schema)
	if queryErr != nil {
		return 0, queryErr
	}

	objectKind := grantObjectKindInstallation
	if ns != "" {
		objectKind = grantObjectKindNamespace
	}

	var n int64

	err := statementOf(query).queryRow(ctx, q, codec.Millis(at), string(ns), objectKind).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("count working break-glass accounts: %w: %w", principal.ErrBreakGlassUnavailable, err)
	}

	return n, nil
}

// writeCounter reads the working break-glass count in the transaction of a
// write. It implements the reader of principal.NewBreakGlassWrite.
type writeCounter struct {
	q  *db.Queries
	at time.Time
}

// CountWorkingInScope reads the working count of the scope ns at the time of
// the counter. An empty ns is the installation.
func (c writeCounter) CountWorkingInScope(ctx context.Context, ns namespace.Name) (int64, error) {
	objectKind := grantObjectKindInstallation
	if ns != "" {
		objectKind = grantObjectKindNamespace
	}

	n, err := c.q.CountWorkingBreakGlassPrincipals(ctx, db.CountWorkingBreakGlassPrincipalsParams{
		AtMs: codec.Millis(c.at), Namespace: string(ns), ObjectKind: objectKind,
	})
	if err != nil {
		return 0, fmt.Errorf("count working break-glass accounts: %w: %w", principal.ErrBreakGlassUnavailable, err)
	}

	return n, nil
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
			if errors.Is(err, sql.ErrNoRows) {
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
	ctx context.Context, id string, change func(q *db.Queries) error,
) func(q *db.Queries) error {
	return func(q *db.Queries) error {
		scopes, err := breakGlassGroupScopes(ctx, q, id)
		if err != nil {
			return err
		}

		if len(scopes) == 0 {
			return change(q)
		}

		guards, err := s.enforceBeforeGroupWrite(ctx, q, scopes)
		if err != nil {
			return err
		}

		if err := change(q); err != nil {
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

// savepointBreakGlassGroup is the savepoint of a guarded group write. It holds
// the rows of the write, so that a floor refusal rolls them back and commits
// only the denied entry of the refusal.
const savepointBreakGlassGroup = "break_glass_group_write"

// inBreakGlassGroupTx runs fn and appends e in the transaction of the write.
// When fn refuses with principal.ErrNoWorkingBreakGlass, it rolls the rows of
// fn back to a savepoint, appends the denied entry of the refusal in the same
// transaction, commits and returns the refusal. A failed append, of e or of
// the denied entry, rolls the whole transaction back and returns that error.
func (s *Store) inBreakGlassGroupTx(ctx context.Context, e audit.Entry, fn func(q *db.Queries) error) error {
	// Defense in depth: the HTTP handler and the service build and check the
	// entry too. This check stays so that a new caller of the store cannot
	// write a group change with an invalid entry or an entry of another scope.
	// It does not rely on those layers.
	if err := validServerEntry(e); err != nil {
		return err
	}

	release, err := s.holdWrite(ctx)
	if err != nil {
		return err
	}
	defer release()

	var refusal error

	txErr := s.runTxHandle(ctx, func(tx *sql.Tx, q *db.Queries) error {
		begin := statementOf("SAVEPOINT " + savepointBreakGlassGroup)
		if _, err := begin.exec(ctx, tx); err != nil {
			return fmt.Errorf("start the savepoint of the group write: %w", err)
		}

		fnErr := fn(q)
		if fnErr == nil {
			if _, err := appendAuditEntry(ctx, q, e); err != nil {
				return fmt.Errorf("append audit entry: %w", err)
			}

			return nil
		}

		if !errors.Is(fnErr, principal.ErrNoWorkingBreakGlass) {
			return fnErr
		}

		undo := statementOf("ROLLBACK TO SAVEPOINT " + savepointBreakGlassGroup)
		if _, err := undo.exec(ctx, tx); err != nil {
			return fmt.Errorf("roll back the rows of the refused group write: %w", err)
		}

		refusal = fnErr

		return appendGroupRefusal(ctx, q, e)
	}, s.checkWritable)
	if txErr != nil {
		return txErr
	}

	return refusal
}

// appendGroupRefusal appends the denied entry of a break-glass refusal.
func appendGroupRefusal(ctx context.Context, q *db.Queries, e audit.Entry) error {
	denied := e
	denied.Outcome = audit.OutcomeDenied
	denied.Reason = principal.ReasonNoWorkingBreakGlass

	// Defense in depth: inBreakGlassGroupTx checks the entry before the
	// transaction, and the HTTP handler checks it too. The append of an entry
	// does not refuse another scope, so this check stays so that a new caller
	// cannot write a denied entry that is invalid or of another scope. It does
	// not rely on those layers.
	if err := validServerEntry(denied); err != nil {
		return err
	}

	if _, err := appendAuditEntry(ctx, q, denied); err != nil {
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
