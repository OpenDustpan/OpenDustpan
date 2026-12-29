package sqlite

import (
	"bytes"
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"

	"github.com/ncruces/go-sqlite3/vfs"

	"opendustpan.org/opendustpan/internal/store/storeerr"
	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/store/storetest"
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

// sqliteConnector answers the connector of the driver for dsn, with no layer of
// the store.
func sqliteConnector(t *testing.T, dsn string) driver.Connector {
	t.Helper()

	probe, err := sql.Open("sqlite3", dsn)
	requireNoError(t, "open probe", err)

	defer func() { requireNoError(t, "close probe", probe.Close()) }()

	drv, ok := probe.Driver().(driver.DriverContext)
	if !ok {
		t.Fatalf("driver is a %T, want a driver.DriverContext", probe.Driver())
	}

	connector, err := drv.OpenConnector(dsn)
	requireNoError(t, "open connector", err)

	return connector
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

	requireOpenAndPrivate(t, sql.OpenDB(sqliteConnector(t, dsn)), path)
}

func TestConnectWhenTheLastConnectionDeletesTheSidecarFiles(t *testing.T) {
	t.Parallel()

	path := writeDatabaseStub(t)
	dsn := privateDSN(t, path)

	requireOpenAndPrivate(t, sql.OpenDB(privateConnector{
		inner:  removingConnector{Connector: sqliteConnector(t, dsn), path: path},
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

	// The database must have pages. SQLite deletes the -wal file of an empty
	// database with a shared lock only, so two first opens can disturb each
	// other. The lock of the store on the database file stops this in the
	// server.
	requireNoError(t, "make the database", openAndClose(t.Context(), path))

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

// probeVFS is the inner VFS of a private VFS under test. It calls onJournal
// before it opens a rollback journal.
type probeVFS struct {
	vfs.VFSFilename

	onJournal func(name *vfs.Filename, flags vfs.OpenFlag)
}

func (p probeVFS) OpenFilename(name *vfs.Filename, flags vfs.OpenFlag) (vfs.File, vfs.OpenFlag, error) {
	if flags&vfs.OPEN_MAIN_JOURNAL != 0 {
		p.onJournal(name, flags)
	}

	file, out, err := p.VFSFilename.OpenFilename(name, flags)
	if err != nil {
		return nil, out, fmt.Errorf("open: %w", err)
	}

	return file, out, nil
}

// Access reports a file with a name that is not valid as missing, so that
// SQLite goes on to the open of the file.
func (p probeVFS) Access(name string, flags vfs.AccessFlag) (bool, error) {
	if _, err := os.Lstat(name); errors.Is(err, syscall.ENAMETOOLONG) {
		return false, nil
	}

	ok, err := p.VFSFilename.Access(name, flags)
	if err != nil {
		return false, fmt.Errorf("access: %w", err)
	}

	return ok, nil
}

// writeThroughProbe writes to the database at path in rollback-journal mode,
// through a private VFS with a probe, and returns the error of the write.
func writeThroughProbe(
	t *testing.T, vfsName, path string, onJournal func(name *vfs.Filename, flags vfs.OpenFlag),
) error {
	t.Helper()

	inner := newPrivateVFS(refuseWide).VFSFilename
	vfs.Register(vfsName, privateVFS{
		VFSFilename: probeVFS{VFSFilename: inner, onJournal: onJournal}, policy: refuseWide,
	})
	t.Cleanup(func() { vfs.Unregister(vfsName) })

	dsn := (&url.URL{
		Scheme: fileScheme, Path: path, RawQuery: encodeDSNQuery(url.Values{dsnVFSKey: {vfsName}}),
	}).String()

	db, err := sql.Open("sqlite3", dsn)
	requireNoError(t, "open", err)

	defer func() { requireNoError(t, "close", db.Close()) }()

	if _, err = db.ExecContext(t.Context(), "CREATE TABLE t (id INTEGER)"); err != nil {
		return fmt.Errorf("create table: %w", err)
	}

	return nil
}

// A file that the store cannot make must not reach the driver. The name of the
// database is so long that the name of its journal is not valid.
func TestPrivateVFSStopsWhenItCannotMakeTheFile(t *testing.T) {
	t.Parallel()

	path := filepath.Join(filepath.Dir(writeDatabaseStub(t)), strings.Repeat("a", 250))
	requireNoError(t, "write database file", os.WriteFile(path, nil, databaseFileMode))

	opened := false

	err := writeThroughProbe(t, "dustpan-test-stop", path, func(*vfs.Filename, vfs.OpenFlag) { opened = true })
	if err == nil || opened {
		t.Fatalf("write = %v, journal opened by the driver = %t, want an error and no open", err, opened)
	}
}

// An open that must not make a file makes none.
func TestMakeBeforeOpenNeedsTheCreateFlag(t *testing.T) {
	t.Parallel()

	calls := 0

	err := writeThroughProbe(
		t,
		"dustpan-test-create",
		writeDatabaseStub(t),
		func(name *vfs.Filename, flags vfs.OpenFlag) {
			calls++

			requireNoError(t, "remove journal", os.Remove(name.String()))
			requireNoError(t, "makeBeforeOpen", makeBeforeOpen(name, flags&^vfs.OPEN_CREATE))

			if _, statErr := os.Lstat(name.String()); !errors.Is(statErr, os.ErrNotExist) {
				t.Errorf("lstat journal = %v, want no file without OPEN_CREATE", statErr)
			}

			requireNoError(t, "makeBeforeOpen", makeBeforeOpen(name, flags))
		},
	)
	requireNoError(t, "write", err)

	if calls == 0 {
		t.Fatal("SQLite opened no journal, so the test proves nothing")
	}
}

// databasePair holds the paths of a staged and of a live database.
type databasePair struct{ staged, live string }

// stagedAndLive makes a staged database in rollback-journal mode and a live
// database in WAL mode that no connection holds open.
func stagedAndLive(t *testing.T) databasePair {
	t.Helper()

	pair := databasePair{staged: writeDatabaseStub(t), live: writeDatabaseStub(t)}

	for path, mode := range map[string]string{pair.staged: "delete", pair.live: "wal"} {
		db, err := openPrivate((&url.URL{
			Scheme: fileScheme, Path: path,
			RawQuery: encodeDSNQuery(url.Values{"_pragma": {"journal_mode(" + mode + ")"}}),
		}).String(), path)
		requireNoError(t, "open", err)

		_, err = db.ExecContext(t.Context(), "CREATE TABLE t (id INTEGER)")
		requireNoError(t, "create table", err)
		requireNoError(t, "close", db.Close())
	}

	return pair
}

// The restore writes the staged file with a rollback journal, which holds old
// pages of the database, and attaches the live database. Each file that SQLite
// makes for the two databases is private while the transaction is open.
func TestStagedOpensMakePrivateFiles(t *testing.T) {
	t.Parallel()

	for name, open := range map[string]func(string, widePolicy) (*sql.DB, error){
		"fenced": openFencedStaged, "first pass": openStagedFirstPass,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			pair := stagedAndLive(t)
			staged, live := pair.staged, pair.live

			conn, err := open(staged, refuseWide)
			requireNoError(t, "open staged", err)
			t.Cleanup(func() { requireNoError(t, "close", conn.Close()) })
			requireNoError(t, "attach", attachLiveDatabase(t.Context(), conn, live))

			tx, err := conn.BeginTx(t.Context(), nil)
			requireNoError(t, "begin", err)

			defer func() { requireNoError(t, "rollback", tx.Rollback()) }()

			for _, statement := range []string{
				"INSERT INTO main.t VALUES (1)", "INSERT INTO live.t VALUES (1)",
			} {
				_, err = tx.ExecContext(t.Context(), statement)
				requireNoError(t, statement, err)
			}

			for _, file := range []string{staged, staged + "-journal", live, live + walSuffix, live + shmSuffix} {
				if got := sidecarModeOf(t, file).Perm(); got != databaseFileMode {
					t.Errorf("%s mode = %04o, want %04o", file, got, databaseFileMode)
				}
			}
		})
	}
}

// The attach of a wide live database follows the choice of the operator.
func TestStagedOpenFollowsThePolicyOfTheLiveDatabase(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name    string
		policy  widePolicy
		refused bool
	}{
		{name: "refuse", policy: refuseWide, refused: true},
		{name: "allow", policy: listWide, refused: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			pair := stagedAndLive(t)
			staged, live := pair.staged, pair.live
			requireNoError(t, "chmod live", os.Chmod(live, wideMode()))

			conn, err := openFencedStaged(staged, tc.policy)
			requireNoError(t, "open staged", err)
			t.Cleanup(func() { requireNoError(t, "close", conn.Close()) })

			err = attachLiveDatabase(t.Context(), conn, live)
			if (err != nil) != tc.refused || errors.Is(err, ErrFileMode) != tc.refused {
				t.Fatalf("attach = %v, want ErrFileMode %t", err, tc.refused)
			}
		})
	}
}

// A restore into a live database with a wide mode works when the operator
// allows the mode: both opens of the staged file attach the live database with
// the policy of the store.
func TestRestoreIntoAnAllowedWideDatabase(t *testing.T) {
	t.Parallel()

	path := writeDatabaseStub(t)
	requireNoError(t, "chmod live", os.Chmod(path, wideMode()))

	st := openTestStore(t, path, WithAllowWideFileMode())
	staged := storetest.StageRestoreArea(t, st)

	_, err := st.ApplyRestoreArea(t.Context(), staged.Swap, staged.Area, backup.PlainSwap(false))
	requireNoError(t, "apply", err)
}

// A wide staged file is refused before the open, also when the operator allows
// a wide live database.
func TestStagedOpenRefusesAWideStagedFile(t *testing.T) {
	t.Parallel()

	for name, policy := range map[string]widePolicy{"refuse": refuseWide, "allow": listWide} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			staged := stagedAndLive(t).staged
			requireNoError(t, "chmod staged", os.Chmod(staged, wideMode()))

			conn, err := openFencedStaged(staged, policy)
			if err == nil {
				requireNoError(t, "close", conn.Close())
			}

			if !errors.Is(err, ErrFileMode) {
				t.Fatalf("open a wide staged file = %v, want ErrFileMode", err)
			}
		})
	}
}

