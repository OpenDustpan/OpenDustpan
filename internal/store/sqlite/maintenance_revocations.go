package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"opendustpan.org/opendustpan/internal/store/codec"
	"opendustpan.org/opendustpan/internal/store/sqlite/internal/db"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/backup"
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

// replayStep is one statement of the replay of a revocation: a call of a query
// that sqlc generates, with the parameters of the journal row. It returns the
// number of rows that the statement changed. The generated parameter struct
// names each parameter, so a step cannot give a statement more or fewer
// parameters than it has.
type replayStep func(ctx context.Context, q *db.Queries, r maintenance.Revocation) (int64, error)

// replayPlan returns the statements that apply a revocation of kind to the
// staged file, or false for an unknown kind. The first statement is the
// one that tells whether the staged data held a live row: the replay writes an
// audit entry only when it changed that row. Every statement only ends,
// revokes or disables, and only where the staged row is still live, so a
// replay never grants access and a second replay changes nothing. A target
// that the backup does not hold matches no row.
func replayPlan(kind string) ([]replayStep, bool) {
	switch kind {
	case maintenance.RevokedSession:
		// Defense in depth: endStagedSessions ends every session of the restore
		// after the replay. This step stays and does not rely on it. It also
		// keeps the time and the reason of the end that a person made.
		return []replayStep{replayEndSession}, true
	case maintenance.RevokedToken:
		return []replayStep{replayRevokeToken}, true
	case maintenance.RevokedPrincipal:
		return []replayStep{replayDisablePrincipal}, true
	case maintenance.RevokedTempAdmin:
		return tempAdminPlan(), true
	case maintenance.RevokedGrant:
		return []replayStep{replayRevokeGrant}, true
	case maintenance.RevokedJoinToken:
		return []replayStep{replayRevokeJoinToken}, true
	case maintenance.RevokedProvider:
		return []replayStep{replayDisableProvider, replayEndProviderSessions}, true
	case maintenance.RevokedRunner:
		// The retire ends the live claims of the runner, as Runners.Retire
		// does. The first statement tells whether the staged runner was live.
		return []replayStep{replayRetireRunner, replayReleaseRunnerClaims}, true
	default:
		return nil, false
	}
}

// tempAdminPlan returns the statements of the replay of the expiry of a
// temporary administrator: the whole expiry, as ExpireTempAdmin does it.
func tempAdminPlan() []replayStep {
	return []replayStep{
		replayEndTempAdmin,
		replayTempAdminDisablePrincipal,
		replayTempAdminRevokeGrants,
		replayTempAdminRemoveMemberships,
		replayTempAdminRevokeTokens,
	}
}

func replayEndSession(ctx context.Context, q *db.Queries, r maintenance.Revocation) (int64, error) {
	return q.ReplayEndSession(ctx, db.ReplayEndSessionParams{
		AtMs: codec.Millis(r.At), EndReason: r.EndReason, Target: r.Target,
	})
}

func replayRevokeToken(ctx context.Context, q *db.Queries, r maintenance.Revocation) (int64, error) {
	return q.ReplayRevokeToken(ctx, db.ReplayRevokeTokenParams{AtMs: codec.Millis(r.At), Target: r.Target})
}

func replayDisablePrincipal(ctx context.Context, q *db.Queries, r maintenance.Revocation) (int64, error) {
	return q.ReplayDisablePrincipal(ctx, db.ReplayDisablePrincipalParams{AtMs: codec.Millis(r.At), Target: r.Target})
}

func replayRevokeGrant(ctx context.Context, q *db.Queries, r maintenance.Revocation) (int64, error) {
	return q.ReplayRevokeGrant(ctx, db.ReplayRevokeGrantParams{
		AtMs: codec.Millis(r.At), RevokedBy: r.Actor, Target: r.Target,
	})
}

func replayRevokeJoinToken(ctx context.Context, q *db.Queries, r maintenance.Revocation) (int64, error) {
	return q.ReplayRevokeJoinToken(ctx, db.ReplayRevokeJoinTokenParams{AtMs: codec.Millis(r.At), Target: r.Target})
}

func replayDisableProvider(ctx context.Context, q *db.Queries, r maintenance.Revocation) (int64, error) {
	return q.ReplayDisableProvider(ctx, db.ReplayDisableProviderParams{AtMs: codec.Millis(r.At), Target: r.Target})
}

