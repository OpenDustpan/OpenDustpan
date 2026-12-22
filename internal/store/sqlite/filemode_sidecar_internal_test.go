package sqlite

import (
	"bytes"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// The ncruces driver makes a -wal or -shm file with mode 0666 narrowed by the
// umask. These tests send hostile input to each layer that keeps the files
// private, as if the other layers did not exist.
//
// The wiring tests (the tests of Open and openDatabase that check the modes of
// the -wal and -shm files that SQLite makes) fail without the layers only when
// the umask of the process is 022, and CI uses 022. With umask 077 the umask
// alone makes the files private, so such a test passes without the layers. The
// tests do not call syscall.Umask: it changes the umask of the whole process,
// and the parallel tests share it.

// wideMode is a mode that group and other users can read. The tests need files
// with this mode, and a function result keeps the linter from flagging each one.
func wideMode() os.FileMode { return 0o644 }

func writeDatabaseStub(t *testing.T) string {
	t.Helper()

	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatalf("resolve temp dir: %v", err)
	}

	path := filepath.Join(dir, "dustpan.db")

	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatalf("write database file: %v", err)
	}

	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatalf("chmod database file: %v", err)
	}

	return path
}

func sidecarModeOf(t *testing.T, path string) os.FileMode {
	t.Helper()

	info, err := os.Lstat(path)
	if err != nil {
		t.Fatalf("lstat %s: %v", path, err)
	}

	return info.Mode()
}

// Layer: makeSidecarFiles. A missing sidecar gets the mode of the database
// file, and never a wider one.
func TestMakeSidecarFilesUsesDatabaseMode(t *testing.T) {
	t.Parallel()

	path := writeDatabaseStub(t)

	if err := makeSidecarFiles(path); err != nil {
		t.Fatalf("makeSidecarFiles: %v", err)
	}

	for _, name := range databaseFiles(path)[1:] {
		if got := sidecarModeOf(t, name).Perm(); got&groupOtherBits != 0 {
			t.Fatalf("%s mode = %04o, want no group or other bits", name, got)
		}
	}
}

// Layer: makeSidecarFiles. Hostile input: a wide sidecar that exists. The
// function does not open it, and does not tighten it, so the check refuses it.
func TestMakeSidecarFilesKeepsExistingWideFile(t *testing.T) {
	t.Parallel()

	path := writeDatabaseStub(t)
	wal := path + walSuffix

	if err := os.WriteFile(wal, []byte("x"), wideMode()); err != nil {
		t.Fatalf("write wal: %v", err)
	}

	if err := os.Chmod(wal, wideMode()); err != nil {
		t.Fatalf("chmod wal: %v", err)
	}

	if err := makeSidecarFiles(path); err != nil {
		t.Fatalf("makeSidecarFiles: %v", err)
	}

	if got := sidecarModeOf(t, wal).Perm(); got != wideMode() {
		t.Fatalf("wal mode = %04o, want 0644: the function must not change an existing file", got)
	}

	if err := CheckFileMode(path); !errors.Is(err, ErrFileMode) {
		t.Fatalf("CheckFileMode = %v, want ErrFileMode", err)
	}
}

// Layer: makeSidecarFiles. Hostile input: a symbolic link in place of a
// sidecar. The function follows no link: it makes no file at the target.
func TestMakeSidecarFilesFollowsNoLink(t *testing.T) {
	t.Parallel()

	path := writeDatabaseStub(t)
	target := filepath.Join(filepath.Dir(path), "victim")

	if err := os.Symlink(target, path+shmSuffix); err != nil {
		t.Fatalf("symlink: %v", err)
	}

	if err := makeSidecarFiles(path); err != nil {
		t.Fatalf("makeSidecarFiles: %v", err)
	}

	if _, err := os.Lstat(target); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("link target exists (%v): the function followed the link", err)
	}

	if err := CheckFileMode(path); !errors.Is(err, ErrFileMode) {
		t.Fatalf("CheckFileMode = %v, want ErrFileMode for a link", err)
	}
}

