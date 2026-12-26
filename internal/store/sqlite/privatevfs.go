package sqlite

import (
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"strings"

	"github.com/ncruces/go-sqlite3/vfs"
)

// The names of the SQLite VFS that checks each database file that it opens.
// One name for each wide policy, so a DSN cannot ask for a policy that the
// store did not choose.
const (
	privateVFSName     = "dustpan-private"
	privateWideVFSName = "dustpan-private-wide"

	// dsnVFSKey is the URI parameter that names the VFS of a connection.
	dsnVFSKey = "vfs"
)

// errNoOSVFS reports that the driver has no file VFS that opens by file name,
// so the private VFS cannot open a file. Every call then fails.
var errNoOSVFS = errors.New("the SQLite driver has no file VFS that the store can check")

// statFile is a file whose open descriptor gives its mode and link count. The
// file VFS of the driver wraps an *os.File, so its files have Stat.
type statFile interface {
	Stat() (fs.FileInfo, error)
}

// privateVFS opens each database file through the file VFS of the driver and
// then checks the file that it opened (fstat), with the rules of the path
// checks (checkFileInfo): a regular file, one hard link, and a mode that only
// the owner can access (a wide mode passes with listWide). A refused file is
// closed and the open fails, so SQLite never reads it.
//
// The path checks before and after the connect read the path, so a process
// that can write to the directory could put another file at the path between
// the check and the open. This VFS checks the file that SQLite really opens:
// the database file, the -wal file and each rollback journal. It returns the
// file of the inner VFS unchanged, so every optional file interface of the
// driver (locks, shared memory, the memory mapper, the write-ahead log
// options) stays as the driver gives it. Delete, Access and FullPathname are
// the methods of the inner VFS, so their errors keep the SQLite codes that the
// driver reads.
//
// Limit: SQLite opens the -shm file through the shared-memory code of the
// driver at its first use, not through this VFS. makeBeforeOpen makes that file
// private, the path checks of the store and of privateConnector cover it, and
// the directory permissions are the layer that stops a swap of it.
type privateVFS struct {
	vfs.VFSFilename

	policy widePolicy
}

// newPrivateVFS answers a private VFS on the file VFS of the driver.
func newPrivateVFS(policy widePolicy) privateVFS {
	inner, ok := vfs.Find("").(vfs.VFSFilename)
	if !ok {
		// Fail closed: with no file VFS, each call refuses.
		return privateVFS{VFSFilename: closedVFS{}, policy: policy}
	}

	return privateVFS{VFSFilename: inner, policy: policy}
}

// Open refuses a file by name only. The driver calls OpenFilename, because
// privateVFS implements vfs.VFSFilename.
func (p privateVFS) Open(name string, flags vfs.OpenFlag) (vfs.File, vfs.OpenFlag, error) {
	return nil, flags, fmt.Errorf("%w: open %q without its SQLite file name", ErrFileMode, name)
}

// OpenFilename opens name through the inner VFS and checks the open file. An
// anonymous temporary file (a nil name) has no path and no other link, so it
// is not checked. A failed open of the inner VFS fails with SQLITE_CANTOPEN:
// the wrap of its error hides the extended code of the driver, and the text
// of the error stays.
func (p privateVFS) OpenFilename(name *vfs.Filename, flags vfs.OpenFlag) (vfs.File, vfs.OpenFlag, error) {
	if err := makeBeforeOpen(name, flags); err != nil {
		return nil, flags, err
	}

	file, outFlags, err := p.VFSFilename.OpenFilename(name, flags)
	if err != nil {
		return nil, outFlags, fmt.Errorf("open sqlite file: %w", err)
	}

	if name == nil {
		return file, outFlags, nil
	}

	if checkErr := checkOpenFile(name.String(), file, p.policy); checkErr != nil {
		return nil, outFlags, errors.Join(checkErr, file.Close())
	}

	return file, outFlags, nil
}

// makeBeforeOpen makes the file that SQLite is about to open, when the file is
// missing and the driver would make it. The driver makes a file with mode 0666
// narrowed by the umask, and sets the mode after that or, for the -shm file,
// never.
//
// For the -wal file it makes the -shm file too. The last connection that
// closes deletes both files, and it needs the exclusive lock on the database
// file for this. SQLite also deletes the -wal file of a database with no pages,
// with a shared lock only, but it opens no -wal file for such a database. SQLite
// opens the -wal file when it holds a shared lock on the
// database file, and keeps this lock while it uses the -shm file. Thus no other
// connection, also of another process, can delete the files between this call
// and their use.
//
// A failure stops the open, because the driver could then make a wide file. An
// open that must not make a file (no OPEN_CREATE) makes none here.
//
// Defense in depth: privateConnector makes the files before the connect and
// checks them after it. This step does not rely on either: another connection
// can delete the files after privateConnector made them.
func makeBeforeOpen(name *vfs.Filename, flags vfs.OpenFlag) error {
	switch {
	case name == nil || flags&vfs.OPEN_CREATE == 0:
		return nil
	case flags&vfs.OPEN_WAL != 0:
		return makeSidecarFiles(name.Database())
	case flags&vfs.OPEN_MAIN_JOURNAL != 0:
		return makeFilesOf(name.Database(), name.String())
	default:
		return nil
	}
}

