package sqlite

import (
	"database/sql"
	"database/sql/driver"
	"fmt"
	"io"
	"path/filepath"
	"testing"
)

// openCacheConn opens one guarded driver connection to a new database. The
// tests below drive it as database/sql does, one call at a time. The cleanup
// of t closes it.
func openCacheConn(t *testing.T) *guardedConn {
	t.Helper()

	c := dialCacheConn(t)

	t.Cleanup(func() {
		if closeErr := c.Close(); closeErr != nil {
			t.Errorf("close connection: %v", closeErr)
		}
	})

	return c
}

// dialCacheConn opens one guarded driver connection to a new database. The
// caller closes it.
func dialCacheConn(t *testing.T) *guardedConn {
	t.Helper()

	probe, err := sql.Open("sqlite3", "file::memory:")
	if err != nil {
		t.Fatalf("open probe: %v", err)
	}

	drv, ok := probe.Driver().(driver.DriverContext)
	if !ok {
		t.Fatalf("driver is a %T, want a driver.DriverContext", probe.Driver())
	}

	if closeErr := probe.Close(); closeErr != nil {
		t.Fatalf("close probe: %v", closeErr)
	}

	dsn := "file:" + filepath.Join(t.TempDir(), "cache.db")

	inner, err := drv.OpenConnector(dsn)
	if err != nil {
		t.Fatalf("open connector: %v", err)
	}

	conn, err := guardedConnector{inner: inner}.Connect(t.Context())
	if err != nil {
		t.Fatalf("connect: %v", err)
	}

	c, ok := conn.(*guardedConn)
	if !ok {
		t.Fatalf("connection is a %T, want *guardedConn", conn)
	}

	return c
}

// prepareGuarded prepares query on c and returns the guarded statement.
func prepareGuarded(t *testing.T, c *guardedConn, query string) *guardedStmt {
	t.Helper()

	st, err := c.PrepareContext(t.Context(), query)
	if err != nil {
		t.Fatalf("prepare %q: %v", query, err)
	}

	gs, ok := st.(*guardedStmt)
	if !ok {
		t.Fatalf("statement is a %T, want *guardedStmt", st)
	}

	return gs
}

// queryOne runs st with args and returns the first column of its one row.
func queryOne(t *testing.T, st *guardedStmt, args ...driver.NamedValue) driver.Value {
	t.Helper()

	rows, err := st.QueryContext(t.Context(), args)
	if err != nil {
		t.Fatalf("query: %v", err)
	}

	// database/sql reads the columns before the first row.
	dest := make([]driver.Value, len(rows.Columns()))
	if nextErr := rows.Next(dest); nextErr != nil {
		t.Fatalf("next: %v", nextErr)
	}

	if closeErr := rows.Close(); closeErr != nil {
		t.Fatalf("close rows: %v", closeErr)
	}

	return dest[0]
}

// execGuarded runs a statement with no arguments on c and closes it.
func execGuarded(t *testing.T, c *guardedConn, query string) {
	t.Helper()

	st := prepareGuarded(t, c, query)
	if _, err := st.ExecContext(t.Context(), nil); err != nil {
		t.Fatalf("exec %q: %v", query, err)
	}

	if err := st.Close(); err != nil {
		t.Fatalf("close %q: %v", query, err)
	}
}

// TestStmtCacheHostile sends each hostile use of a kept statement straight to
// the statement cache of the connection, as if database/sql did not order its
// calls.
func TestStmtCacheHostile(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		run  func(t *testing.T, c *guardedConn)
	}{
		{"a kept statement holds no value of the call before", testCacheClearsBindings},
		{"a kept exec statement holds no value of the exec before", testCacheExecClearsBindings},
		{"the release clears a binding that the driver left", testCacheReleaseClearsBinding},
		{"the release resets a statement that a caller left in a step", testCacheReleaseResets},
		{"a second prepare of a statement in use gets its own", testCacheSecondPrepareInUse},
		{"a statement whose step failed runs again with new values", testCacheReuseAfterFailure},
		{"the cache keeps at most stmtCacheSize statements", testCacheBound},
		{"a second close does not hand back a statement in use", testCacheDoubleClose},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			tc.run(t, openCacheConn(t))
		})
	}
}

