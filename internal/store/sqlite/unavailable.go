package sqlite

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"sync"

	sqlite3 "github.com/ncruces/go-sqlite3"

	"opendustpan.org/opendustpan/internal/store/storeerr"
)

// translate returns a storeerr.Error for a busy or locked database, and err
// for any other error. The busy timeout of the connection is the busy bound,
// so an error of this class comes after the whole bound, or earlier when the
// context of the caller ends the wait. It is the one place where this adapter
// makes that call: the database/sql driver below calls it for every error that
// the driver returns.
func translate(err error) error {
	if err == nil || storeerr.Is(err) {
		return err
	}

	// The driver returns *sqlite3.Error, or a bare result code. Both convert
	// to the primary code with errors.As, and an extended code gives its
	// primary code.
	code, ok := errors.AsType[sqlite3.ErrorCode](err)
	if !ok {
		return err
	}

	if code == sqlite3.BUSY || code == sqlite3.LOCKED {
		return storeerr.New(storeerr.Busy, err)
	}

	return err
}

// translateIn translates the error of a call that ran under a context, whose Err
// is ctxErr. SQLite answers INTERRUPT when the context ends while a statement
// runs. translateIn then returns the error of the context, with no error of the
// driver, so a caller sees the deadline or the cancel itself.
// An INTERRUPT with a context that has not ended stays as it is. When the
// context ends while the call waits for a lock of the database, SQLite answers
// BUSY, and the caller gets the storeerr.Error of a busy database.
func translateIn(ctxErr func() error, err error) error {
	if errors.Is(err, sqlite3.INTERRUPT) {
		if cause := ctxErr(); cause != nil {
			return fmt.Errorf("the statement was interrupted: %w", cause)
		}
	}

	return translate(err)
}

// openGuarded opens dsn with a driver that translates its errors.
func openGuarded(dsn string) (*sql.DB, error) {
	return openGuardedFile(dsn, "", refuseWide, nil)
}

// openGuardedFile opens dsn like openGuarded. With a path in dbPath, each new
// connection also runs the file mode layers of privateConnector, with policy,
// for the database at dbPath, and SQLite opens each file of the database
// through the private VFS of policy, which checks the open file.
func openGuardedFile(
	dsn, dbPath string, policy widePolicy, logger *slog.Logger,
) (*sql.DB, error) {
	if dbPath != "" {
		private, vfsErr := withPrivateVFS(dsn, policy)
		if vfsErr != nil {
			return nil, vfsErr
		}

		dsn = private
	}

	probe, err := sql.Open("sqlite3", dsn)
	if err != nil {
		return nil, fmt.Errorf("open sqlite probe: %w", err)
	}

	drv, ok := probe.Driver().(driver.DriverContext)

	if closeErr := probe.Close(); closeErr != nil {
		return nil, fmt.Errorf("close sqlite probe: %w", closeErr)
	}

	if !ok {
		return nil, errDriverShape
	}

	inner, err := drv.OpenConnector(dsn)
	if err != nil {
		return nil, fmt.Errorf("open sqlite connector: %w", err)
	}

	var connector driver.Connector = guardedConnector{inner: inner}

	if dbPath != "" {
		connector = privateConnector{
			inner: connector, dbPath: dbPath, policy: policy, makeSidecars: true, logger: logger,
		}
	}

	return sql.OpenDB(connector), nil
}

// guardedConnector wraps the connector of the SQLite driver.
type guardedConnector struct {
	inner driver.Connector
}

// Connect connects under ctx. The connect runs the pragmas of the DSN, and
// journal_mode can wait for a lock of the database, so the end of ctx must end
// that wait before the busy timeout does.
func (c guardedConnector) Connect(ctx context.Context) (driver.Conn, error) {
	conn, err := c.inner.Connect(ctx)
	if err != nil {
		return nil, translateIn(ctx.Err, err)
	}

	inner, ok := conn.(innerConn)
	if !ok {
		return nil, errors.Join(errDriverShape, conn.Close())
	}

	return &guardedConn{inner: inner, mu: sync.Mutex{}, stmts: map[string]*cachedStmt{}}, nil
}

