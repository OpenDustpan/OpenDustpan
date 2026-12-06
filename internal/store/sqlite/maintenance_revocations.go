package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"opendustpan.org/opendustpan/internal/store/codec"
	"opendustpan.org/opendustpan/internal/store/sqlite/internal/db"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/maintenance"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// revocation is one write that only reduces access. The store journals it
// while the installation is in maintenance mode, so a restore can apply it
// again after the swap.
type revocation struct {
	// kind is one of the maintenance.Revoked constants.
	kind string
	// target is the ID of the session, token, principal, grant, join token or
	// provider.
	target string
	// endReason is the end reason of a session, empty for the other kinds.
	endReason string
}

// inRevokingTx runs fn and appends e in the scope @server in one control
// transaction: the change and its audit entry commit together, or neither
// does. The control path has no installation state check, so a write that
// only reduces access runs in maintenance mode: incident response must be
// able to end a session or revoke a token at any time. Only a caller whose
// fn can narrow access may use it. A write that grants or widens access uses
// inAuditedTx, which the state check covers.
//
// The transaction journals rev when the installation is in maintenance mode.
// The caller holds the store lock, as for every write, so a restore swap
// waits for the transaction and the journal it copies is complete.
func (s *Store) inRevokingTx(ctx context.Context, e audit.Entry, rev revocation, fn func(q *db.Queries) error) error {
	return s.inRevokingTxOf(ctx, &e, rev, fn)
}

// inRevokingTxOf is inRevokingTx with an entry that fn may change before the
// append, for example to add changes that only the transaction can read. It
// checks the entry again after fn.
func (s *Store) inRevokingTxOf(
	ctx context.Context,
	e *audit.Entry,
	rev revocation,
	fn func(q *db.Queries) error,
) error {
	if err := validServerEntry(*e); err != nil {
		return err
	}

	return s.inControlTx(ctx, func(q *db.Queries) error {
		if err := journalRevocation(ctx, q, rev, *e); err != nil {
			return err
		}

		if err := fn(q); err != nil {
			return err
		}

		if err := validServerEntry(*e); err != nil {
			return err
		}

		if _, err := appendAuditEntry(ctx, q, *e); err != nil {
			return fmt.Errorf("append audit entry: %w", err)
		}

		return nil
	})
}

// inRevokingFencedTx is inRevokingTx for a revocation in the namespace of
// fence: it checks the fence in the transaction and appends e to the chain of
// that namespace, with no installation state check.
func (s *Store) inRevokingFencedTx(
	ctx context.Context, fence namespace.Fence, e audit.Entry, rev revocation, fn func(q *db.Queries) error,
) error {
	if err := e.Validate(); err != nil {
		return fmt.Errorf("audit entry: %w", err)
	}

	if e.Namespace != fence.Namespace {
		return fmt.Errorf("%w: entry names %q, fence names %q",
			audit.ErrInvalidEntry, e.Namespace, fence.Namespace)
	}

	return s.inControlFencedTx(ctx, fence, func(q *db.Queries) error {
		if err := journalRevocation(ctx, q, rev, e); err != nil {
			return err
		}

		if err := fn(q); err != nil {
			return err
		}

		if _, err := appendAuditEntry(ctx, q, e); err != nil {
			return fmt.Errorf("append audit entry: %w", err)
		}

		return nil
	})
}

// journalRevocation journals rev in the transaction of q when the
// installation is in maintenance mode. In normal operation it writes nothing.
func journalRevocation(ctx context.Context, q *db.Queries, rev revocation, e audit.Entry) error {
	err := q.RecordMaintenanceRevocation(ctx, db.RecordMaintenanceRevocationParams{
		Kind: rev.kind, Target: rev.target, EndReason: rev.endReason, Actor: e.Subject, Object: e.Object,
		AtMs: codec.Millis(e.At),
	})
	if err != nil {
		return fmt.Errorf("journal revocation: %w", err)
	}

	return nil
}

// clearJournalOnEnter starts a new stay in maintenance mode when next is
// maintenance: it clears the journal of revocations, in the transaction of q
// and before the state changes. It clears nothing when the state is
// maintenance already, so a second enter keeps the journal of the stay.
func clearJournalOnEnter(ctx context.Context, q *db.Queries, next maintenance.State) error {
	if next != maintenance.StateMaintenance {
		return nil
	}

	if err := q.ClearMaintenanceRevocationsOnEnter(ctx); err != nil {
		return fmt.Errorf("store installation state sqlite database: %w", maintenance.ErrUnavailable)
	}

	return nil
}

// replayStep is one statement of the replay of a revocation. params names
// the parameters of the statement, in order: ?1 the target, ?2 the time in
// Unix milliseconds, ?3 the actor or the end reason. Each step names its own
// set, so a step never gets a parameter that its statement does not use.
type replayStep struct {
	sql    string
	params paramSet
}