func testCacheClearsBindings(t *testing.T, c *guardedConn) {
	t.Helper()

	first := prepareGuarded(t, c, "SELECT ?")
	if got := queryOne(t, first, driver.NamedValue{Name: "", Ordinal: 1, Value: "s3cret"}); got != "s3cret" {
		t.Fatalf("first call = %v, want s3cret", got)
	}

	if err := first.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	second := prepareGuarded(t, c, "SELECT ?")
	if second.cached == nil || second.inner != first.inner {
		t.Fatal("the second prepare did not reuse the kept statement")
	}

	// No argument: the statement runs with the bindings that the close left.
	if got := queryOne(t, second); got != nil {
		t.Fatalf("kept statement with no argument = %v, want NULL: a value of the call before stayed", got)
	}

	if err := second.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
}

func testCacheExecClearsBindings(t *testing.T, c *guardedConn) {
	t.Helper()

	execGuarded(t, c, "CREATE TABLE v (x TEXT)")

	const insert = "INSERT INTO v (x) VALUES (?)"

	first := prepareGuarded(t, c, insert)
	_, err := first.ExecContext(t.Context(), []driver.NamedValue{{Name: "", Ordinal: 1, Value: "s3cret"}})
	if err != nil {
		t.Fatalf("first insert: %v", err)
	}

	if err := first.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	second := prepareGuarded(t, c, insert)
	if second.cached == nil || second.inner != first.inner {
		t.Fatal("the second prepare did not reuse the kept statement")
	}

	// No argument: the insert runs with the bindings that the close left.
	if _, err := second.ExecContext(t.Context(), nil); err != nil {
		t.Fatalf("second insert: %v", err)
	}

	if err := second.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	read := prepareGuarded(t, c, "SELECT count(*) FROM v WHERE x IS NULL")
	if got := queryOne(t, read); got != int64(1) {
		t.Fatalf("rows with NULL = %v, want 1: a value of the exec before stayed", got)
	}

	if err := read.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
}

// binder is the bind method of the SQLite driver statement. The test below
// sets a binding past the driver, as a driver that does not clear its
// bindings would leave it.
type binder interface {
	BindText(param int, value string) error
}

func testCacheReleaseClearsBinding(t *testing.T, c *guardedConn) {
	t.Helper()

	first := prepareGuarded(t, c, "SELECT ?")

	b, ok := first.inner.(binder)
	if !ok {
		t.Fatalf("driver statement is a %T, want a BindText method", first.inner)
	}

	if err := b.BindText(1, "s3cret"); err != nil {
		t.Fatalf("bind: %v", err)
	}

	if err := first.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	second := prepareGuarded(t, c, "SELECT ?")
	if got := queryOne(t, second); got != nil {
		t.Fatalf("kept statement with no argument = %v, want NULL: the release left a binding", got)
	}

	if err := second.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
}

// stepper is the step method of the SQLite driver statement.
type stepper interface {
	Step() bool
}

func testCacheReleaseResets(t *testing.T, c *guardedConn) {
	t.Helper()

	const query = "SELECT 1 UNION ALL SELECT 2"

	first := prepareGuarded(t, c, query)

	s, ok := first.inner.(stepper)
	if !ok {
		t.Fatalf("driver statement is a %T, want a Step method", first.inner)
	}

	// The statement stays in its first row, as a caller that ends without
	// closing its rows leaves it.
	if !s.Step() {
		t.Fatal("step = false, want a first row")
	}

	if err := first.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	second := prepareGuarded(t, c, query)
	if got := queryOne(t, second); got != int64(1) {
		t.Fatalf("first row of the kept statement = %v, want 1: the release did not reset it", got)
	}

	if err := second.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
}