// Without the option of the operator, each of the two steps that write the
// staged file or its work copy refuses a live database that became wide after the start. Each
// step runs alone here, as if the other one did not check.
func TestRestoreStepsRefuseAWideLiveDatabase(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		step func(ctx context.Context, st *Store, staged storetest.StagedArea, path string) error
	}{
		{name: "first pass", step: func(
			ctx context.Context, st *Store, staged storetest.StagedArea, path string,
		) error {
			work, err := st.workCopy(ctx, path)
			if err != nil {
				return err
			}

			return st.copyDurableFirstPass(ctx, staged.Swap, staged.Area, path, work)
		}},
		{name: "fence", step: func(
			ctx context.Context, st *Store, _ storetest.StagedArea, path string,
		) error {
			keep, err := st.liveBookkeeping(ctx)
			if err != nil {
				return err
			}

			_, err = st.fenceStagedFile(ctx, path, st.path, keep,
				func(context.Context, *sql.Tx, backup.KeepAccessResult) error { return nil })

			return err
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			st := openTestStore(t, writeDatabaseStub(t))
			staged := storetest.StageRestoreArea(t, st)

			path, err := st.areaPath(staged.Area)
			requireNoError(t, "area path", err)
			requireNoError(t, "chmod live", os.Chmod(st.path, wideMode()))

			if err = tc.step(t.Context(), st, staged, path); !errors.Is(err, ErrFileMode) {
				t.Fatalf("step = %v, want ErrFileMode", err)
			}
		})
	}
}

