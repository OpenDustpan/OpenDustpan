package sqlite

import (
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/ncruces/go-sqlite3/vfs"
)

// errFstatFixture is the error of a Stat that fails in a test.
var errFstatFixture = errors.New("fstat failed")

// swapVFS puts the file at from in place of the file at to just before the
// first open of the main database file, and then opens the file through the
// file VFS of the driver. It plays a process that changes the file between
// the path check and the open.
type swapVFS struct {
	vfs.VFSFilename

	from, to string
	swapped  *atomic.Bool
}

// newSwapVFS answers a swapVFS on the file VFS of the driver.
func newSwapVFS(t *testing.T, from, to string) swapVFS {
	t.Helper()

	inner, ok := vfs.Find("").(vfs.VFSFilename)
	if !ok {
		t.Fatal("the driver has no file VFS that opens by file name")
	}

	return swapVFS{VFSFilename: inner, from: from, to: to, swapped: &atomic.Bool{}}
}

// OpenFilename swaps the file once, then opens name.
func (s swapVFS) OpenFilename(name *vfs.Filename, flags vfs.OpenFlag) (vfs.File, vfs.OpenFlag, error) {
	if flags&vfs.OPEN_MAIN_DB != 0 && s.swapped.CompareAndSwap(false, true) {
		if err := os.Rename(s.from, s.to); err != nil {
			return nil, flags, fmt.Errorf("swap the file: %w", err)
		}
	}

	file, outFlags, err := s.VFSFilename.OpenFilename(name, flags)
	if err != nil {
		return nil, outFlags, fmt.Errorf("open: %w", err)
	}

	return file, outFlags, nil
}

// registerTestVFS registers v under a name that only this test uses and
// answers the name. The name leaves the registry at the end of the test.
func registerTestVFS(t *testing.T, v vfs.VFS) string {
	t.Helper()

	name := "dustpan-test-" + strings.ReplaceAll(t.Name(), "/", "-")
	vfs.Register(name, v)
	t.Cleanup(func() { vfs.Unregister(name) })

	return name
}

// writeWideFile writes an empty file with a mode that group and other users
// can read, next to path, and answers its path.
func writeWideFile(t *testing.T, path string) string {
	t.Helper()

	wide := filepath.Join(filepath.Dir(path), "wide.db")

	if err := os.WriteFile(wide, nil, wideMode()); err != nil {
		t.Fatalf("write wide file: %v", err)
	}

	if err := os.Chmod(wide, wideMode()); err != nil {
		t.Fatalf("chmod wide file: %v", err)
	}

	return wide
}

// pingThrough opens the database at path through the VFS name and answers the
// error of the first connection.
func pingThrough(t *testing.T, path, name string) error {
	t.Helper()

	dsn := (&url.URL{Scheme: fileScheme, Path: path, RawQuery: encodeDSNQuery(url.Values{
		dsnVFSKey: {name}, "modeof": {path},
	})}).String()

	conn, err := sql.Open("sqlite3", dsn)
	if err != nil {
		t.Fatalf("open: %v", err)
	}

	t.Cleanup(func() {
		if closeErr := conn.Close(); closeErr != nil {
			t.Logf("close: %v", closeErr)
		}
	})

	if pingErr := conn.PingContext(t.Context()); pingErr != nil {
		return fmt.Errorf("ping: %w", pingErr)
	}

	return nil
}

// swapAndPing makes a private database file, checks its path, and opens it
// through the VFS that wrap answers for a VFS that puts a wide file at the
// path first. It answers the error of the open.
func swapAndPing(t *testing.T, wrap func(swapVFS) vfs.VFS) error {
	t.Helper()

	path := writeDatabaseStub(t)
	wide := writeWideFile(t, path)

	// The path check passes: the file at the path is private.
	if err := checkPrivateFiles(databaseFiles(path)...); err != nil {
		t.Fatalf("path check = %v, want nil", err)
	}

	swap := newSwapVFS(t, wide, path)
	err := pingThrough(t, path, registerTestVFS(t, wrap(swap)))

	if !swap.swapped.Load() {
		t.Fatal("the open did not swap the file")
	}

	return err
}

