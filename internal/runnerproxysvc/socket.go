package runnerproxysvc

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"syscall"
)

// The errors of the socket of a claim.
var (
	// ErrSocketPath is the error for a socket path that the job proxy does not
	// listen on.
	ErrSocketPath = errors.New("the path of the proxy socket is not valid")
	// ErrSocketDir is the error for a socket directory of the runner that the
	// coordinator does not use.
	ErrSocketDir = errors.New("the socket directory of the runner is not valid")
	// ErrOperationID is the error for an operation ID that cannot be a part of
	// a socket path.
	ErrOperationID = errors.New("the operation ID is not valid as a path element")
	// ErrSpecSocket is the error for a claim whose spec already names a proxy
	// socket. Only the coordinator sets that field.
	ErrSpecSocket = errors.New("the sandbox spec of the claim already names a proxy socket")
)

const (
	// maxSocketPath is the longest path of a Unix socket that each supported
	// platform can bind: macOS has 104 bytes with the end byte.
	maxSocketPath = 103
	// maxOperationID is the longest operation ID in a socket path.
	maxOperationID = 64
	// socketName is the name of the socket in the directory of its claim.
	socketName = "proxy.sock"
	// modeClaimDir lets only the user of the coordinator enter the directory.
	modeClaimDir fs.FileMode = 0o700
	// modeSocket lets the user and the group of the job proxy connect, and no
	// other user of the host.
	modeSocket fs.FileMode = 0o660
	// writableByOthers are the permission bits that let another user replace
	// a directory of a claim.
	writableByOthers fs.FileMode = 0o022
	// claimSuffixBytes is the length of the random part of the directory of a
	// claim. It keeps a second claim of one operation away from a directory
	// that a stopped runner left.
	claimSuffixBytes = 4
)

// CheckSocketPath checks a path that the job proxy listens on. It returns an
// error that wraps ErrSocketPath for a path that is relative, not in its clean
// form, too long, or that names an existing file, a symbolic link included.
func CheckSocketPath(path string) error {
	switch {
	case !filepath.IsAbs(path):
		return fmt.Errorf("%w: %q is not absolute", ErrSocketPath, path)
	case filepath.Clean(path) != path:
		return fmt.Errorf("%w: %q is not in its clean form", ErrSocketPath, path)
	case len(path) > maxSocketPath:
		return fmt.Errorf("%w: %q is longer than %d bytes", ErrSocketPath, path, maxSocketPath)
	}

	_, err := os.Lstat(path)

	switch {
	case err == nil:
		return fmt.Errorf("%w: %q exists", ErrSocketPath, path)
	case !errors.Is(err, fs.ErrNotExist):
		return fmt.Errorf("%w: %w", ErrSocketPath, err)
	default:
		return nil
	}
}

// ListenSocket binds the Unix socket of a job proxy at path. Only the user and
// the group of the process can connect to it. The close of the listener
// removes the socket. It returns an error that wraps ErrSocketPath for a path
// that CheckSocketPath refuses.
func ListenSocket(ctx context.Context, path string) (net.Listener, error) {
	// Defense in depth: the kernel refuses to bind a path that exists, and it
	// does not follow a symbolic link there. This check stays so that a
	// relative path or a path with ".." never reaches the bind. It does not
	// rely on the caller or on the kernel.
	if err := CheckSocketPath(path); err != nil {
		return nil, err
	}

	var lc net.ListenConfig

	ln, err := lc.Listen(ctx, "unix", path)
	if err != nil {
		return nil, fmt.Errorf("listen on the proxy socket: %w", err)
	}

	if err = os.Chmod(path, modeSocket); err != nil {
		return nil, errors.Join(fmt.Errorf("set the mode of the proxy socket: %w", err), ln.Close())
	}

	return ln, nil
}

// claimListener is the listener on the socket of one claim. Only
// listenForClaim makes it, so its directory is always a new directory of that
// claim. Its close removes the directory with the socket.
type claimListener struct {
	net.Listener

	dir    string
	name   string
	remove sync.Once
}

// listenForClaim makes a new directory for the claim of operation in dir, and
// binds the socket of its job proxy in it. Two calls never give one path, also
// for one operation. It returns an error that wraps ErrOperationID or
// ErrSocketDir for an input that it refuses.
func listenForClaim(ctx context.Context, dir, operation string) (*claimListener, error) {
	// Defense in depth: the server makes the operation ID, and the root below
	// keeps the directory inside dir. This check stays so that an ID with a
	// separator or ".." never becomes a path. It relies on neither.
	if !validOperationID(operation) {
		return nil, ErrOperationID
	}

	if err := checkSocketDir(dir); err != nil {
		return nil, err
	}

	var suffix [claimSuffixBytes]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		return nil, fmt.Errorf("name the directory of the claim: %w", err)
	}

	name := operation + "-" + hex.EncodeToString(suffix[:])

	if err := inRoot(dir, func(root *os.Root) error { return root.Mkdir(name, modeClaimDir) }); err != nil {
		return nil, fmt.Errorf("make the directory of the claim in %q: %w", dir, err)
	}

	ln, err := ListenSocket(ctx, filepath.Join(dir, name, socketName))
	if err != nil {
		return nil, errors.Join(err, removeClaimDir(dir, name))
	}

	return &claimListener{Listener: ln, dir: dir, name: name, remove: sync.Once{}}, nil
}