func replayEndProviderSessions(ctx context.Context, q *db.Queries, r maintenance.Revocation) (int64, error) {
	return q.ReplayEndProviderSessions(ctx, db.ReplayEndProviderSessionsParams{
		AtMs: codec.Millis(r.At), EndReason: r.EndReason, Target: r.Target,
	})
}

func replayRetireRunner(ctx context.Context, q *db.Queries, r maintenance.Revocation) (int64, error) {
	return q.ReplayRetireRunner(ctx, db.ReplayRetireRunnerParams{AtMs: codec.Millis(r.At), Target: r.Target})
}

func replayReleaseRunnerClaims(ctx context.Context, q *db.Queries, r maintenance.Revocation) (int64, error) {
	return q.ReplayReleaseRunnerClaims(ctx, r.Target)
}

func replayEndTempAdmin(ctx context.Context, q *db.Queries, r maintenance.Revocation) (int64, error) {
	return q.ReplayEndTempAdmin(ctx, db.ReplayEndTempAdminParams{AtMs: codec.Millis(r.At), Target: r.Target})
}

func replayTempAdminDisablePrincipal(ctx context.Context, q *db.Queries, r maintenance.Revocation) (int64, error) {
	return q.ReplayTempAdminDisablePrincipal(ctx, db.ReplayTempAdminDisablePrincipalParams{
		AtMs: codec.Millis(r.At), Target: r.Target,
	})
}

func replayTempAdminRevokeGrants(ctx context.Context, q *db.Queries, r maintenance.Revocation) (int64, error) {
	return q.ReplayTempAdminRevokeGrants(ctx, db.ReplayTempAdminRevokeGrantsParams{
		AtMs: codec.Millis(r.At), RevokedBy: r.Actor, Target: r.Target,
	})
}

func replayTempAdminRemoveMemberships(ctx context.Context, q *db.Queries, r maintenance.Revocation) (int64, error) {
	return q.ReplayTempAdminRemoveMemberships(ctx, db.ReplayTempAdminRemoveMembershipsParams{
		AtMs: codec.Millis(r.At), Target: r.Target,
	})
}

func replayTempAdminRevokeTokens(ctx context.Context, q *db.Queries, r maintenance.Revocation) (int64, error) {
	return q.ReplayTempAdminRevokeTokens(ctx, db.ReplayTempAdminRevokeTokensParams{
		AtMs: codec.Millis(r.At), Target: r.Target,
	})
}

// readJournal returns the rows of the revocation journal of the staged file
// in the order they were written.
func readJournal(ctx context.Context, tx *sql.Tx) ([]maintenance.Revocation, error) {
	rows, err := db.New(tx).ReadMaintenanceRevocations(ctx)
	if err != nil {
		return nil, fmt.Errorf("read revocation journal: %w", err)
	}

	out := make([]maintenance.Revocation, 0, len(rows))

	for i := range rows {
		out = append(out, maintenance.Revocation{
			ID: rows[i].ID, Kind: rows[i].Kind, Target: rows[i].Target, EndReason: rows[i].EndReason,
			Actor: rows[i].Actor, Object: rows[i].Object, At: codec.FromMillis(rows[i].AtMs),
		})
	}

	return out, nil
}

// errReplayShadow reports an object in the temporary schema of the connection of
// the replay. SQLite searches the temporary schema before main, so a temporary
// table of the name of a replay table would take its place, and the replay would
// change nothing and say nothing.
var errReplayShadow = errors.New("the replay connection has an object in its temporary schema")

// tempObjectCount counts the objects of the temporary schema. It is the one
// statement of the replay that is not a sqlc query: sqlc does not know the
// table sqlite_temp_schema, so it cannot generate this statement.
const tempObjectCount = `SELECT COUNT(*) FROM sqlite_temp_schema`

// refuseTempShadows fails closed when the temporary schema of the connection of
// tx holds an object. The replay queries name no schema (sqlc refuses a
// schema name), so they find a table in the temporary schema first, then in
// main, then in an attached database. The attached live database comes after
// main and takes no place of a table of main.
//
// Defense in depth: the connection of a restore makes no temporary object, and
// a backup file cannot make one. This check stays so that a later change of the
// connection cannot make a revocation vanish in silence. It does not rely on
// that.
func refuseTempShadows(ctx context.Context, tx *sql.Tx) error {
	var n int64

	if err := statementOf(tempObjectCount).queryRow(ctx, tx).Scan(&n); err != nil {
		return fmt.Errorf("count the temporary objects of the replay connection: %w", err)
	}

	if n != 0 {
		return fmt.Errorf("%w: %d objects", errReplayShadow, n)
	}

	return nil
}