// TestPrivateVFSRefusesFileSwappedAfterThePathCheck proves that the check of
// the open file stops a file that another process puts at the path after the
// path check passed. The control case shows that the path check alone does
// not see the swap: the swapped file opens through the same swap with no
// private VFS.
func TestPrivateVFSRefusesFileSwappedAfterThePathCheck(t *testing.T) {
	t.Parallel()

	t.Run("private VFS refuses the swapped file", func(t *testing.T) {
		t.Parallel()

		private := func(swap swapVFS) vfs.VFS { return privateVFS{VFSFilename: swap, policy: refuseWide} }
		if err := swapAndPing(t, private); !errors.Is(err, ErrFileMode) {
			t.Fatalf("open of the swapped file = %v, want ErrFileMode", err)
		}
	})

	t.Run("without the private VFS the swapped file opens", func(t *testing.T) {
		t.Parallel()

		bare := func(swap swapVFS) vfs.VFS { return swap }
		if err := swapAndPing(t, bare); err != nil {
			t.Fatalf("open without the private VFS = %v, want nil", err)
		}
	})
}

// statOnlyFile is a vfs.File whose Stat answers what the test sets. Only Stat
// is called.
type statOnlyFile struct {
	vfs.File

	info fs.FileInfo
	err  error
}

func (f statOnlyFile) Stat() (fs.FileInfo, error) { return f.info, f.err }

// noStatFile is a vfs.File that gives no mode.
type noStatFile struct {
	vfs.File
}

// openFileFixture holds the paths of the hostile files of the open file test.
type openFileFixture struct {
	dir, private, wide, linked string
}

func newOpenFileFixture(t *testing.T) openFileFixture {
	t.Helper()

	dir := t.TempDir()

	write := func(name string, mode os.FileMode) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, nil, mode); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}

		if err := os.Chmod(path, mode); err != nil {
			t.Fatalf("chmod %s: %v", name, err)
		}

		return path
	}

	f := openFileFixture{
		dir:     dir,
		private: write("private.db", databaseFileMode),
		wide:    write("wide.db", wideMode()),
		linked:  write("linked.db", databaseFileMode),
	}

	if err := os.Link(f.linked, filepath.Join(dir, "second-link.db")); err != nil {
		t.Fatalf("link: %v", err)
	}

	return f
}

// statOf answers a file whose Stat gives the mode of the file at path.
func statOf(t *testing.T, path string) statOnlyFile {
	t.Helper()

	info, err := os.Lstat(path)
	if err != nil {
		t.Fatalf("lstat %s: %v", path, err)
	}

	return statOnlyFile{File: nil, info: info, err: nil}
}

// TestCheckOpenFileHostile proves that the check of the open file refuses
// each file that the path checks refuse, with the mode of the descriptor: a
// wide mode (passes only with listWide), a second hard link (refused with
// listWide too), a file that is not regular, and a file that gives no mode.
func TestCheckOpenFileHostile(t *testing.T) {
	t.Parallel()

	f := newOpenFileFixture(t)

	tests := []struct {
		name    string
		file    vfs.File
		policy  widePolicy
		wantErr error
	}{
		{"private file passes", statOf(t, f.private), refuseWide, nil},
		{"wide file is refused", statOf(t, f.wide), refuseWide, ErrFileMode},
		{"wide file passes with listWide", statOf(t, f.wide), listWide, nil},
		{"second hard link is refused", statOf(t, f.linked), refuseWide, ErrFileMode},
		{"second hard link is refused with listWide", statOf(t, f.linked), listWide, ErrFileMode},
		{"directory is refused", statOf(t, f.dir), listWide, ErrFileMode},
		{"file with no Stat is refused", noStatFile{File: nil}, listWide, ErrFileMode},
		{"nil info is refused", statOnlyFile{File: nil, info: nil, err: nil}, listWide, ErrFileMode},
		{"fstat error is refused", statOnlyFile{File: nil, info: nil, err: errFstatFixture}, listWide, errFstatFixture},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			err := checkOpenFile("/data/dustpan.db", tc.file, tc.policy)
			if tc.wantErr == nil && err != nil {
				t.Fatalf("checkOpenFile = %v, want nil", err)
			}

			if tc.wantErr != nil && !errors.Is(err, tc.wantErr) {
				t.Fatalf("checkOpenFile = %v, want %v", err, tc.wantErr)
			}
		})
	}
}