func (c guardedConnector) Driver() driver.Driver { return c.inner.Driver() }

// innerConn is what the SQLite driver connection implements. The wrapper
// forwards each method, so it needs all of them.
type innerConn interface {
	driver.Conn
	driver.ConnBeginTx
	driver.ConnPrepareContext
	driver.ExecerContext
	driver.Validator
}

// innerStmt is what the SQLite driver statement implements.
type innerStmt interface {
	driver.Stmt
	driver.StmtExecContext
	driver.StmtQueryContext
}

// errDriverShape reports a SQLite driver that lacks an interface that the
// wrapper forwards.
var errDriverShape = errors.New("the sqlite driver does not implement the forwarded interfaces")

// stmtCacheSize is the most prepared statements that one connection keeps
// for reuse. The store has a fixed set of query texts, so the cache holds the
// statements of the hot paths and stays bounded.
const stmtCacheSize = 256

// guardedConn wraps a driver connection. It keeps the prepared statements of
// the connection for reuse: database/sql prepares each query again on each
// call, because the driver has no QueryerContext, and SQLite then compiles
// the text each time. A kept statement is reset and its bindings are cleared
// when database/sql closes it, so no value of one call stays for the next.
type guardedConn struct {
	inner innerConn
	// mu guards stmts. database/sql uses a connection from one goroutine at
	// a time, but it may close a statement under the lock of the connection
	// from another goroutine.
	mu sync.Mutex
	// stmts holds the kept statements by their query text.
	stmts map[string]*cachedStmt
}

// cachedStmt is a prepared statement that a connection keeps.
type cachedStmt struct {
	query string
	inner innerStmt
	// inUse is true from the prepare that hands the statement out to its
	// close. A second prepare of the same text in that time gets a statement
	// of its own.
	inUse bool
}

// resettable is what the SQLite driver statement implements to run again:
// sqlite3_reset and sqlite3_clear_bindings.
type resettable interface {
	Reset() error
	ClearBindings() error
}

func (c *guardedConn) Prepare(query string) (driver.Stmt, error) {
	return c.prepareNamed(context.Background(), query)
}

func (c *guardedConn) PrepareContext(ctx context.Context, query string) (driver.Stmt, error) {
	return c.prepareNamed(ctx, query)
}

// Close finalizes the kept statements and closes the connection.
func (c *guardedConn) Close() error {
	c.mu.Lock()
	stmts := c.stmts
	c.stmts = map[string]*cachedStmt{}
	c.mu.Unlock()

	errs := make([]error, 0, len(stmts)+1)

	for _, cs := range stmts {
		errs = append(errs, cs.inner.Close())
	}

	errs = append(errs, c.inner.Close())

	return translate(errors.Join(errs...))
}

func (c *guardedConn) Begin() (driver.Tx, error) {
	return c.BeginTx(
		context.Background(),
		driver.TxOptions{Isolation: driver.IsolationLevel(sql.LevelDefault), ReadOnly: false},
	)
}

func (c *guardedConn) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	tx, err := c.inner.BeginTx(ctx, opts)
	if err != nil {
		return nil, translateIn(ctx.Err, err)
	}

	return guardedTx{inner: tx, ctxErr: ctx.Err}, nil
}

func (c *guardedConn) ExecContext(
	ctx context.Context, query string, args []driver.NamedValue,
) (driver.Result, error) {
	res, err := forwardConnExec(ctx, c.inner, query, args)

	return res, translateIn(ctx.Err, err)
}

func (c *guardedConn) QueryContext(
	ctx context.Context, query string, args []driver.NamedValue,
) (driver.Rows, error) {
	q, ok := c.inner.(driver.QueryerContext)
	if !ok {
		return nil, driver.ErrSkip
	}

	rows, err := forwardConnQuery(ctx, q, query, args)
	if err != nil {
		return nil, translateIn(ctx.Err, err)
	}

	return &guardedRows{Rows: rows, ctxErr: ctx.Err}, nil
}

