package postgres

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"math/big"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"opendustpan.org/opendustpan/internal/store/codec"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/auditlock"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/db"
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
// The transaction takes the advisory lock of the scope first, as every
// audited change does. Then it journals rev when the installation is in
// maintenance mode. The journal insert queues behind the lock that a restore
// takes on the journal for its swap, so the change that follows lands in the
// restored schema, never in the one that the swap drops.
func (s *Store) inRevokingTx(ctx context.Context, e audit.Entry, rev revocation, fn func(q *db.Queries) error) error {
	return s.inRevokingTxOf(ctx, &e, rev, func(tx serverAuditTx) error { return fn(tx.q) })
}

// inRevokingTxOf is inRevokingTx with an entry that fn may change before the
// append, for example to add changes that only the transaction can read. It
// checks the entry again after fn.
func (s *Store) inRevokingTxOf(
	ctx context.Context,
	e *audit.Entry,
	rev revocation,
	fn func(tx serverAuditTx) error,
) error {
	if err := validServerEntry(*e); err != nil {
		return err
	}

	return runServerAuditTx(ctx, s.inControlTx, func(tx serverAuditTx) error {
		// The lock of runServerAuditTx comes before fn on purpose. It also
		// serializes the writes that count other rows in the same
		// transaction: the disable of a principal checks the last site
		// administrator and the last enabled break-glass account. Under READ
		// COMMITTED, two such writes without it both pass the check.
		if err := journalRevocation(ctx, tx.q, rev, *e); err != nil {
			return err
		}

		if err := fn(tx); err != nil {
			return err
		}

		if err := validServerEntry(*e); err != nil {
			return err
		}

		if _, err := appendServerEntry(ctx, tx, *e); err != nil {
			return fmt.Errorf("append audit entry: %w", err)
		}

		return nil
	})
}