// Close closes the listener. The first call also removes the directory of the
// claim.
func (l *claimListener) Close() error {
	err := l.Listener.Close()
	if err != nil {
		err = fmt.Errorf("close the proxy socket: %w", err)
	}

	l.remove.Do(func() { err = errors.Join(err, removeClaimDir(l.dir, l.name)) })

	return err
}

// path returns the path of the socket on the host.
func (l *claimListener) path() string { return filepath.Join(l.dir, l.name, socketName) }

// removeClaimDir removes the directory name in dir, through a root on dir.
func removeClaimDir(dir, name string) error {
	if err := inRoot(dir, func(root *os.Root) error { return root.RemoveAll(name) }); err != nil {
		return fmt.Errorf("remove the directory of the claim: %w", err)
	}

	return nil
}

// inRoot calls do with a root on dir.
func inRoot(dir string, do func(*os.Root) error) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return fmt.Errorf("open the directory: %w", err)
	}

	return errors.Join(do(root), root.Close())
}

// checkSocketDir checks the socket directory of the runner. The path is
// absolute, in its clean form and names a directory with no symbolic link in
// it. The user of the coordinator owns the directory, and no other user can
// write to it. No user but root and the user of the coordinator can replace a
// parent. A user who can change one of them could put another socket in the
// place of the socket of a claim.
func checkSocketDir(dir string) error {
	if !filepath.IsAbs(dir) || filepath.Clean(dir) != dir {
		return fmt.Errorf("%w: %q is not an absolute path in its clean form", ErrSocketDir, dir)
	}

	if err := checkSocketParents(dir); err != nil {
		return err
	}

	info, uid, err := dirOwner(dir)

	switch {
	case err != nil:
		return err
	case uid != os.Geteuid():
		return fmt.Errorf("%w: the user of the runner does not own %q", ErrSocketDir, dir)
	case info.Mode().Perm()&writableByOthers != 0:
		return fmt.Errorf("%w: other users can write to %q; run chmod go-w on it", ErrSocketDir, dir)
	}

	return nil
}

// checkSocketParents checks each parent of dir from the root down, so that the
// path of each check has only parents that passed.
func checkSocketParents(dir string) error {
	parents := []string{filepath.Dir(dir)}
	for p := parents[0]; p != filepath.Dir(p); {
		p = filepath.Dir(p)
		parents = append(parents, p)
	}

	for _, p := range slices.Backward(parents) {
		if err := checkSocketParent(p); err != nil {
			return err
		}
	}

	return nil
}

// checkSocketParent checks one parent of the socket directory. Other users may
// write to a directory with the sticky bit, for example /tmp: they cannot
// rename or remove an entry of another user there.
func checkSocketParent(dir string) error {
	info, uid, err := dirOwner(dir)
	if err != nil {
		return err
	}

	if problem := parentProblem(info.Mode(), uid, os.Geteuid()); problem != "" {
		return fmt.Errorf("%w: %s %q", ErrSocketDir, problem, dir)
	}

	return nil
}

// parentProblem returns why the user self cannot trust a parent with the mode
// and the owner uid, or "".
func parentProblem(mode fs.FileMode, uid, self int) string {
	switch {
	case uid != 0 && uid != self:
		return "another user owns the parent"
	case mode.Perm()&writableByOthers != 0 && mode&fs.ModeSticky == 0:
		return "other users can replace entries of the parent"
	default:
		return ""
	}
}

// dirOwner returns the file info and the user ID of the owner of the directory
// dir. It returns ErrSocketDir for a symbolic link and for each other file.
func dirOwner(dir string) (fs.FileInfo, int, error) {
	info, err := os.Lstat(dir)
	if err != nil {
		return nil, 0, fmt.Errorf("%w: %w", ErrSocketDir, err)
	}

	if info.Mode()&fs.ModeSymlink != 0 {
		return nil, 0, fmt.Errorf("%w: %q is a symbolic link; use the path that it names", ErrSocketDir, dir)
	}

	if !info.IsDir() {
		return nil, 0, fmt.Errorf("%w: %q is not a directory", ErrSocketDir, dir)
	}

	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return nil, 0, fmt.Errorf("%w: the owner of %q is not known", ErrSocketDir, dir)
	}

	return info, int(st.Uid), nil
}

// validOperationID reports whether id has only letters, digits, "-" and "_",
// and a length from 1 to maxOperationID.
func validOperationID(id string) bool {
	if id == "" || len(id) > maxOperationID {
		return false
	}

	for _, r := range id {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_':
		default:
			return false
		}
	}

	return true
}