func testCacheSecondPrepareInUse(t *testing.T, c *guardedConn) {
	t.Helper()

	a := prepareGuarded(t, c, "SELECT ?")
	b := prepareGuarded(t, c, "SELECT ?")

	if a.inner == b.inner {
		t.Fatal("two prepares of a statement in use got the same driver statement")
	}

	rowsA, err := a.QueryContext(t.Context(), []driver.NamedValue{{Name: "", Ordinal: 1, Value: "a"}})
	if err != nil {
		t.Fatalf("query a: %v", err)
	}

	if got := queryOne(t, b, driver.NamedValue{Name: "", Ordinal: 1, Value: "b"}); got != "b" {
		t.Fatalf("b = %v, want b", got)
	}

	dest := make([]driver.Value, len(rowsA.Columns()))
	if nextErr := rowsA.Next(dest); nextErr != nil || dest[0] != "a" {
		t.Fatalf("a = %v, %v; want a", dest[0], nextErr)
	}

	for _, closer := range []io.Closer{rowsA, a, b} {
		if closeErr := closer.Close(); closeErr != nil {
			t.Fatalf("close: %v", closeErr)
		}
	}
}

func testCacheReuseAfterFailure(t *testing.T, c *guardedConn) {
	t.Helper()

	execGuarded(t, c, "CREATE TABLE u (x INTEGER UNIQUE)")
	execGuarded(t, c, "INSERT INTO u (x) VALUES (1)")

	const insert = "INSERT INTO u (x) VALUES (?)"

	failed := prepareGuarded(t, c, insert)
	_, err := failed.ExecContext(t.Context(), []driver.NamedValue{{Name: "", Ordinal: 1, Value: int64(1)}})
	if err == nil {
		t.Fatal("insert of a duplicate = nil, want a constraint error")
	}

	// The close may report the finalize of a statement that left the cache:
	// the test checks only that the next call runs.
	if closeErr := failed.Close(); closeErr != nil {
		t.Logf("close of the failed statement: %v", closeErr)
	}

	next := prepareGuarded(t, c, insert)
	_, err = next.ExecContext(t.Context(), []driver.NamedValue{{Name: "", Ordinal: 1, Value: int64(2)}})
	if err != nil {
		t.Fatalf("insert after a failed insert = %v, want nil", err)
	}

	if err := next.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	count := prepareGuarded(t, c, "SELECT count(*) FROM u")
	if got := queryOne(t, count); got != int64(2) {
		t.Fatalf("rows = %v, want 2", got)
	}

	if err := count.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
}

func testCacheBound(t *testing.T, c *guardedConn) {
	t.Helper()

	for i := range stmtCacheSize + 5 {
		st := prepareGuarded(t, c, fmt.Sprintf("SELECT %d", i))
		if err := st.Close(); err != nil {
			t.Fatalf("close %d: %v", i, err)
		}
	}

	c.mu.Lock()
	n := len(c.stmts)
	c.mu.Unlock()

	if n != stmtCacheSize {
		t.Fatalf("kept statements = %d, want %d", n, stmtCacheSize)
	}
}

func testCacheDoubleClose(t *testing.T, c *guardedConn) {
	t.Helper()

	first := prepareGuarded(t, c, "SELECT ?")
	if err := first.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	second := prepareGuarded(t, c, "SELECT ?")
	if second.cached == nil {
		t.Fatal("the second prepare did not reuse the kept statement")
	}

	if err := first.Close(); err != nil {
		t.Fatalf("second close of the first: %v", err)
	}

	c.mu.Lock()
	inUse := second.cached.inUse
	c.mu.Unlock()

	if !inUse {
		t.Fatal("a second close of the first statement handed back the statement that the second prepare uses")
	}

	if got := queryOne(t, second, driver.NamedValue{Name: "", Ordinal: 1, Value: "v"}); got != "v" {
		t.Fatalf("second = %v, want v", got)
	}

	if err := second.Close(); err != nil {
		t.Fatalf("close second: %v", err)
	}
}

// TestStmtCacheConnClose checks that the close of the connection finalizes
// every kept statement.
func TestStmtCacheConnClose(t *testing.T) {
	t.Parallel()

	c := dialCacheConn(t)

	st := prepareGuarded(t, c, "SELECT 1")
	if err := st.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	if err := c.Close(); err != nil {
		t.Fatalf("close connection: %v", err)
	}

	c.mu.Lock()
	n := len(c.stmts)
	c.mu.Unlock()

	if n != 0 {
		t.Fatalf("kept statements after the close = %d, want 0", n)
	}
}
