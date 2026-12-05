package sqlite

import (
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"testing"
)

// The ncruces driver makes a -wal or -shm file with mode 0666 narrowed by the
// umask. These tests send hostile input to each layer that keeps the files
// private, as if the other layers did not exist.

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

	//nolint:gosec // The test needs a wide file.
	if err := os.WriteFile(wal, []byte("x"), 0o644); err != nil {
		t.Fatalf("write wal: %v", err)
	}

	//nolint:gosec // The test needs a wide file.
	if err := os.Chmod(wal, 0o644); err != nil {
		t.Fatalf("chmod wal: %v", err)
	}

	if err := makeSidecarFiles(path); err != nil {
		t.Fatalf("makeSidecarFiles: %v", err)
	}

	if got := sidecarModeOf(t, wal).Perm(); got != 0o644 {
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
