package sqlite

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"syscall"

	"opendustpan.org/opendustpan/pkg/backup"
)

// ErrFileMode reports a database file, or one of its -wal and -shm files,
// that group or other users can access. The database holds every secret,
// token hash and state of the installation, so only the owner may read it.
// The store refuses such a file and changes nothing: the operator decides
// what to do with the mode.
var ErrFileMode = errors.New("database file is not private to the owner")

// errWideMode and errHardLinks say why a file is not private. Each refusal
// that wraps ErrFileMode for this reason wraps one of them too, so that
// checkLiveFiles can name the repair.
var (
	errWideMode  = fmt.Errorf("%w: group or other users can access", ErrFileMode)
	errHardLinks = fmt.Errorf("%w: more than one hard link", ErrFileMode)
)

// widePolicy says what a check does with a file that group or other users can
// access: refuse it, or list it and go on.
type widePolicy bool

const (
	refuseWide widePolicy = false
	listWide   widePolicy = true
)

// WideFile is a database file that group or other users can access, with its
// permission bits.
type WideFile struct {
	// Path is the path of the file.
	Path string
	// Mode is the permission bits of the file.
	Mode os.FileMode
}

const (
	// databaseFileMode lets only the owner read and write a database file.
	databaseFileMode os.FileMode = 0o600

	// groupOtherBits are the permission bits that no database file may have.
	groupOtherBits os.FileMode = 0o077

	// walSuffix and shmSuffix name the files that SQLite makes next to the
	// database file in write-ahead log mode.
	walSuffix = "-wal"
	shmSuffix = "-shm"
)

// CheckFileMode checks the database file at path and its -wal and -shm files.
// A file that does not exist passes: the store makes it with mode 0600. A
// file that is not a regular file fails, so does a file with more than one
// hard link, and so does a file that group or
// other users can access, with an error that wraps ErrFileMode and names the
// command that fixes it. It changes no file. A symbolic link at path is
// followed, as Open does.
func CheckFileMode(path string) error {
	_, err := inspectDatabasePath(path, refuseWide)

	return err
}

// CheckFileModeAllowWide checks the database file at path and its -wal and
// -shm files for an operator who accepted a wider mode. A file that group or
// other users can access passes, and the answer lists it with its mode, so
// the caller can log it. A file that is not a regular file or has more than one hard link
// still fails with an error that wraps ErrFileMode, and so does a symbolic link in place of a
// -wal or -shm file. It changes no file.
func CheckFileModeAllowWide(path string) ([]WideFile, error) {
	return inspectDatabasePath(path, listWide)
}

// inspectDatabasePath resolves path as Open does and inspects the three
// database files.
func inspectDatabasePath(path string, policy widePolicy) ([]WideFile, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, fmt.Errorf("resolve database path: %w", err)
	}

	resolved, err := resolveDatabasePath(abs)
	if err != nil {
		return nil, fmt.Errorf("resolve database path: %w", err)
	}

	return inspectFiles(policy, databaseFiles(resolved)...)
}

// databaseFiles returns the database file and the two files that SQLite makes
// next to it.
func databaseFiles(path string) []string {
	return []string{path, path + walSuffix, path + shmSuffix}
}

// checkPrivateFiles checks each file in names. It follows no symbolic link at
// the last element, so a link in place of a file fails. A file that group or
// other users can access fails too.
//
// The check is path-based (Lstat). A process that can write to the directory
// can change a file between this check and the open. The private VFS
// (privateVFS) checks the file that SQLite opens (fstat) with the same rule,
// and the directory permissions are a third layer.
func checkPrivateFiles(names ...string) error {
	_, err := inspectFiles(refuseWide, names...)

	return err
}

// inspectFiles checks each file in names. A file that is not a regular file
// always fails. A file that group or other users can access fails, unless
// policy is listWide: the answer then lists that file with its mode and the
// check goes on.
func inspectFiles(policy widePolicy, names ...string) ([]WideFile, error) {
	var wide []WideFile

	for _, name := range names {
		info, err := os.Lstat(name)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}

		if err != nil {
			return nil, quotedPathError("check database file mode of", name, err)
		}

		isWide, err := checkFileInfo(name, info, policy)
		if err != nil {
			return nil, err
		}

		if isWide {
			wide = append(wide, WideFile{Path: name, Mode: info.Mode().Perm()})
		}
	}

	return wide, nil
}