// Layer: makeSidecarFiles. Hostile input: no database file, or a directory in
// its place. The function makes no sidecar file and leaves the decision to the
// checks of the store.
func TestMakeSidecarFilesNeedsRegularDatabaseFile(t *testing.T) {
	t.Parallel()

	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatalf("resolve temp dir: %v", err)
	}

	missing := filepath.Join(dir, "missing.db")
	asDir := filepath.Join(dir, "dir.db")

	if err := os.Mkdir(asDir, 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}

	for _, path := range []string{missing, asDir} {
		if err := makeSidecarFiles(path); err != nil {
			t.Fatalf("makeSidecarFiles(%s): %v", path, err)
		}

		for _, name := range databaseFiles(path)[1:] {
			if _, err := os.Lstat(name); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("%s exists (%v), want none", name, err)
			}
		}
	}
}

// Layer: the modeof parameter of the DSN, alone. With no makeSidecarFiles,
// the driver gives the -wal file the mode of the database file, whatever the
// umask is. Without the parameter the file has mode 0666 narrowed by the umask.
func TestModeOfParameterGivesWALFileDatabaseMode(t *testing.T) {
	t.Parallel()

	path := writeDatabaseStub(t)

	query := url.Values{}
	query.Set("modeof", path)
	query.Add("_pragma", "journal_mode(wal)")

	conn, err := openGuarded((&url.URL{Scheme: fileScheme, Path: path, RawQuery: query.Encode()}).String())
	if err != nil {
		t.Fatalf("open: %v", err)
	}

	t.Cleanup(func() {
		if closeErr := conn.Close(); closeErr != nil {
			t.Logf("close: %v", closeErr)
		}
	})

	if _, err := conn.ExecContext(t.Context(), "CREATE TABLE t (id INTEGER)"); err != nil {
		t.Fatalf("create table: %v", err)
	}

	if got := sidecarModeOf(t, path+walSuffix).Perm(); got&groupOtherBits != 0 {
		t.Fatalf("wal mode = %04o, want no group or other bits", got)
	}
}

// Layer: the check after the connect (privateConnector), alone. The DSN has no
// modeof parameter, so the driver keeps the mode of an existing -wal file, and
// the connector does not tighten it: the new connection fails with ErrFileMode.
func TestPrivateConnectorRefusesWideSidecarFile(t *testing.T) {
	t.Parallel()

	path := writeDatabaseStub(t)
	// modeof gives each file that SQLite makes the mode of the database file,
	// as the DSNs of the store do: the private VFS refuses a wide journal.
	dsn := (&url.URL{
		Scheme:   fileScheme,
		Path:     path,
		RawQuery: encodeDSNQuery(url.Values{"_pragma": {"journal_mode(wal)"}, "modeof": {path}}),
	}).String()

	// The first connection makes the -wal and -shm files, and stays open.
	first, err := openPrivate(dsn, path)
	if err != nil {
		t.Fatalf("openPrivate: %v", err)
	}

	t.Cleanup(func() {
		if closeErr := first.Close(); closeErr != nil {
			t.Logf("close: %v", closeErr)
		}
	})

	if _, execErr := first.ExecContext(t.Context(), "CREATE TABLE t (id INTEGER)"); execErr != nil {
		t.Fatalf("create table: %v", execErr)
	}

	if chmodErr := os.Chmod(path+shmSuffix, wideMode()); chmodErr != nil {
		t.Fatalf("chmod shm: %v", chmodErr)
	}

	second, err := openPrivate(dsn, path)
	if err != nil {
		t.Fatalf("openPrivate: %v", err)
	}

	t.Cleanup(func() {
		if closeErr := second.Close(); closeErr != nil {
			t.Logf("close: %v", closeErr)
		}
	})

	if pingErr := second.PingContext(t.Context()); !errors.Is(pingErr, ErrFileMode) {
		t.Fatalf("connect with a wide -shm file = %v, want ErrFileMode", pingErr)
	}

	if got := sidecarModeOf(t, path+shmSuffix).Perm(); got != wideMode() {
		t.Fatalf("-shm mode = %04o, want 0644: the connector must not change a file", got)
	}
}