// errReplayParams is the error of a replay step with no valid parameter set.
var errReplayParams = errors.New("replay step has no valid parameter set")

// paramSet is the list of parameters of a replay statement. The zero value is
// not a valid set: a step that names no set fails the replay.
type paramSet int

// The parameter sets of the replay statements.
const (
	paramsUnset paramSet = iota
	paramsTarget
	paramsTargetTime
	paramsTargetTimeActor
	paramsTargetTimeEndReason
)

// args returns the parameters of the step for the journal row r, or an error
// for a step with no valid parameter set.
func (st replayStep) args(r maintenance.Revocation) ([]any, error) {
	switch st.params {
	case paramsTarget:
		return []any{r.Target}, nil
	case paramsTargetTime:
		return []any{r.Target, codec.Millis(r.At)}, nil
	case paramsTargetTimeActor:
		return []any{r.Target, codec.Millis(r.At), r.Actor}, nil
	case paramsTargetTimeEndReason:
		return []any{r.Target, codec.Millis(r.At), r.EndReason}, nil
	case paramsUnset:
		return nil, fmt.Errorf("%w: the step names none", errReplayParams)
	default:
		return nil, fmt.Errorf("%w: %d", errReplayParams, st.params)
	}
}

// replayPlan returns the statements that apply a revocation of kind to the
// staged file (main), or false for an unknown kind. The first statement is the
// one that tells whether the staged data held a live row: the replay writes an
// audit entry only when it changed that row. Every statement only ends,
// revokes or disables, and only where the staged row is still live, so a
// replay never grants access and a second replay changes nothing. A target
// that the backup does not hold matches no row.
func replayPlan(kind string) ([]replayStep, bool) {
	switch kind {
	case maintenance.RevokedSession:
		return []replayStep{
			{
				sql:    `UPDATE main.sessions SET ended_at_ms = ?2, end_reason = ?3 WHERE id = ?1 AND ended_at_ms IS NULL`,
				params: paramsTargetTimeEndReason,
			},
		}, true
	case maintenance.RevokedToken:
		return []replayStep{
			{
				sql:    `UPDATE main.access_tokens SET revoked_at_ms = ?2 WHERE id = ?1 AND revoked_at_ms IS NULL`,
				params: paramsTargetTime,
			},
		}, true
	case maintenance.RevokedPrincipal:
		return []replayStep{
			// The last enabled break-glass account of a scope stays enabled,
			// as in DisablePrincipal: a restore must not leave the installation
			// or a namespace with no way in. The count is in the scope of the
			// target only (its namespace, or the installation when it is
			// empty): an account of another scope does not let the replay
			// disable the last one of this scope. Defense in depth: the floor
			// check of the swap counts working accounts after the replay too;
			// this condition stays so that the replay alone never disables the
			// last enabled account of a scope.
			{sql: `UPDATE main.principals SET disabled_at_ms = ?2, updated_at_ms = ?2
WHERE id = ?1 AND deleted_at_ms IS NULL AND disabled_at_ms IS NULL
  AND (break_glass = 0 OR EXISTS (
    SELECT 1 FROM main.principals o
    WHERE o.id <> principals.id AND o.break_glass = 1 AND o.kind = 'person' AND o.namespace = principals.namespace
      AND o.deleted_at_ms IS NULL AND o.disabled_at_ms IS NULL
  ))`, params: paramsTargetTime},
		}, true
	case maintenance.RevokedTempAdmin:
		return tempAdminPlan(), true
	case maintenance.RevokedGrant:
		return []replayStep{
			{
				sql:    `UPDATE main.grants SET revoked_at_ms = ?2, revoked_by = ?3 WHERE id = ?1 AND revoked_at_ms IS NULL`,
				params: paramsTargetTimeActor,
			},
		}, true
	case maintenance.RevokedJoinToken:
		return []replayStep{
			{sql: `UPDATE main.runner_join_tokens SET revoked_at_ms = ?2
WHERE id = ?1 AND revoked_at_ms = 0 AND used_at_ms = 0`, params: paramsTargetTime},
		}, true
	case maintenance.RevokedProvider:
		return []replayStep{
			{sql: `UPDATE main.sign_in_providers SET enabled = 0, updated_at_ms = ?2, version = version + 1
WHERE provider_id = ?1 AND enabled = 1`, params: paramsTargetTime},
			{
				sql: `UPDATE main.sessions SET ended_at_ms = ?2, end_reason = ?3
WHERE ended_at_ms IS NULL AND principal_id IN (
  SELECT id FROM main.principals WHERE substr(subject, 1, length(?1) + 1) = ?1 || ':')`,
				params: paramsTargetTimeEndReason,
			},
		}, true
	case maintenance.RevokedRunner:
		// The retire ends the live claims of the runner, as Runners.Retire
		// does. The first statement tells whether the staged runner was live.
		return []replayStep{
			{
				sql:    `UPDATE main.runners SET retired_at_ms = ?2 WHERE id = ?1 AND retired_at_ms = 0`,
				params: paramsTargetTime,
			},
			{sql: `UPDATE main.durable_operations SET claim_owner = NULL, claim_expires_at_ms = 0
WHERE state = 'running' AND claim_owner = ?1`, params: paramsTarget},
		}, true
	default:
		return nil, false
	}
}