// checkFileInfo checks the file name that info describes. A file that is not
// a regular file, or that has more than one hard link, always fails. A file
// that group or other users can access fails, unless policy is listWide: the
// answer is then true. The path checks (Lstat) and the check of the open file
// (fstat, see privateVFS) both use this function, so the two layers apply one
// rule.
func checkFileInfo(name string, info os.FileInfo, policy widePolicy) (bool, error) {
	if !info.Mode().IsRegular() {
		return false, fmt.Errorf(
			"%w: %q is not a regular file: replace it with the database file or remove it", ErrFileMode, name,
		)
	}

	// A second hard link keeps a path to the data that the mode check of
	// this path does not see. The opt-out for a wide mode does not relax
	// this rule.
	if err := checkLinkCount(name, info); err != nil {
		return false, err
	}

	perm := info.Mode().Perm()
	if perm&groupOtherBits == 0 {
		return false, nil
	}

	if policy == listWide {
		return true, nil
	}

	return false, fmt.Errorf(
		"%w %q (mode %04o): run chmod 600 %q, "+
			"or change the mount permissions of the volume (Docker or Kubernetes) so that only the owner can access the file",
		errWideMode, name, perm, name,
	)
}

// checkLinkCount refuses the file name that info describes when it has more
// than one hard link. info comes from the path (Lstat) or from the open file
// (fstat): see checkFileInfo. A file whose link count the platform does not
// give fails too, so the check fails closed. Linux and macOS give the count.
func checkLinkCount(name string, info os.FileInfo) error {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || stat == nil {
		return fmt.Errorf("%w: the link count of %q is not known: the store cannot check it", ErrFileMode, name)
	}

	if links := widen(stat.Nlink); links > 1 {
		return fmt.Errorf(
			"%w: %q has %d hard links: run find / -samefile %q to list them, and remove the other links",
			errHardLinks, name, links, name,
		)
	}

	return nil
}

// widen answers n as a uint64. Nlink is uint16 on macOS and uint64 on Linux,
// so the conversion goes through a type parameter and builds on both.
func widen[T ~uint16 | ~uint32 | ~uint64](n T) uint64 {
	return uint64(n)
}

// quotedPathError wraps err with the operation and the path of the file, with
// the path quoted. A *os.PathError holds the raw path in its text, and a path
// can hold CR and LF, so the error keeps only the cause of the PathError. The
// wrap keeps errors.Is for the cause.
func quotedPathError(operation, path string, err error) error {
	cause := err

	if pathErr, ok := errors.AsType[*os.PathError](err); ok {
		cause = pathErr.Err
	}

	return fmt.Errorf("%s %q: %w", operation, path, cause)
}

// createDatabaseFile makes the empty database file at path with mode 0600.
// The create is exclusive, so it never follows a link at path and never opens
// an existing file: an existing name, a dangling link included, fails with an
// error that wraps os.ErrExist and makes no file.
func createDatabaseFile(path string) error {
	file, err := os.OpenFile(filepath.Clean(path), os.O_RDWR|os.O_CREATE|os.O_EXCL, databaseFileMode)
	if err != nil {
		return quotedPathError("create database file", path, err)
	}

	if closeErr := file.Close(); closeErr != nil {
		return quotedPathError("create database file", path, closeErr)
	}

	return nil
}

// makeSidecarFiles makes the -wal and -shm files of the database at path when
// they do not exist, with the mode of the database file. The SQLite driver
// makes a missing sidecar file with mode 0666 narrowed by the umask, so a
// file that the driver makes is open to group and other users until the next
// check. This function makes the file first, so the driver finds it.
//
// The create is exclusive and follows no link, and an existing file is not
// opened, not changed and not tightened: the checks of the store decide on it
// and refuse a wide mode or a link. A missing database file makes no sidecar
// file, and the check decides there too.
func makeSidecarFiles(path string) error {
	return makeFilesOf(path, databaseFiles(path)[1:]...)
}

// makeFilesOf makes each missing file in names with the mode of the database
// file at path, by the rules of makeSidecarFiles.
func makeFilesOf(path string, names ...string) error {
	info, err := os.Lstat(path)

	switch {
	case errors.Is(err, os.ErrNotExist):
		return nil
	case err != nil:
		return quotedPathError("check database file", path, err)
	case !info.Mode().IsRegular():
		// The checks of the store refuse a database file that is not regular.
		return nil
	}

	for _, name := range names {
		file, createErr := os.OpenFile(filepath.Clean(name), os.O_RDWR|os.O_CREATE|os.O_EXCL, info.Mode().Perm())
		if errors.Is(createErr, os.ErrExist) {
			continue
		}

		if createErr != nil {
			return quotedPathError("create database sidecar file", name, createErr)
		}

		// The create narrows the mode by the umask. The file has the mode of
		// the database file, whatever the umask, so a sidecar file that SQLite
		// makes has the mode that the operator gave to the database file. The
		// file is the one that this call made (the create is exclusive), so
		// the change follows no link.
		if chmodErr := file.Chmod(info.Mode().Perm()); chmodErr != nil {
			return errors.Join(quotedPathError("set mode of database sidecar file", name, chmodErr), file.Close())
		}

		if closeErr := file.Close(); closeErr != nil {
			return quotedPathError("create database sidecar file", name, closeErr)
		}
	}

	return nil
}