func requireNoError(t *testing.T, what string, err error) {
	t.Helper()

	if err != nil {
		t.Fatalf("%s: %v", what, err)
	}
}

// requirePrivateFiles checks that each of the database files that exists has
// no group or other bits.
func requirePrivateFiles(t *testing.T, path string) {
	t.Helper()

	for _, file := range databaseFiles(path) {
		if _, err := os.Lstat(file); err != nil {
			continue
		}

		if got := sidecarModeOf(t, file).Perm(); got&groupOtherBits != 0 {
			t.Errorf("%s mode = %04o, want no group or other bits", file, got)
		}
	}
}

// The DSN holds the database path in the URL path and in the modeof
// parameter. A path with a character that has a meaning in a URL must open the
// file at that path, and no other file, with private files.
func TestOpenPathsWithURLCharacters(t *testing.T) {
	t.Parallel()

	names := []string{"a?b.db", "a&b.db", "a=b.db", "a%b.db", "a%20b.db", "a#b.db", "a b.db", "a+b.db", "100%.db"}

	for _, name := range names {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			dir, err := filepath.EvalSymlinks(t.TempDir())
			requireNoError(t, "resolve temp dir", err)

			path := filepath.Join(dir, name)

			st, err := Open(t.Context(), path)
			if err != nil {
				t.Fatalf("Open: %v", err)
			}

			_, err = st.conn.ExecContext(t.Context(), "CREATE TABLE t (id INTEGER)")
			requireNoError(t, "write", err)

			requirePrivateFiles(t, path)
			requireNoError(t, "close", st.Close())

			entries, err := os.ReadDir(dir)
			requireNoError(t, "read dir", err)

			for _, entry := range entries {
				if !strings.HasPrefix(entry.Name(), name) {
					t.Errorf("unexpected file %q beside the database %q", entry.Name(), name)
				}
			}
		})
	}
}

// makeWALFile makes the staged file at a new path a database in WAL mode, as a
// restore copy can be, with no sidecar files.
func makeWALFile(t *testing.T) string {
	t.Helper()

	path, err := snapshotPath(t.TempDir())
	requireNoError(t, "snapshotPath", err)

	prep, err := openGuarded("file:" + path + "?_pragma=journal_mode(wal)")
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}

	_, err = prep.ExecContext(t.Context(), "CREATE TABLE namespaces (id INTEGER)")
	requireNoError(t, "prepare table", err)
	requireNoError(t, "prepare close", prep.Close())

	for _, name := range databaseFiles(path)[1:] {
		if err := os.Remove(name); err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("remove %s: %v", name, err)
		}
	}

	return path
}

// Layers of the other openers (openSnapshot, openStagedAccess): a staged file
// in WAL mode gets private -wal and -shm files, and a wide file that was there
// fails the open. The file stays as it was.
func TestStagedOpenersKeepSidecarFilesPrivate(t *testing.T) {
	t.Parallel()

	openers := map[string]func(path string) (*sql.DB, error){
		"openSnapshot":     func(path string) (*sql.DB, error) { return openSnapshot(t.Context(), path) },
		"openStagedAccess": func(path string) (*sql.DB, error) { return openStagedAccess(t.Context(), path) },
	}

	for name, open := range openers {
		t.Run(name+" makes private files", func(t *testing.T) {
			t.Parallel()

			path := makeWALFile(t)

			conn, err := open(path)
			if err != nil {
				t.Fatalf("open: %v", err)
			}

			var count int64

			requireNoError(t, "read", conn.QueryRowContext(t.Context(), "SELECT COUNT(*) FROM namespaces").Scan(&count))
			requirePrivateFiles(t, path)
			requireNoError(t, "close", conn.Close())
		})

		t.Run(name+" refuses a wide file", func(t *testing.T) {
			t.Parallel()

			path := makeWALFile(t)

			requireNoError(t, "write shm", os.WriteFile(path+shmSuffix, nil, wideMode()))
			requireNoError(t, "chmod shm", os.Chmod(path+shmSuffix, wideMode()))

			conn, err := open(path)
			if err == nil {
				err = conn.PingContext(t.Context())

				requireNoError(t, "close", conn.Close())
			}

			if err == nil {
				t.Fatal("open with a wide -shm file succeeded")
			}

			if got := sidecarModeOf(t, path+shmSuffix).Perm(); got != wideMode() {
				t.Fatalf("-shm mode = %04o, want 0644: the opener must not change a file", got)
			}
		})
	}
}