// replayRevocations applies the journal to the staged file, in tx, and
// appends one audit entry in the scope @server for each revocation that
// changed a staged row. It runs after copyControlTables, which brings the live
// journal into the staged file, and after writeStagedBookkeeping, which keeps
// the chain state. The restored log replaces the live log, so the entries of
// the original revocations are gone from it. A row of the journal that fails
// its checks (an unknown kind, a target that is not an ID) changes nothing
// and gets an entry with the outcome denied.
func replayRevocations(ctx context.Context, tx *sql.Tx, restore backup.RestoreID) error {
	if err := refuseTempShadows(ctx, tx); err != nil {
		return err
	}

	journal, err := readJournal(ctx, tx)
	if err != nil {
		return err
	}

	q := db.New(tx)

	for _, r := range journal {
		entry, err := replayRevocation(ctx, tx, r, restore)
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
func replayRevocation(
	ctx context.Context,
	tx *sql.Tx,
	r maintenance.Revocation,
	restore backup.RestoreID,
) (*audit.Entry, error) {
	if err := r.Validate(); err != nil {
		return checkedReplayEntry(r, err)
	}

	plan, known := replayPlan(r.Kind)
	if !known {
		return checkedReplayEntry(r, fmt.Errorf("%w: unknown kind %q", maintenance.ErrInvalidRevocation, r.Kind))
	}

	changes, err := applyReplayPlan(ctx, tx, r, plan)
	if err != nil {
		return nil, err
	}

	// A disable of a principal that changed no row, or an expiry of a temporary
	// administrator that changed its row, may have left a break-glass account
	// enabled as the last one of its scope.
	if changes.mayKeepAccount(r.Kind) {
		entry, kept, err := keptBreakGlassEntry(ctx, tx, r)
		if err != nil {
			return nil, err
		}

		if kept {
			return &entry, nil
		}
	}

	if changes.disabled && changes.applied {
		return replayChangedAccount(ctx, db.New(tx), r, restore)
	}
	if !changes.applied {
		return nil, nil //nolint:nilnil // No staged row changed: the caller appends no entry.
	}

	return checkedReplayEntry(r, nil)
}

func replayChangedAccount(
	ctx context.Context,
	q *db.Queries,
	r maintenance.Revocation,
	restore backup.RestoreID,
) (*audit.Entry, error) {
	entry, err := checkedReplayEntry(r, nil)
	if err != nil {
		return nil, err
	}
	if noticeErr := replayDisableNotice(ctx, q, r, restore, entry); noticeErr != nil {
		return nil, noticeErr
	}
	return entry, nil
}

type replayChanges struct{ applied, disabled bool }

func (c replayChanges) mayKeepAccount(kind string) bool {
	return (!c.applied && kind == maintenance.RevokedPrincipal) || (c.applied && kind == maintenance.RevokedTempAdmin)
}

// applyReplayPlan runs the statements of plan for r and reports whether the
// first one changed a staged row.
func applyReplayPlan(
	ctx context.Context,
	tx *sql.Tx,
	r maintenance.Revocation,
	plan []replayStep,
) (replayChanges, error) {
	var changes replayChanges
	q := db.New(tx)

	for i, step := range plan {
		n, err := step(ctx, q, r)
		if err != nil {
			return replayChanges{}, fmt.Errorf("replay revocation %d (%s): %w", r.ID, r.Kind, err)
		}

		if i == 0 {
			changes.applied = n > 0
			changes.disabled = changes.applied && r.Kind == maintenance.RevokedPrincipal
		}
		// The second step of tempAdminPlan disables the account. Ending
		// its temporary record alone must never produce a disable notice.
		if i == 1 && r.Kind == maintenance.RevokedTempAdmin {
			changes.disabled = n > 0
		}
	}
	// Defense in depth: a restored account can lack a live
	// temporary record. A disable must never skip its notice.
	if changes.disabled && !changes.applied {
		return changes, checkOrphanExpiry(ctx, q, r.Target)
	}
	return changes, nil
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