// prepareDatabaseFile makes the database file with mode 0600 when it does not
// exist, and then checks the file and its sidecar files. It never widens a
// mode and never tightens one: an existing file with a wider mode fails with
// ErrFileMode. With listWide, an existing file with a wider mode passes and
// the answer lists it, so the caller can log it. The create, the exclusive
// create and the refusal of a file that is not regular do not change with
// policy. The create is exclusive, so it does not follow a link that
// another process puts at path after the check.
//
// The umask can only narrow the requested mode, so the file never has more
// than 0600.
func prepareDatabaseFile(path string, policy widePolicy) ([]WideFile, error) {
	_, err := os.Lstat(path)

	switch {
	case err == nil:
		// The file exists: the check below decides.
	case errors.Is(err, os.ErrNotExist):
		// Another process can make the file between the Lstat and the create.
		// The check below then decides on that file.
		if createErr := createDatabaseFile(path); createErr != nil && !errors.Is(createErr, os.ErrExist) {
			return nil, createErr
		}
	default:
		return nil, quotedPathError("check database file", path, err)
	}

	// Defense in depth: Open and openDatabase check the mode too, and the
	// startup check of the command does as well. This check stays so that
	// a new caller of this function cannot skip it, and so that a file that
	// another process made between the Lstat and the create is checked.
	return inspectFiles(policy, databaseFiles(path)...)
}

// wideFileName names the file at path in a log line: the database file, its -wal
// file or its -shm file. The path is a part of the database setting, which can be
// a secret in the wrong place, so no log line shows it.
func (s *Store) wideFileName(path string) string {
	switch path {
	case s.path + walSuffix:
		return walSuffix + " file"
	case s.path + shmSuffix:
		return shmSuffix + " file"
	default:
		return "database file"
	}
}

// warnWideFiles writes one warning for each file in wide, with its name and
// mode. Open calls it when the operator allowed a wider mode, so each start
// shows which files the server uses with a mode that is not private.
func (s *Store) warnWideFiles(ctx context.Context, wide []WideFile) {
	for _, file := range wide {
		s.logger.WarnContext(ctx,
			"database file allows group or other access: the server starts because the operator allowed this",
			slog.String("file", s.wideFileName(file.Path)),
			slog.String("mode", fmt.Sprintf("%04o", file.Mode)),
		)
	}
}

// checkLiveFiles refuses a restore while a file of the live database is not
// private to the owner. It writes the file and the repair to the server log,
// because the restore stores a text with no path. The error also wraps the error
// of the backup package whose text the restore stores, so that the answer of the
// API names the repair.
//
// Defense in depth: privateVFS checks the database file when a step of the
// restore opens it. That check stays, because the mode can change after this
// one. It is weaker for the other files: the open of a wide -wal file fails
// without ErrFileMode, and the VFS does not see the -shm file. This check covers
// all three files and does not rely on privateVFS.
func (s *Store) checkLiveFiles(ctx context.Context) error {
	_, err := inspectFiles(s.widePolicy(), databaseFiles(s.path)...)

	if errors.Is(err, errWideMode) || errors.Is(err, errHardLinks) {
		s.logger.ErrorContext(ctx, "restore refused: a file of the live database is not private to the owner",
			slog.String("repair", err.Error()))
	}

	switch {
	case errors.Is(err, errWideMode):
		return fmt.Errorf("%w: %w", backup.ErrLiveDatabaseWide, err)
	case errors.Is(err, errHardLinks):
		return fmt.Errorf("%w: %w", backup.ErrLiveDatabaseLinked, err)
	default:
		return err
	}
}

// widePolicy answers what the checks of the store do with a wide file: the
// store lists it only when the operator allowed it.
func (s *Store) widePolicy() widePolicy {
	if s.allowWideFileMode {
		return listWide
	}

	return refuseWide
}

// mergeWide answers the union of two lists of wide files, with one entry for
// each path. The first list keeps its order, then the new paths of the second.
func mergeWide(first, second []WideFile) []WideFile {
	merged := slices.Clone(first)

	for _, file := range second {
		if !slices.ContainsFunc(merged, func(known WideFile) bool { return known.Path == file.Path }) {
			merged = append(merged, file)
		}
	}

	return merged
}