func (c *guardedConn) Ping(ctx context.Context) error {
	p, ok := c.inner.(driver.Pinger)
	if !ok {
		return nil
	}

	return translateIn(ctx.Err, p.Ping(ctx))
}

// ResetSession forwards to the driver when it resets sessions. The ncruces
// driver keeps no session state to reset, so it does not implement the method.
func (c *guardedConn) ResetSession(ctx context.Context) error {
	r, ok := c.inner.(driver.SessionResetter)
	if !ok {
		return nil
	}

	return translateIn(ctx.Err, r.ResetSession(ctx))
}

// CheckNamedValue forwards to the driver, so that database/sql binds each
// argument as the driver expects. Without it, database/sql would use its
// default converter for every argument.
func (c *guardedConn) CheckNamedValue(arg *driver.NamedValue) error {
	checker, ok := c.inner.(driver.NamedValueChecker)
	if !ok {
		return driver.ErrSkip
	}

	return skipOrWrap(checker.CheckNamedValue(arg))
}

func (c *guardedConn) IsValid() bool { return c.inner.IsValid() }

func (c *guardedConn) prepareNamed(ctx context.Context, query string) (driver.Stmt, error) {
	if cs := c.takeCached(query); cs != nil {
		return &guardedStmt{inner: cs.inner, conn: c, cached: cs, closed: false}, nil
	}

	st, err := forwardConnPrepare(ctx, c.inner, query)
	if err != nil {
		return nil, translateIn(ctx.Err, err)
	}

	inner, ok := st.(innerStmt)
	if !ok {
		return nil, errDriverShape
	}

	if cs := c.keep(query, inner); cs != nil {
		return &guardedStmt{inner: inner, conn: c, cached: cs, closed: false}, nil
	}

	return &guardedStmt{inner: inner, conn: nil, cached: nil, closed: false}, nil
}

// takeCached returns the kept statement of query and marks it in use, or nil
// when the connection keeps none or the kept one is in use.
func (c *guardedConn) takeCached(query string) *cachedStmt {
	c.mu.Lock()
	defer c.mu.Unlock()

	cs, ok := c.stmts[query]
	if !ok || cs.inUse {
		return nil
	}

	cs.inUse = true

	return cs
}

