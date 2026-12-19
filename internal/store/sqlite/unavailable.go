package sqlite

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"log/slog"

	sqlite3 "github.com/ncruces/go-sqlite3"

	"opendustpan.org/opendustpan/internal/store/storeerr"
)

// translate returns a storeerr.Error for a busy or locked database, and err
// for any other error. The busy timeout of the connection is the busy bound,
// so an error of this class comes after the whole bound. It is the one place
// where this adapter makes that call: the database/sql driver below calls it
// for every error that the driver returns.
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

	inner := probe.Driver()

	if err := probe.Close(); err != nil {
		return nil, fmt.Errorf("close sqlite probe: %w", err)
	}

	var connector driver.Connector = guardedConnector{inner: inner, dsn: dsn}

	if dbPath != "" {
		connector = privateConnector{
			inner: connector, dbPath: dbPath, policy: policy, makeSidecars: true, logger: logger,
		}
	}

	return sql.OpenDB(connector), nil
}

type guardedConnector struct {
	inner driver.Driver
	dsn   string
}

func (c guardedConnector) Connect(context.Context) (driver.Conn, error) {
	conn, err := c.inner.Open(c.dsn)
	if err != nil {
		return nil, translate(err)
	}

	inner, ok := conn.(innerConn)
	if !ok {
		return nil, errors.Join(errDriverShape, conn.Close())
	}

	return &guardedConn{inner: inner}, nil
}

func (c guardedConnector) Driver() driver.Driver { return c.inner }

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

type guardedConn struct{ inner innerConn }

func (c *guardedConn) Prepare(query string) (driver.Stmt, error) {
	return c.prepareNamed(context.Background(), query)
}

func (c *guardedConn) PrepareContext(ctx context.Context, query string) (driver.Stmt, error) {
	return c.prepareNamed(ctx, query)
}

func (c *guardedConn) Close() error { return translate(c.inner.Close()) }

func (c *guardedConn) Begin() (driver.Tx, error) {
	return c.BeginTx(
		context.Background(),
		driver.TxOptions{Isolation: driver.IsolationLevel(sql.LevelDefault), ReadOnly: false},
	)
}

func (c *guardedConn) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	tx, err := c.inner.BeginTx(ctx, opts)
	if err != nil {
		return nil, translate(err)
	}

	return guardedTx{inner: tx}, nil
}

func (c *guardedConn) ExecContext(
	ctx context.Context, query string, args []driver.NamedValue,
) (driver.Result, error) {
	res, err := forwardConnExec(ctx, c.inner, query, args)

	return res, translate(err)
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
		return nil, translate(err)
	}

	return &guardedRows{Rows: rows}, nil
}

func (c *guardedConn) Ping(ctx context.Context) error {
	p, ok := c.inner.(driver.Pinger)
	if !ok {
		return nil
	}

	return translate(p.Ping(ctx))
}

// ResetSession forwards to the driver when it resets sessions. The ncruces
// driver keeps no session state to reset, so it does not implement the method.
func (c *guardedConn) ResetSession(ctx context.Context) error {
	r, ok := c.inner.(driver.SessionResetter)
	if !ok {
		return nil
	}

	return translate(r.ResetSession(ctx))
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
	st, err := forwardConnPrepare(ctx, c.inner, query)
	if err != nil {
		return nil, translate(err)
	}

	inner, ok := st.(innerStmt)
	if !ok {
		return nil, errDriverShape
	}

	return &guardedStmt{inner: inner}, nil
}

type guardedTx struct{ inner driver.Tx }

func (t guardedTx) Commit() error   { return translate(t.inner.Commit()) }
func (t guardedTx) Rollback() error { return translate(t.inner.Rollback()) }

type guardedStmt struct{ inner innerStmt }

// CheckNamedValue forwards to the driver statement. See guardedConn.
func (s *guardedStmt) CheckNamedValue(arg *driver.NamedValue) error {
	checker, ok := s.inner.(driver.NamedValueChecker)
	if !ok {
		return driver.ErrSkip
	}

	return skipOrWrap(checker.CheckNamedValue(arg))
}

func (s *guardedStmt) Close() error  { return translate(s.inner.Close()) }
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

	return res, translate(err)
}

func (s *guardedStmt) queryNamed(ctx context.Context, args []driver.NamedValue) (driver.Rows, error) {
	rows, err := forwardStmtQuery(ctx, s.inner, args)
	if err != nil {
		return nil, translate(err)
	}

	return &guardedRows{Rows: rows}, nil
}

// namedValues numbers positional arguments, as database/sql does.
func namedValues(args []driver.Value) []driver.NamedValue {
	out := make([]driver.NamedValue, len(args))
	for i, v := range args {
		out[i] = driver.NamedValue{Name: "", Ordinal: i + 1, Value: v}
	}

	return out
}

type guardedRows struct{ driver.Rows }

func (r *guardedRows) Next(dest []driver.Value) error {
	err := r.Rows.Next(dest)
	if errors.Is(err, io.EOF) {
		return io.EOF
	}

	return translate(err)
}

func (r *guardedRows) Close() error { return translate(r.Rows.Close()) }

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