// inRevokingFencedTx is inRevokingTx for a revocation in the namespace of
// fence: it appends e to the chain of that namespace and checks the fence
// with the namespace row held FOR UPDATE, as inLockedFencedAuditedTx does,
// with no installation state check. It takes the advisory lock of @server
// first, so a revocation orders with the writes of the installation, then
// the namespace row. No transaction takes the lock after a namespace row.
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

	return runServerAuditTx(ctx, s.inControlTx, func(tx serverAuditTx) error {
		if err := journalRevocation(ctx, tx.q, rev, e); err != nil {
			return err
		}

		locked, err := auditlock.Fence(ctx, tx.open, fence)
		if err != nil {
			return err
		}

		if err := fn(tx.q); err != nil {
			return err
		}

		if _, err := appendAuditEntry(ctx, locked, e); err != nil {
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

const swapWarningDelay = 500 * time.Millisecond

// A holderWait spans all lock attempts and the delays between them.
// The timer can fire during either one. The first attempt starts the clock.
type holderWait struct {
	start  time.Time
	timer  *time.Timer
	warn   func()
	warned chan struct{}
}

func newHolderWait(ctx context.Context, logger *slog.Logger) *holderWait {
	w := &holderWait{start: time.Now(), timer: nil, warn: nil, warned: make(chan struct{})}
	w.warn = func() {
		defer close(w.warned)
		// The fence check follows the lock. Do not log any caller or row data.
		logger.WarnContext(ctx, "Restore has waited 500 ms for the swap lock. A backup can hold this lock.")
	}
	w.timer = time.AfterFunc(swapWarningDelay, w.warn)

	return w
}

// swapWait is the wait of one swap for the swap lock, over all its attempts.
// A nil logger logs nothing. locked says that an attempt got the lock.
type swapWait struct {
	logger *slog.Logger
	holder *holderWait
	locked bool
}

// begin starts the clock at the first attempt.
func (w *swapWait) begin(ctx context.Context) {
	if w.logger != nil && w.holder == nil {
		w.holder = newHolderWait(ctx, w.logger)
	}
}

// try runs lock, one attempt for the swap lock. The clock runs from the first
// attempt until lock returns nil. The work of the swap that follows is no wait,
// so no warning comes for it.
func (w *swapWait) try(ctx context.Context, lock func() error) error {
	w.begin(ctx)

	if err := lock(); err != nil {
		return err
	}

	w.locked = true
	w.end()

	return nil
}

// end stops the clock when the swap has the lock or ends without it.
func (w *swapWait) end() {
	if w.holder != nil {
		w.holder.stop()
		w.logger, w.holder = nil, nil
	}
}

// stop joins a callback that already started, so it cannot outlive the wait.
func (w *holderWait) stop() {
	if !w.timer.Stop() {
		<-w.warned
	} else if time.Since(w.start) >= swapWarningDelay {
		// The timer was due, but the scheduler had not started the callback.
		w.warn()
	}
}

// lockSwap tries one time to take the swap lock in ACCESS EXCLUSIVE mode for
// the rest of the swap transaction tx. The lock is the revocation journal, in
// the control schema, which the swap never renames. A swap takes it before it
// touches a live table:
//
//   - A snapshot read takes the same lock in ACCESS SHARE mode before its
//     snapshot (see inSnapshotTx). So the swap waits for each snapshot read in
//     flight, while it holds no live table, and a snapshot read that starts
//     later waits for the swap to commit. A read cannot deadlock with the
//     swap, and it cannot see the swapped tables without the changes of the
//     swap.
//   - A write to the journal waits until tx ends, and tx waits for the writes
//     in flight, so the replay reads every journaled revocation and no later
//     one lands in the schema that the swap drops.
//
// A waiting ACCESS EXCLUSIVE request makes PostgreSQL queue every later
// snapshot read behind it. So lockSwap makes one attempt with a short lock
// timeout, and a failed attempt leaves the queue. It then returns
// errSwapLockHeld, and swapStaging ends tx and tries again in a new
// transaction. lockSwap does not try again in tx: tx holds the advisory lock
// of the scope @server. The start of an instance and each write that
// maintenance mode allows, for example a revocation, take that lock too, and
// would wait until the long snapshot read ends.
func lockSwap(ctx context.Context, tx pgx.Tx, live string, wait *swapWait) error {
	var previous string
	if err := statementOf("SELECT current_setting('lock_timeout')").queryRow(ctx, tx).Scan(&previous); err != nil {
		return fmt.Errorf("read lock timeout: %w", err)
	}

	set := statementOf("SELECT set_config('lock_timeout', $1, true)")
	timeout := strconv.FormatInt(swapLockTimeout.Milliseconds(), 10) + "ms"

	if _, err := set.exec(ctx, tx, timeout); err != nil {
		return fmt.Errorf("set lock timeout: %w", err)
	}

	lock := statementOf("LOCK TABLE " + swapLockTable(live) + " IN ACCESS EXCLUSIVE MODE")

	err := wait.try(ctx, func() error {
		_, lockErr := lock.exec(ctx, tx)

		return lockErr
	})
	if err != nil {
		if ctx.Err() != nil {
			return errSwapLockBusy(ctx)
		}

		if isLockTimeout(err) {
			return errSwapLockHeld
		}

		return fmt.Errorf("lock restore swap: %w", err)
	}

	// The attempt set the timeout for this transaction. Put the
	// earlier value back for the rest of the swap.
	if _, err := set.exec(ctx, tx, previous); err != nil {
		return fmt.Errorf("restore lock timeout: %w", err)
	}

	return nil
}

// errSwapLockHeld reports one attempt of lockSwap that ended at its lock
// timeout. The transaction of the attempt changed nothing.
var errSwapLockHeld = errors.New("lock restore swap: a snapshot read holds the lock")

// retrySwapLock runs attempt until it returns nil or an error other than
// errSwapLockHeld, with backoff and jitter between the attempts. Each attempt
// is a whole transaction, so the swap holds no lock and no connection between
// two attempts. When ctx ends before an attempt gets the lock, it returns an
// error that names the cause: a long snapshot read, for example a backup.
func retrySwapLock(ctx context.Context, wait *swapWait, attempt func() error) error {
	backoff := swapLockBackoffStart

	for held := false; ; {
		err := attempt()

		held = held || errors.Is(err, errSwapLockHeld)

		// The context can end inside an attempt, as a wait or as a driver
		// error. Then the lock is still held by a long read. After the swap
		// got the lock, its own error is the one to report.
		if held && !wait.locked && ctx.Err() != nil {
			return errSwapLockBusy(ctx)
		}

		if !errors.Is(err, errSwapLockHeld) {
			return err
		}

		select {
		case <-time.After(swapJitter(backoff)):
		case <-ctx.Done():
			return errSwapLockBusy(ctx)
		}

		backoff = min(backoff*backoffGrowth, swapLockBackoffMax)
	}
}

// swapJitter returns a wait from half of backoff to backoff. The jitter keeps
// two restores from retrying in step. When the random source fails, it
// returns half of backoff, with no jitter.
func swapJitter(backoff time.Duration) time.Duration {
	half := backoff / backoffJitterDivisor

	n, err := rand.Int(rand.Reader, big.NewInt(int64(half)+1))
	if err != nil {
		return half
	}

	return half + time.Duration(n.Int64())
}

// errSwapLockBusy returns the error of a swap that did not get the lock
// before ctx ended.
func errSwapLockBusy(ctx context.Context) error {
	return fmt.Errorf("lock restore swap: a snapshot read, for example a backup, holds the lock;"+
		" wait for it to end, then run the restore again: %w", context.Cause(ctx))
}

// The timing of the attempts of retrySwapLock. An attempt waits at most
// swapLockTimeout, so a snapshot read waits at most that long behind a
// waiting swap.
const (
	swapLockTimeout      = 100 * time.Millisecond
	swapLockBackoffStart = 50 * time.Millisecond
	swapLockBackoffMax   = time.Second
	backoffGrowth        = 2
	backoffJitterDivisor = 2
)

// sqlstateLockNotAvailable is the SQLSTATE of a lock wait that ended at the
// lock timeout.
const sqlstateLockNotAvailable = "55P03"

// isLockTimeout reports whether err is a lock wait that ended at the lock
// timeout.
func isLockTimeout(err error) bool {
	var pgErr *pgconn.PgError

	return errors.As(err, &pgErr) && pgErr.Code == sqlstateLockNotAvailable
}

// swapLockTable returns the qualified name of the table that serves as the
// swap lock: the revocation journal. The name is qualified, so a table of the
// same name in the live schema cannot take its place.
//
// A future ALTER TABLE of maintenance_revocations takes ACCESS EXCLUSIVE on
// it, and then every snapshot read waits until that ALTER ends. Keep such a
// change short, or give the swap lock a table of its own.
func swapLockTable(live string) string {
	return revocationJournal(live)
}

// revocationJournal returns the qualified name of the journal: the table
// lives in the control schema of the live schema, which a swap never renames.
func revocationJournal(live string) string {
	return pgIdent(live+"_control") + ".maintenance_revocations"
}

// replayStep is one statement of the replay of a revocation: a call of a query
// that sqlc generates, with the parameters of the journal row. It returns the
// number of rows that the statement changed. The generated parameter struct
// names each parameter, so a step cannot give a statement more or fewer
// parameters than it has.
type replayStep func(ctx context.Context, q *db.Queries, r maintenance.Revocation) (int64, error)

// replayPlan returns the statements that apply a revocation of kind to the
// restored schema, or false for an unknown kind. The first statement is the
// one that tells whether the restored data held a live row: the replay writes an
// audit entry only when it changed that row. Every statement only ends,
// revokes or disables, and only where the restored row is still live, so a
// replay never grants access and a second replay changes nothing. A target
// that the backup does not hold matches no row.
func replayPlan(kind string) ([]replayStep, bool) {
	switch kind {
	case maintenance.RevokedSession:
		// Defense in depth: endRestoredSessions ends every session of the restore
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
		// does. The first statement tells whether the restored runner was live.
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

// readJournal returns the rows of the revocation journal in the order they
// were written. The caller sets the search path of the transaction of q to the
// control schema of the live schema and pg_temp (setReplaySearchPath), so the
// journal is the one of the control schema and no other relation of that
// name.
func readJournal(ctx context.Context, q *db.Queries) ([]maintenance.Revocation, error) {
	rows, err := q.ReadMaintenanceRevocations(ctx)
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

// errReplaySchema reports a live schema name that the replay refuses to put in
// a search path.
var errReplaySchema = errors.New("replay refuses the schema name")

// controlSuffix is appended to the name of the live schema to name its control
// schema.
const controlSuffix = "_control"

// replaySearchPath returns the value of the search path for the replay: the
// schema, quoted, and pg_temp last. Without pg_temp in the list, PostgreSQL
// searches the schema of the temporary tables of the session first, so a
// temporary table of the name of a replay table would take its place.
//
// The name is security input: it becomes part of a setting that decides which
// table a statement changes. It must be a plain identifier, and it is quoted
// with pgx.Identifier. PostgreSQL cuts a name that is longer than 63 bytes in
// the same way at each use, as for the search path of the pool.
//
// Defense in depth: Open refuses a live schema name that checkIdent refuses,
// because the name comes from the server configuration. This check stays so
// that a caller that passes another name cannot put it in a search path. It
// does not rely on Open.
func replaySearchPath(schema string) (string, error) {
	if err := checkIdent(schema); err != nil {
		return "", fmt.Errorf("%w: %w", errReplaySchema, err)
	}

	return pgx.Identifier{schema}.Sanitize() + ", pg_temp", nil
}

// setReplaySearchPath sets the search path of the transaction of q to schema
// and pg_temp, until the transaction ends. The setting is local to the
// transaction, so it never reaches a pooled connection. The replay sets one
// schema at a time: the journal is in the control schema, and the tables of the
// replay are in the live schema, so a table of the same name in the other
// schema cannot take the place of the right one.
func setReplaySearchPath(ctx context.Context, q *db.Queries, schema string) error {
	path, err := replaySearchPath(schema)
	if err != nil {
		return err
	}

	if err = q.SetLocalSearchPath(ctx, path); err != nil {
		return fmt.Errorf("set the search path of the replay: %w", err)
	}

	return nil
}

// replayRevocations applies the journal to the restored schema live, in tx,
// and appends one audit entry in the scope @server for each revocation that
// changed a restored row, in the locked transaction srv. The restored log
// replaces the live log, so the entries of the original revocations are gone
// from it. A row of the journal that fails its checks (an unknown kind, a
// target that is not an ID) changes nothing and gets an entry with the outcome
// denied. The entries follow the chain state that the swap kept.
func (s *Store) replayRevocations(
	ctx context.Context, srv serverAuditTx, tx pgx.Tx, live string, restore backup.RestoreID,
) error {
	q := db.New(tx)

	previous, err := q.CurrentSearchPath(ctx)
	if err != nil {
		return fmt.Errorf("read the search path: %w", err)
	}

	// The journal is in the control schema only.
	if setErr := setReplaySearchPath(ctx, q, live+controlSuffix); setErr != nil {
		return setErr
	}

	journal, err := readJournal(ctx, q)
	if err != nil {
		return err
	}

	// The tables of the replay are in the live schema only.
	if setErr := setReplaySearchPath(ctx, q, live); setErr != nil {
		return setErr
	}

	for _, r := range journal {
		entry, replayErr := replayRevocation(ctx, tx, r, restore)
		if replayErr != nil {
			return replayErr
		}

		if entry == nil {
			continue
		}

		if _, appendErr := appendServerEntry(ctx, srv, *entry); appendErr != nil {
			return fmt.Errorf("append replay audit entry: %w", appendErr)
		}
	}

	// The rest of the swap runs in this transaction with the search path that
	// it had before.
	if err = q.SetLocalSearchPath(ctx, previous); err != nil {
		return fmt.Errorf("restore the search path: %w", err)
	}

	return nil
}

// replayRevocation applies one journal row in tx. It returns the audit entry
// to append, or nil when the restored data held nothing live to change.
func replayRevocation(
	ctx context.Context,
	tx pgx.Tx,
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
		return nil, nil //nolint:nilnil // No restored row changed: the caller appends no entry.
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
// first one changed a restored row.
func applyReplayPlan(
	ctx context.Context,
	tx pgx.Tx,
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
// row. When the target is an enabled break-glass account of the restored data,
// of the installation or of a namespace, the conditional update kept it as
// the last one of its scope: the entry has the outcome denied and the reason
// principal.no-working-break-glass. Otherwise the target was disabled, ended
// or not in the restored data, and kept is false.
func keptBreakGlassEntry(ctx context.Context, tx pgx.Tx, r maintenance.Revocation) (audit.Entry, bool, error) {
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