// syncBuffer is a log destination that parallel goroutines can write.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	n, err := b.buf.Write(p)
	if err != nil {
		return n, fmt.Errorf("write log: %w", err)
	}

	return n, nil
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()

	return b.buf.String()
}

// Layer: the check before the connect (privateConnector), alone. A later
// connection of the pool connects while another connection holds the -wal
// file, which is wide now. The modeof parameter would tighten the file when the
// driver opens it, so the check must refuse the connect first: the error is
// ErrFileMode, the file keeps its mode, and one log line names the file and its
// mode.
func TestPoolConnectRefusesWideWALFileBeforeDriverChangesIt(t *testing.T) {
	t.Parallel()

	var logs syncBuffer

	logger := slog.New(slog.NewTextHandler(&logs, nil))

	dir, err := filepath.EvalSymlinks(t.TempDir())
	requireNoError(t, "resolve temp dir", err)

	path := filepath.Join(dir, "dustpan.db")

	st, err := Open(t.Context(), path, WithLogger(logger))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}

	st.conn.SetMaxIdleConns(0)

	held, err := st.conn.Conn(t.Context())
	requireNoError(t, "hold a connection", err)

	wal := path + walSuffix

	requireNoError(t, "chmod wal", os.Chmod(wal, wideMode()))

	second, err := st.conn.Conn(t.Context())
	if err == nil {
		requireNoError(t, "close second", second.Close())
		t.Error("a second connection with a wide -wal file succeeded")
	} else if !errors.Is(err, ErrFileMode) {
		t.Errorf("second connection = %v, want ErrFileMode", err)
	}

	if got := sidecarModeOf(t, wal).Perm(); got != wideMode() {
		t.Errorf("-wal mode = %04o, want 0644: the driver must not change the file before the check", got)
	}

	text := logs.String()
	if !strings.Contains(text, "database connection refused") || !strings.Contains(text, "0644") ||
		!strings.Contains(text, filepath.Base(wal)) {
		t.Errorf("log does not name the -wal file and its mode:\n%s", text)
	}

	requireNoError(t, "close held", held.Close())
	requireNoError(t, "close", st.Close())
}

// Layer: makeSidecarFiles. A sidecar file has the mode of the database file
// and not the mode that the umask leaves. Mode 0664 loses its group write bit
// under umask 022, so a create that only narrows by the umask fails this test.
func TestMakeSidecarFilesCopiesModeWhateverTheUmask(t *testing.T) {
	t.Parallel()

	path := writeDatabaseStub(t)
	const want os.FileMode = 0o664

	if err := os.Chmod(path, want); err != nil {
		t.Fatalf("chmod database file: %v", err)
	}

	if err := makeSidecarFiles(path); err != nil {
		t.Fatalf("makeSidecarFiles: %v", err)
	}

	for _, name := range databaseFiles(path)[1:] {
		if got := sidecarModeOf(t, name).Perm(); got != want {
			t.Fatalf("%s mode = %04o, want %04o", name, got, want)
		}
	}
}