// TestWithPrivateVFSHostile proves that each private open selects the private
// VFS of its policy, and that a DSN that selects another VFS is refused.
func TestWithPrivateVFSHostile(t *testing.T) {
	t.Parallel()

	const db = "file:/data/d.db"

	tests := []struct {
		name    string
		dsn     string
		policy  widePolicy
		want    string
		wantErr error
	}{
		{"no query", db, refuseWide, db + "?vfs=dustpan-private", nil},
		{"query", db + "?mode=ro", refuseWide, db + "?mode=ro&vfs=dustpan-private", nil},
		{"wide policy", db, listWide, db + "?vfs=dustpan-private-wide", nil},
		{"same VFS stays", db + "?vfs=dustpan-private", refuseWide, db + "?vfs=dustpan-private", nil},
		{"driver VFS is refused", db + "?vfs=os", refuseWide, "", ErrFileMode},
		{"empty VFS is refused", db + "?vfs=", refuseWide, "", ErrFileMode},
		{"wide VFS for a strict open is refused", db + "?vfs=dustpan-private-wide", refuseWide, "", ErrFileMode},
		{"two VFS parameters are refused", db + "?vfs=dustpan-private&vfs=os", refuseWide, "", ErrFileMode},
		{"fragment that hides the VFS is refused", db + "#?vfs=os", refuseWide, "", ErrFileMode},
		{"empty fragment is refused", db + "?mode=ro#", refuseWide, "", ErrFileMode},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got, err := withPrivateVFS(tc.dsn, tc.policy)
			if tc.wantErr != nil && !errors.Is(err, tc.wantErr) {
				t.Fatalf("withPrivateVFS = %q, %v, want %v", got, err, tc.wantErr)
			}

			if tc.wantErr == nil && (err != nil || got != tc.want) {
				t.Fatalf("withPrivateVFS = %q, %v, want %q", got, err, tc.want)
			}
		})
	}
}

// TestPrivateOpensRefuseAnotherVFS proves that openPrivate and openGuardedFile
// do not open a database file through a VFS that the DSN selects, so no
// caller can skip the check of the open file.
func TestPrivateOpensRefuseAnotherVFS(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		open func(dsn, path string) (*sql.DB, error)
	}{
		{"openPrivate", openPrivate},
		{"openGuardedFile", func(dsn, path string) (*sql.DB, error) {
			return openGuardedFile(dsn, path, refuseWide, nil)
		}},
		{"openGuardedFile with listWide", func(dsn, path string) (*sql.DB, error) {
			return openGuardedFile(dsn, path, listWide, nil)
		}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			path := writeDatabaseStub(t)
			dsn := (&url.URL{Scheme: fileScheme, Path: path, RawQuery: "vfs=os"}).String()

			conn, err := tc.open(dsn, path)
			if err == nil {
				if closeErr := conn.Close(); closeErr != nil {
					t.Logf("close: %v", closeErr)
				}
			}

			if !errors.Is(err, ErrFileMode) {
				t.Fatalf("%s = %v, want ErrFileMode", tc.name, err)
			}
		})
	}
}