// tempAdminPlan returns the statements of the replay of the expiry of a
// temporary administrator: the whole expiry, as ExpireTempAdmin does it.
func tempAdminPlan() []replayStep {
	// keptTarget holds when step 1 kept the target: it is an enabled break-glass
	// account and no other enabled break-glass account is in its scope. The
	// account then keeps its grants, group memberships and tokens, so that it
	// can still sign in. Defense in depth: step 1 has the same scope term; this
	// condition stays so that a later step never takes away the access of the
	// last working account, even if step 1 changes.
	const keptTarget = `
  AND NOT EXISTS (
    SELECT 1 FROM main.principals t
    WHERE t.id = ?1 AND t.break_glass = 1 AND t.deleted_at_ms IS NULL AND t.disabled_at_ms IS NULL
      AND NOT EXISTS (
        SELECT 1 FROM main.principals o
        WHERE o.id <> t.id AND o.break_glass = 1 AND o.kind = 'person' AND o.namespace = t.namespace
          AND o.deleted_at_ms IS NULL AND o.disabled_at_ms IS NULL
      )
  )`

	return []replayStep{
		{
			sql:    `UPDATE main.temp_admins SET ended_at_ms = ?2 WHERE principal_id = ?1 AND ended_at_ms IS NULL`,
			params: paramsTargetTime,
		},
		// The last enabled break-glass account of a scope stays enabled, as in
		// the replay of a disable of a principal. Defense in depth: the floor
		// check of the swap cannot see a scope that had no working account
		// before the restore, and the expiry of a temporary administrator
		// does not refuse a break-glass target; this condition stays so that
		// the replay alone never disables the last enabled account of a scope.
		{sql: `UPDATE main.principals SET disabled_at_ms = ?2
WHERE id = ?1 AND deleted_at_ms IS NULL AND disabled_at_ms IS NULL
  AND (break_glass = 0 OR EXISTS (
    SELECT 1 FROM main.principals o
    WHERE o.id <> principals.id AND o.break_glass = 1 AND o.kind = 'person' AND o.namespace = principals.namespace
      AND o.deleted_at_ms IS NULL AND o.disabled_at_ms IS NULL
  ))`, params: paramsTargetTime},
		{
			sql: `UPDATE main.grants SET revoked_at_ms = ?2, revoked_by = ?3
WHERE subject_kind = '` + string(access.SubjectPrincipal) + `' AND subject_id = ?1 AND revoked_at_ms IS NULL` + keptTarget,
			params: paramsTargetTimeActor,
		},
		{
			sql:    `UPDATE main.group_members SET removed_at_ms = ?2 WHERE principal_id = ?1 AND removed_at_ms IS NULL` + keptTarget,
			params: paramsTargetTime,
		},
		{
			sql: `UPDATE main.access_tokens SET revoked_at_ms = ?2
WHERE principal_id = ?1 AND revoked_at_ms IS NULL AND disabled_at_ms IS NULL AND expires_at_ms > ?2` + keptTarget,
			params: paramsTargetTime,
		},
	}
}

// readJournal returns the rows of the revocation journal of the staged file
// in the order they were written.
func readJournal(ctx context.Context, tx *sql.Tx) ([]maintenance.Revocation, error) {
	const query = `SELECT id, kind, target, end_reason, actor, object, at_ms
FROM main.maintenance_revocations ORDER BY id`

	rows, err := tx.QueryContext(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("read revocation journal: %w", err)
	}

	defer func() {
		if closeErr := rows.Close(); closeErr != nil {
			_ = closeErr
		}
	}()

	var out []maintenance.Revocation

	for rows.Next() {
		var (
			r  maintenance.Revocation
			ms int64
		)

		if err := rows.Scan(&r.ID, &r.Kind, &r.Target, &r.EndReason, &r.Actor, &r.Object, &ms); err != nil {
			return nil, fmt.Errorf("read revocation journal: %w", err)
		}

		r.At = codec.FromMillis(ms)
		out = append(out, r)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read revocation journal: %w", err)
	}

	return out, nil
}

