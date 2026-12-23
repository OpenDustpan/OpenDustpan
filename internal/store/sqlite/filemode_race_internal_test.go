package sqlite

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"net/url"
	"os"
	"sync"
	"testing"

	"opendustpan.org/opendustpan/internal/store/storeerr"
)

// The last connection that closes deletes the -wal and -shm files. These tests
// delete the files between the layers of privateConnector and the open of
// SQLite, as such a connection does. They fail without makeBeforeOpen only when
// the umask of the process gives a wider mode than 0600, as umask 022 does.

// removingConnector deletes the sidecar files and then connects.
type removingConnector struct {
	driver.Connector

	path string
}

func (c removingConnector) Connect(ctx context.Context) (driver.Conn, error) {
	for _, name := range databaseFiles(c.path)[1:] {
		if err := os.Remove(name); err != nil {
			return nil, fmt.Errorf("remove sidecar file: %w", err)
		}
	}

	conn, err := c.Connector.Connect(ctx)
	if err != nil {
		return nil, fmt.Errorf("connect: %w", err)
	}

	return conn, nil
}

// privateDSN answers the DSN of the database at path in WAL mode, through the
// private VFS. It has no modeof parameter, so the driver sets no mode.
func privateDSN(t *testing.T, path string) string {
	t.Helper()

	dsn, err := withPrivateVFS((&url.URL{
		Scheme: fileScheme, Path: path, RawQuery: encodeDSNQuery(url.Values{"_pragma": {"journal_mode(wal)"}}),
	}).String(), refuseWide)
	if err != nil {
		t.Fatalf("withPrivateVFS: %v", err)
	}

	return dsn
}

func sqliteDriver(t *testing.T, dsn string) driver.Driver {
	t.Helper()

	probe, err := sql.Open("sqlite3", dsn)
	requireNoError(t, "open probe", err)

	defer func() { requireNoError(t, "close probe", probe.Close()) }()

	return probe.Driver()
}

// requireOpenAndPrivate writes to db, so that SQLite makes all its files, and
// checks that the -wal and -shm files exist and that each file is private.
func requireOpenAndPrivate(t *testing.T, db *sql.DB, path string) {
	t.Helper()

	t.Cleanup(func() { requireNoError(t, "close", db.Close()) })

	_, err := db.ExecContext(t.Context(), "CREATE TABLE t (id INTEGER)")
	requireNoError(t, "create table", err)

	for _, name := range databaseFiles(path) {
		if got := sidecarModeOf(t, name).Perm(); got != databaseFileMode {
			t.Errorf("%s mode = %04o, want %04o", name, got, databaseFileMode)
		}
	}
}

// Layer: makeBeforeOpen, alone. The connection has no connector of the store
// and no modeof parameter. The first write makes a rollback journal too,
// because the database is not in WAL mode yet, and the private VFS refuses a
// journal that is not private.
func TestPrivateVFSMakesPrivateFiles(t *testing.T) {
	t.Parallel()

	path := writeDatabaseStub(t)
	dsn := privateDSN(t, path)

	requireOpenAndPrivate(t, sql.OpenDB(driverConnector{inner: sqliteDriver(t, dsn), dsn: dsn}), path)
}

func TestConnectWhenTheLastConnectionDeletesTheSidecarFiles(t *testing.T) {
	t.Parallel()

	path := writeDatabaseStub(t)
	dsn := privateDSN(t, path)

	requireOpenAndPrivate(t, sql.OpenDB(privateConnector{
		inner: removingConnector{
			Connector: driverConnector{inner: sqliteDriver(t, dsn), dsn: dsn}, path: path,
		},
		dbPath: path, policy: refuseWide, makeSidecars: true, logger: nil,
	}), path)
}

// openAndClose opens and closes the database at path. A busy database is not a
// failure here.
func openAndClose(ctx context.Context, path string) error {
	db, _, err := openDatabase(ctx, path, nil, refuseWide, nil)
	if busy, ok := errors.AsType[*storeerr.Error](err); ok && busy.Class() == storeerr.Busy {
		return nil
	}

	if err != nil {
		return err
	}

	if closeErr := db.Close(); closeErr != nil {
		return fmt.Errorf("close: %w", closeErr)
	}

	return nil
}

// Each goroutine opens and closes the database, so that a last connection
// closes while another one opens.
func TestOpenDatabaseWhileTheLastConnectionCloses(t *testing.T) {
	t.Parallel()

	const (
		openers = 4
		rounds  = 100
	)

	path := writeDatabaseStub(t)

	var wg sync.WaitGroup

	for range openers {
		wg.Go(func() {
			for range rounds {
				if err := openAndClose(t.Context(), path); err != nil {
					t.Errorf("open and close: %v", err)

					return
				}
			}
		})
	}

	wg.Wait()
}