// TestRegisterPrivateVFSReplacesAnotherVFS proves that a name that holds
// another VFS, or a private VFS of the other policy, gets the private VFS of
// the policy, so the name never opens a file without the check.
func TestRegisterPrivateVFSReplacesAnotherVFS(t *testing.T) {
	t.Parallel()

	swap := newSwapVFS(t, "", "")

	tests := []struct {
		name    string
		holding vfs.VFS
	}{
		{"another VFS", swap},
		{"private VFS of the other policy", privateVFS{VFSFilename: swap, policy: listWide}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			name := registerTestVFS(t, tc.holding)
			registerPrivateVFSAs(name, refuseWide)

			got, ok := vfs.Find(name).(privateVFS)
			if !ok || got.policy != refuseWide {
				t.Fatalf("VFS %s = %#v, want the private VFS that refuses a wide file", name, vfs.Find(name))
			}
		})
	}
}

// TestClosedVFSRefusesEachCall proves that the private VFS with no file VFS of
// the driver fails closed.
func TestClosedVFSRefusesEachCall(t *testing.T) {
	t.Parallel()

	p := privateVFS{VFSFilename: closedVFS{}, policy: refuseWide}

	if _, _, err := p.OpenFilename(nil, vfs.OPEN_MAIN_DB); !errors.Is(err, errNoOSVFS) {
		t.Fatalf("OpenFilename = %v, want errNoOSVFS", err)
	}

	if _, _, err := p.Open("x", vfs.OPEN_MAIN_DB); !errors.Is(err, ErrFileMode) {
		t.Fatalf("Open = %v, want ErrFileMode", err)
	}

	if err := p.Delete("x", false); !errors.Is(err, errNoOSVFS) {
		t.Fatalf("Delete = %v, want errNoOSVFS", err)
	}

	if _, err := p.Access("x", vfs.ACCESS_EXISTS); !errors.Is(err, errNoOSVFS) {
		t.Fatalf("Access = %v, want errNoOSVFS", err)
	}

	if _, err := p.FullPathname("x"); !errors.Is(err, errNoOSVFS) {
		t.Fatalf("FullPathname = %v, want errNoOSVFS", err)
	}
}

// TestPrivateOpensCheckTheOpenDatabaseFile proves that openPrivate,
// openGuardedFile and openFencedStaged open the database file through the private VFS when the DSN
// names no VFS. Their connector checks only the -wal and -shm files by path,
// and makes them with one link, so only the check of the open file refuses a
// database file with a second hard link here. A wide policy does not relax
// the rule of one link.
func TestPrivateOpensCheckTheOpenDatabaseFile(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		open func(dsn, path string) (*sql.DB, error)
	}{
		{"openPrivate", openPrivate},
		{"openGuardedFile", func(dsn, path string) (*sql.DB, error) {
			return openGuardedFile(dsn, path, refuseWide, nil)
		}},
		{"openGuardedFile with listWide", func(dsn, path string) (*sql.DB, error) {
			return openGuardedFile(dsn, path, listWide, nil)
		}},
		{"openFencedStaged", func(_, path string) (*sql.DB, error) {
			return openFencedStaged(path, refuseWide)
		}},
		{"openFencedStaged with listWide", func(_, path string) (*sql.DB, error) {
			return openFencedStaged(path, listWide)
		}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			path := writeDatabaseStub(t)
			if err := os.Link(path, path+".second"); err != nil {
				t.Fatalf("link: %v", err)
			}

			dsn := (&url.URL{
				Scheme: fileScheme, Path: path, RawQuery: encodeDSNQuery(url.Values{"modeof": {path}}),
			}).String()

			conn, err := tc.open(dsn, path)
			if err != nil {
				t.Fatalf("%s = %v, want a pool", tc.name, err)
			}

			t.Cleanup(func() {
				if closeErr := conn.Close(); closeErr != nil {
					t.Logf("close: %v", closeErr)
				}
			})

			if err := conn.PingContext(t.Context()); !errors.Is(err, ErrFileMode) {
				t.Fatalf("ping = %v, want ErrFileMode", err)
			}
		})
	}
}