// requireRepairText fails the test when text does not name the file and the
// command that repairs it.
func requireRepairText(t *testing.T, text, file, command string) {
	t.Helper()

	if !strings.Contains(text, file) || !strings.Contains(text, command) {
		t.Fatalf("text %q does not name %q and %q", text, file, command)
	}
}

// Layer: the check of the live files before the restore changes a file. The
// operator changes the mode, or a backup tool makes a hard link. The error
// and the server log name the file, and the error wraps the one that the restore
// stores. After the repair the same restore works.
func TestRestoreNamesTheRepairOfALiveFile(t *testing.T) {
	t.Parallel()

	widen := func(path string) error { return os.Chmod(path, wideMode()) }
	link := func(path string) error { return os.Link(path, path+".copy") }

	for _, tc := range []struct {
		name          string
		opts          []Option
		spoil, repair func(path string) error
		command       string
		want          error
	}{
		{
			name: "chmod", opts: nil, spoil: widen,
			repair:  func(path string) error { return os.Chmod(path, databaseFileMode) },
			command: "run chmod 600", want: backup.ErrLiveDatabaseWide,
		},
		{
			name: "hard link", opts: nil, spoil: link,
			repair:  func(path string) error { return os.Remove(path + ".copy") },
			command: "run find / -samefile", want: backup.ErrLiveDatabaseLinked,
		},
		{
			name: "hard link with the opt-out", opts: []Option{WithAllowWideFileMode()}, spoil: link,
			repair:  func(path string) error { return os.Remove(path + ".copy") },
			command: "run find / -samefile", want: backup.ErrLiveDatabaseLinked,
		},
	} {
		for _, suffix := range []string{"", walSuffix, shmSuffix} {
			t.Run(tc.name+suffix, func(t *testing.T) {
				t.Parallel()

				st := openTestStore(t, writeDatabaseStub(t), tc.opts...)
				staged := storetest.StageRestoreArea(t, st)
				file := st.path + suffix

				var logs bytes.Buffer

				st.logger = slog.New(slog.NewTextHandler(&logs, nil))

				requireNoError(t, "spoil", tc.spoil(file))

				_, err := st.ApplyRestoreArea(t.Context(), staged.Swap, staged.Area, backup.PlainSwap(false))
				if !errors.Is(err, tc.want) || !errors.Is(err, ErrFileMode) {
					t.Fatalf("restore = %v, want %v and ErrFileMode", err, tc.want)
				}

				requireRepairText(t, err.Error(), strconv.Quote(file), tc.command)
				// The handler escapes the quotes of the path.
				requireRepairText(t, logs.String(), file+`\"`, tc.command)

				requireNoError(t, "repair", tc.repair(file))

				_, err = st.ApplyRestoreArea(t.Context(), staged.Swap, staged.Area, backup.PlainSwap(false))
				requireNoError(t, "restore after the repair", err)
			})
		}
	}
}