// keep adds the new statement inner of query to the kept statements, in use,
// and returns it. It returns nil when the connection keeps a statement of
// query already, when the cache is full, or when the statement cannot reset.
func (c *guardedConn) keep(query string, inner innerStmt) *cachedStmt {
	if _, ok := inner.(resettable); !ok {
		return nil
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	if _, ok := c.stmts[query]; ok || len(c.stmts) >= stmtCacheSize {
		return nil
	}

	cs := &cachedStmt{query: query, inner: inner, inUse: true}
	c.stmts[query] = cs

	return cs
}

// release resets the kept statement cs and clears its bindings, so that it
// holds no value of the call that ends, and marks it free. When the reset
// fails, the statement leaves the cache and is finalized. sqlite3_reset
// returns the error of the last step, so a call that failed leaves the cache
// too: the next prepare compiles the text again.
func (c *guardedConn) release(cs *cachedStmt) error {
	r, ok := cs.inner.(resettable)
	if !ok {
		return c.evict(cs)
	}

	// Defense in depth: the driver resets the statement and clears its
	// bindings at the end of each exec and at the close of each rows. This
	// reset stays so that a kept statement that a caller left in a step, or
	// a binding that the driver did not clear, does not reach the next call.
	if err := errors.Join(r.Reset(), r.ClearBindings()); err != nil {
		return c.evict(cs)
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	cs.inUse = false

	return nil
}

// evict removes cs from the kept statements and finalizes it.
func (c *guardedConn) evict(cs *cachedStmt) error {
	c.mu.Lock()
	if c.stmts[cs.query] == cs {
		delete(c.stmts, cs.query)
	}
	c.mu.Unlock()

	return translate(cs.inner.Close())
}

type guardedTx struct {
	inner driver.Tx
	// ctxErr is the Err of the context of the transaction.
	ctxErr func() error
}

// Defense in depth: the driver runs the commit and the rollback under a context
// that does not end, so they give no INTERRUPT. The translation stays so that
// they do not rely on that behavior of the driver.

func (t guardedTx) Commit() error   { return translateIn(t.ctxErr, t.inner.Commit()) }
func (t guardedTx) Rollback() error { return translateIn(t.ctxErr, t.inner.Rollback()) }

// guardedStmt wraps a driver statement. A statement that its connection
// keeps has conn and cached set: its close resets it for the next call, and
// does not finalize it.
type guardedStmt struct {
	inner  innerStmt
	conn   *guardedConn
	cached *cachedStmt
	// closed is true after the first close. A kept statement serves the
	// next prepare after its close, so a second close must not touch it.
	closed bool
}

// CheckNamedValue forwards to the driver statement. See guardedConn.
func (s *guardedStmt) CheckNamedValue(arg *driver.NamedValue) error {
	checker, ok := s.inner.(driver.NamedValueChecker)
	if !ok {
		return driver.ErrSkip
	}

	return skipOrWrap(checker.CheckNamedValue(arg))
}

// Close finalizes the statement, or hands a kept statement back to its
// connection. A second close of a kept statement does nothing.
func (s *guardedStmt) Close() error {
	if s.closed {
		return nil
	}

	s.closed = true

	if s.cached == nil {
		return translate(s.inner.Close())
	}

	return s.conn.release(s.cached)
}
func (s *guardedStmt) NumInput() int { return s.inner.NumInput() }

func (s *guardedStmt) Exec(args []driver.Value) (driver.Result, error) {
	return s.execNamed(context.Background(), namedValues(args))
}

func (s *guardedStmt) Query(args []driver.Value) (driver.Rows, error) {
	return s.queryNamed(context.Background(), namedValues(args))
}

func (s *guardedStmt) ExecContext(ctx context.Context, args []driver.NamedValue) (driver.Result, error) {
	return s.execNamed(ctx, args)
}

func (s *guardedStmt) QueryContext(ctx context.Context, args []driver.NamedValue) (driver.Rows, error) {
	return s.queryNamed(ctx, args)
}

func (s *guardedStmt) execNamed(ctx context.Context, args []driver.NamedValue) (driver.Result, error) {
	res, err := forwardStmtExec(ctx, s.inner, args)

	return res, translateIn(ctx.Err, err)
}

func (s *guardedStmt) queryNamed(ctx context.Context, args []driver.NamedValue) (driver.Rows, error) {
	rows, err := forwardStmtQuery(ctx, s.inner, args)
	if err != nil {
		return nil, translateIn(ctx.Err, err)
	}

	return &guardedRows{Rows: rows, ctxErr: ctx.Err}, nil
}

// namedValues numbers positional arguments, as database/sql does.
func namedValues(args []driver.Value) []driver.NamedValue {
	out := make([]driver.NamedValue, len(args))
	for i, v := range args {
		out[i] = driver.NamedValue{Name: "", Ordinal: i + 1, Value: v}
	}

	return out
}

type guardedRows struct {
	driver.Rows

	// ctxErr is the Err of the context of the query.
	ctxErr func() error
}

func (r *guardedRows) Next(dest []driver.Value) error {
	err := r.Rows.Next(dest)
	if errors.Is(err, io.EOF) {
		return io.EOF
	}

	return translateIn(r.ctxErr, err)
}

func (r *guardedRows) Close() error { return translateIn(r.ctxErr, r.Rows.Close()) }

// skipOrWrap returns driver.ErrSkip as it is, because database/sql compares the
// result of CheckNamedValue with it by ==, and wraps any other error.
func skipOrWrap(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, driver.ErrSkip):
		return driver.ErrSkip
	default:
		return fmt.Errorf("check argument: %w", err)
	}
}
