package sqlite

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"log/slog"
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
//  3. Each time SQLite opens a file of the database, the private VFS
//     (privateVFS) checks the open file by its descriptor. The DSN of the
//     caller cannot select another VFS: openPrivate and openGuardedFile add
//     the parameter.
//  4. Before SQLite opens the -wal file, the private VFS makes a missing -wal
//     and -shm file (makeBeforeOpen). Another connection can delete the files
//     that step 1 made, for example the last connection that closes. It cannot
//     delete these, because SQLite holds a lock on the database file.
//  5. After the connect, this connector checks each sidecar file that exists.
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
	logger       *slog.Logger // nil writes no log line
}

func (c privateConnector) Connect(ctx context.Context) (driver.Conn, error) {
	sidecars := databaseFiles(c.dbPath)[1:]

	// The driver sets the mode of an existing -wal file when it opens the file
	// (the modeof parameter), so a wide file must fail here, before the
	// driver can change it, and not after the connect.
	//
	// Defense in depth: openDatabase checks the files before its first connect.
	// This check stays because later connections of the pool connect on their
	// own, and a file can be wide again after the first connect. It does not
	// rely on the check of openDatabase, on makeSidecarFiles or on the check
	// after the connect.
	if _, err := inspectFiles(c.policy, sidecars...); err != nil {
		return nil, c.refuse(ctx, err)
	}

	if c.makeSidecars {
		if err := makeSidecarFiles(c.dbPath); err != nil {
			return nil, err
		}
	}

	conn, err := c.inner.Connect(ctx)
	if err != nil {
		return nil, fmt.Errorf("connect: %w", err)
	}

	// Defense in depth: the check before the connect, makeSidecarFiles, the
	// modeof parameter and the checks of openDatabase make these files private
	// too. This check stays so that a file that SQLite makes while it connects,
	// or that a caller opens without them, fails closed. It does not rely on
	// any of them.
	if _, checkErr := inspectFiles(c.policy, sidecars...); checkErr != nil {
		return nil, errors.Join(c.refuse(ctx, checkErr), conn.Close())
	}

	return conn, nil
}

func (c privateConnector) Driver() driver.Driver { return c.inner.Driver() }

// refuse writes one log line for a refused connection and returns err. The
// error text names the file and its mode.
func (c privateConnector) refuse(ctx context.Context, err error) error {
	if c.logger != nil {
		c.logger.WarnContext(ctx, "database connection refused: a file of the database is not private to the owner",
			slog.String("error", err.Error()))
	}

	return err
}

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
// SQLite opens each file through the private VFS, which checks the open file.
// An error of the driver passes through as it is.
func openPrivate(dsn, dbPath string) (*sql.DB, error) {
	dsn, err := withPrivateVFS(dsn, refuseWide)
	if err != nil {
		return nil, err
	}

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
		logger:       nil,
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