// replayRevocations applies the journal to the staged file, in tx, and
// appends one audit entry in the scope @server for each revocation that
// changed a staged row. It runs after copyControlTables, which brings the live
// journal into the staged file, and after writeStagedBookkeeping, which keeps
// the chain state. The restored log replaces the live log, so the entries of
// the original revocations are gone from it. A row of the journal that fails
// its checks (an unknown kind, a target that is not an ID) changes nothing
// and gets an entry with the outcome denied.
func replayRevocations(ctx context.Context, tx *sql.Tx) error {
	journal, err := readJournal(ctx, tx)
	if err != nil {
		return err
	}

	q := db.New(tx)

	for _, r := range journal {
		entry, err := replayRevocation(ctx, tx, r)
		if err != nil {
			return err
		}

		if entry == nil {
			continue
		}

		if _, err := appendAuditEntry(ctx, q, *entry); err != nil {
			return fmt.Errorf("append replay audit entry: %w", err)
		}
	}

	return nil
}

// replayRevocation applies one journal row in tx. It returns the audit entry
// to append, or nil when the staged data held nothing live to change.
func replayRevocation(ctx context.Context, tx *sql.Tx, r maintenance.Revocation) (*audit.Entry, error) {
	if err := r.Validate(); err != nil {
		return checkedReplayEntry(r, err)
	}

	plan, known := replayPlan(r.Kind)
	if !known {
		return checkedReplayEntry(r, fmt.Errorf("%w: unknown kind %q", maintenance.ErrInvalidRevocation, r.Kind))
	}

	applied, err := applyReplayPlan(ctx, tx, r, plan)
	if err != nil {
		return nil, err
	}

	// A disable of a principal that changed no row, or an expiry of a temporary
	// administrator that changed its row, may have left a break-glass account
	// enabled as the last one of its scope.
	if (!applied && r.Kind == maintenance.RevokedPrincipal) || (applied && r.Kind == maintenance.RevokedTempAdmin) {
		entry, kept, err := keptBreakGlassEntry(ctx, tx, r)
		if err != nil {
			return nil, err
		}

		if kept {
			return &entry, nil
		}
	}

	if !applied {
		return nil, nil //nolint:nilnil // No staged row changed: the caller appends no entry.
	}

	return checkedReplayEntry(r, nil)
}

// applyReplayPlan runs the statements of plan for r and reports whether the
// first one changed a staged row.
func applyReplayPlan(ctx context.Context, tx *sql.Tx, r maintenance.Revocation, plan []replayStep) (bool, error) {
	applied := false

	for i, step := range plan {
		args, err := step.args(r)
		if err != nil {
			return false, fmt.Errorf("replay revocation %d (%s): %w", r.ID, r.Kind, err)
		}

		res, err := tx.ExecContext(ctx, step.sql, args...)
		if err != nil {
			return false, fmt.Errorf("replay revocation %d (%s): %w", r.ID, r.Kind, err)
		}

		n, err := res.RowsAffected()
		if err != nil {
			return false, fmt.Errorf("replay revocation %d (%s): %w", r.ID, r.Kind, err)
		}

		if i == 0 && n > 0 {
			applied = true
		}
	}

	return applied, nil
}

// keptBreakGlassEntry returns the entry of a replayed disable that changed no
// row. When the target is an enabled break-glass account of the staged data,
// of the installation or of a namespace, the conditional update kept it as
// the last one of its scope: the entry has the outcome denied and the reason
// principal.no-working-break-glass. Otherwise the target was disabled, ended
// or not in the staged data, and kept is false.
func keptBreakGlassEntry(ctx context.Context, tx *sql.Tx, r maintenance.Revocation) (audit.Entry, bool, error) {
	var none audit.Entry

	n, err := db.New(tx).CountEnabledBreakGlassTarget(ctx, r.Target)
	if err != nil {
		return none, false, fmt.Errorf("replay revocation %d (%s): %w", r.ID, r.Kind, err)
	}

	if n == 0 {
		return none, false, nil
	}

	entry := r.KeptEntry(maintenance.ReasonNoWorkingBreakGlass)
	if err = entry.Validate(); err != nil {
		return none, false, fmt.Errorf("replay revocation %d: %w", r.ID, err)
	}

	return entry, true, nil
}

// checkedReplayEntry returns the replay entry of r after Validate accepts it,
// or the fixed denied entry. A row that passed its own checks has already
// ended its target: a revocation only narrows access, so a failed entry
// never undoes it.
func checkedReplayEntry(r maintenance.Revocation, invalid error) (*audit.Entry, error) {
	entry, err := r.CheckedReplayEntry(invalid, audit.Entry.Validate)
	if err != nil {
		return nil, fmt.Errorf("replay revocation %d: %w", r.ID, err)
	}

	return &entry, nil
}
