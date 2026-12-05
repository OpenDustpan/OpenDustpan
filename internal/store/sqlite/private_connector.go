package sqlite

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"net/url"
	"strings"
)

// privateConnector keeps the -wal and -shm files of one database private to
// the owner. The ncruces driver makes these files itself, with mode 0666
// narrowed by the umask, so the files need more than the driver. Each layer
// stops a wide file on its own:
//
//  1. Before the connect, makeSidecarFiles makes a missing file with the mode
//     of the database file (only with makeSidecars).
//  2. The modeof parameter of the DSN makes the driver give the -wal file the
//     mode of the database file. The parameter belongs to the DSN of the
//     caller, and this type does not rely on it.
//  3. After the connect, this connector checks each sidecar file that exists.
//     A file that is not regular, or that group or other users can access,
//     fails the connect with ErrFileMode, and the new connection closes. The
//     check never changes a file and never changes the umask.
//
// The checks of Open and openDatabase (before and after the connect) are
// separate layers: they run once for a store, and this connector runs for each
// new connection of the pool, so a file that SQLite makes again after the
// last connection closed is checked too.
type privateConnector struct {
	inner        driver.Connector
	dbPath       string
	policy       widePolicy
	makeSidecars bool
}

func (c privateConnector) Connect(ctx context.Context) (driver.Conn, error) {
	if c.makeSidecars {
		if err := makeSidecarFiles(c.dbPath); err != nil {
			return nil, err
		}
	}

	conn, err := c.inner.Connect(ctx)
	if err != nil {
		return nil, fmt.Errorf("connect: %w", err)
	}

	// Defense in depth: makeSidecarFiles, the modeof parameter and the checks
	// of openDatabase make these files private too. This check stays so that
	// a file that SQLite makes between those checks, or that a caller opens
	// without them, fails closed. It does not rely on any of them.
	if _, checkErr := inspectFiles(c.policy, databaseFiles(c.dbPath)[1:]...); checkErr != nil {
		return nil, errors.Join(checkErr, conn.Close())
	}

	return conn, nil
}

func (c privateConnector) Driver() driver.Driver { return c.inner.Driver() }

// driverConnector connects with the Open method of a driver and a DSN.
type driverConnector struct {
	inner driver.Driver
	dsn   string
}

func (c driverConnector) Connect(context.Context) (driver.Conn, error) {
	conn, err := c.inner.Open(c.dsn)
	if err != nil {
		return nil, fmt.Errorf("open: %w", err)
	}

	return conn, nil
}

func (c driverConnector) Driver() driver.Driver { return c.inner }

// openPrivate opens dsn for the database at dbPath with the file mode layers
// of privateConnector. The callers open files that the store staged, and a
// staged file can be in WAL mode, so the layers make the sidecar files too.
// An error of the driver passes through as it is.
func openPrivate(dsn, dbPath string) (*sql.DB, error) {
	probe, err := sql.Open("sqlite3", dsn)
	if err != nil {
		return nil, fmt.Errorf("open sqlite probe: %w", err)
	}

	inner := probe.Driver()

	if err := probe.Close(); err != nil {
		return nil, fmt.Errorf("close sqlite probe: %w", err)
	}

	connector := privateConnector{
		inner:        driverConnector{inner: inner, dsn: dsn},
		dbPath:       dbPath,
		policy:       refuseWide,
		makeSidecars: true,
	}

	return sql.OpenDB(connector), nil
}

// encodeDSNQuery encodes the parameters of a DSN. The driver decodes a URI
// parameter as SQLite does: it reads %XX and keeps a plus sign as it is. Go
// writes a space as a plus sign, which would change the path in the modeof
// parameter, so this function writes a space as %20. A plus sign in a value
// is %2B in both encodings.
func encodeDSNQuery(query url.Values) string {
	return strings.ReplaceAll(query.Encode(), "+", "%20")
}