// closedVFS refuses each call. The private VFS uses it when the driver has no
// file VFS that opens by file name.
type closedVFS struct{}

// Open refuses the file.
func (closedVFS) Open(string, vfs.OpenFlag) (vfs.File, vfs.OpenFlag, error) {
	return nil, 0, errNoOSVFS
}

// OpenFilename refuses the file.
func (closedVFS) OpenFilename(*vfs.Filename, vfs.OpenFlag) (vfs.File, vfs.OpenFlag, error) {
	return nil, 0, errNoOSVFS
}

// Delete refuses the delete.
func (closedVFS) Delete(string, bool) error {
	return errNoOSVFS
}

// Access refuses the check.
func (closedVFS) Access(string, vfs.AccessFlag) (bool, error) {
	return false, errNoOSVFS
}

// FullPathname refuses the path.
func (closedVFS) FullPathname(string) (string, error) {
	return "", errNoOSVFS
}

// checkOpenFile checks the open file at path with checkFileInfo and policy. It
// reads the descriptor (fstat), not the path. A file that gives no mode fails,
// so the check fails closed.
func checkOpenFile(path string, file vfs.File, policy widePolicy) error {
	stat, ok := file.(statFile)
	if !ok {
		return fmt.Errorf("%w: the store cannot read the mode of the open file %q", ErrFileMode, path)
	}

	info, err := stat.Stat()
	if err != nil {
		return quotedPathError("check open database file", path, err)
	}

	if info == nil {
		return fmt.Errorf("%w: the store cannot read the mode of the open file %q", ErrFileMode, path)
	}

	_, err = checkFileInfo(path, info, policy)

	return err
}

// privateVFSNameOf answers the VFS name of policy.
func privateVFSNameOf(policy widePolicy) string {
	if policy == listWide {
		return privateWideVFSName
	}

	return privateVFSName
}

// registerPrivateVFS registers the private VFS of policy with the driver and
// answers its name.
func registerPrivateVFS(policy widePolicy) string {
	name := privateVFSNameOf(policy)
	registerPrivateVFSAs(name, policy)

	return name
}

// registerPrivateVFSAs registers the private VFS of policy under name, unless
// name already holds a private VFS of policy. Another VFS under the name, a
// private VFS of the other policy included, is replaced, so the name always
// opens files with the check of policy. A second register of the same value
// changes nothing that a connection sees.
func registerPrivateVFSAs(name string, policy widePolicy) {
	if known, ok := vfs.Find(name).(privateVFS); ok && known.policy == policy {
		return
	}

	vfs.Register(name, newPrivateVFS(policy))
}

// withPrivateVFS answers dsn with the URI parameter that opens the file
// through the private VFS of policy. A DSN that names another VFS fails with
// ErrFileMode, so no caller can open a database file without the check. The
// parameters of dsn are not decoded and encoded again, so their bytes do not
// change.
func withPrivateVFS(dsn string, policy widePolicy) (string, error) {
	parsed, err := url.Parse(dsn)
	if err != nil {
		return "", fmt.Errorf("read sqlite database name: %w", err)
	}

	// SQLite stops the read of the parameters at a '#', so a parameter that
	// follows it would not select the VFS. Refuse a DSN with a fragment.
	if parsed.Fragment != "" || strings.Contains(dsn, "#") {
		return "", fmt.Errorf("%w: the database name has a fragment: the store cannot add its SQLite VFS "+
			"to it", ErrFileMode)
	}

	name := registerPrivateVFS(policy)

	given, ok := parsed.Query()[dsnVFSKey]

	switch {
	case !ok:
		separator := "?"
		if strings.Contains(dsn, "?") {
			separator = "&"
		}

		return dsn + separator + dsnVFSKey + "=" + name, nil
	case len(given) == 1 && given[0] == name:
		return dsn, nil
	default:
		return "", fmt.Errorf("%w: the database name selects another SQLite VFS: the store opens its files "+
			"through its own VFS only", ErrFileMode)
	}
}
