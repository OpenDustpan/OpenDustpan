package run

import (
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"syscall"

	"opendustpan.org/opendustpan/pkg/launcher/stepchild"
)

// profileDir is the directory of the credential files in the directory of a
// step.
const profileDir = "profile"

// stepDirItself names the directory of a step as the directory of a file.
const stepDirItself = "."

// ownerFileMode is the mode of each file that the launcher or the child writes
// for a step.
const ownerFileMode = 0o600

// mkdirProfile makes the directory profile in the directory of a step.
func (s stepIdentity) mkdirProfile(sDir string) error {
	return s.mkdirStep(sDir, profileDir)
}

// mkdirStep makes the directory name in the directory of a step. With a step
// user, a child makes it and a second child checks it: the launcher has no
// permission on the directory of the step user.
func (s stepIdentity) mkdirStep(sDir, name string) error {
	if s.user != nil {
		if err := s.runChild([]string{"mkdir", sDir, name}, nil, io.Discard); err != nil {
			return mapMkdirError(err)
		}

		return s.checkByChild(sDir, name)
	}

	root, err := os.OpenRoot(sDir)
	if err != nil {
		return fmt.Errorf("%w: open the directory of the step: %w", ErrStepOwner, err)
	}

	err = s.mkdir(root, name)

	if cerr := root.Close(); cerr != nil && err == nil {
		err = fmt.Errorf("close the directory of the step: %w", cerr)
	}

	return err
}

// checkByChild checks an entry of the directory of a step with a child of the
// step user: the type, the mode, the owner and the group.
func (s stepIdentity) checkByChild(sDir string, entry ...string) error {
	if err := s.runChild(append([]string{"check", sDir}, entry...), nil, io.Discard); err != nil {
		return fmt.Errorf("%w: %w", ErrStepOwner, err)
	}

	return nil
}

// checkStepFile checks a file that writeStepFile made.
func (s stepIdentity) checkStepFile(sDir, dir, name string) error {
	if s.user != nil {
		return s.checkByChild(sDir, dir, name)
	}

	return checkOwnedFile(filepath.Join(sDir, dir), name, s.owner())
}

// writeProfile writes the content to a new file with mode 0600 in the profile
// directory of a step. The file must not exist, and a link is not followed.
// The content has at most stepchild.MaxWriteBytes bytes.
func (s stepIdentity) writeProfile(sDir, name string, content io.Reader) error {
	return s.writeStepFile(sDir, profileDir, name, content)
}

// writeStepFile is writeProfile for the directory dir of the step: profileDir,
// or stepDirItself for the directory of the step.
func (s stepIdentity) writeStepFile(sDir, dir, name string, content io.Reader) error {
	if s.user != nil {
		return s.runChild([]string{"write", sDir, dir, name}, content, io.Discard)
	}

	data, err := io.ReadAll(io.LimitReader(content, stepchild.MaxWriteBytes+1))
	if err != nil {
		return fmt.Errorf("read the content: %w", err)
	}

	if len(data) > stepchild.MaxWriteBytes {
		return fmt.Errorf("%w: the content has more than %d bytes", ErrStepChild, stepchild.MaxWriteBytes)
	}

	root, err := os.OpenRoot(filepath.Join(sDir, dir))
	if err != nil {
		return fmt.Errorf("open the directory of the file: %w", err)
	}

	f, err := root.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY|syscall.O_NOFOLLOW, ownerFileMode)
	if err == nil {
		_, err = f.Write(data)
		if cerr := f.Close(); cerr != nil && err == nil {
			err = cerr
		}
	}

	if cerr := root.Close(); cerr != nil && err == nil {
		err = cerr
	}

	if err != nil {
		return fmt.Errorf("write the file: %w", err)
	}

	return nil
}

// listenFunc binds a listening Unix socket at a path.
type listenFunc func(path string) (*net.UnixListener, error)

// listenUnix is the listenFunc of the launcher: one bind call, with no unlink.
func listenUnix(path string) (*net.UnixListener, error) {
	l, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		return nil, fmt.Errorf("listen on the unix socket: %w", err)
	}

	return l, nil
}

// bindHelper makes the socket helper.sock in the directory of a step, with
// mode 0600, and returns its listener. With a step user, the child binds it
// and sends the descriptor over a SOCK_SEQPACKET socketpair on its standard
// output. The launcher checks the descriptor before its first use.
func (s stepIdentity) bindHelper(sDir string) (*net.UnixListener, error) {
	return s.bindHelperWith(sDir, listenUnix)
}

// bindHelperWith is bindHelper with the call that binds the socket in process.
// The tests pass a call that counts the binds.
func (s stepIdentity) bindHelperWith(sDir string, listen listenFunc) (*net.UnixListener, error) {
	want := filepath.Join(sDir, stepchild.HelperSocket)

	if s.user == nil {
		return bindInProcess(sDir, want, listen)
	}

	ends, err := newChannel()
	if err != nil {
		return nil, err
	}

	childEnd, ownEnd := ends.child, ends.own

	defer closeQuietly(ownEnd)

	runErr := s.runChild([]string{"bind", sDir, stepchild.HelperSocket}, nil, childEnd)
	// The launcher closes its copy of the child end, so that the read below
	// ends when the child ends.
	closeQuietly(childEnd)

	if runErr != nil {
		return nil, fmt.Errorf("%w: %w", ErrHelperSocket, runErr)
	}

	return receiveListener(int(ownEnd.Fd()), sDir, s.user.UID)
}

// closeQuietly closes f. A failed close of a descriptor that the launcher is
// done with has no effect on the result.
func closeQuietly(f *os.File) {
	if err := f.Close(); err != nil {
		return
	}
}

// bindInProcess binds the socket as the launcher user: umask 0077, mode 0600
// set again, and the same check of the node as the child makes.
func bindInProcess(sDir, want string, listen listenFunc) (*net.UnixListener, error) {
	old := syscall.Umask(ownerUmask)
	defer syscall.Umask(old)

	// Defense in depth: os.OpenRoot on sDir itself follows a link that leads
	// out of the step root. The directory of the step is opened through the
	// root of its parent, which refuses such a link, so the node stays in the
	// step root.
	stepRoot, err := os.OpenRoot(filepath.Dir(sDir))
	if err != nil {
		return nil, fmt.Errorf("%w: open the step root: %w", ErrHelperSocket, err)
	}

	defer closeRoot(stepRoot)

	root, err := stepRoot.OpenRoot(filepath.Base(sDir))
	if err != nil {
		return nil, fmt.Errorf("%w: open the directory of the step: %w", ErrHelperSocket, err)
	}

	defer closeRoot(root)

	l, err := listen(want)
	if err != nil {
		return nil, fmt.Errorf("%w: bind: %w", ErrHelperSocket, err)
	}

	l.SetUnlinkOnClose(false)

	if err = root.Chmod(stepchild.HelperSocket, ownerFileMode); err == nil {
		var uid uint32

		if uid, err = effectiveUID(); err == nil {
			err = checkNodeOwner(root, uid)
		}
	}

	if err != nil {
		if serr := stopListener(l); serr != nil {
			return nil, fmt.Errorf("%w: %w (close: %w)", ErrHelperSocket, err, serr)
		}

		return nil, fmt.Errorf("%w: %w", ErrHelperSocket, err)
	}

	return l, nil
}

// closeRoot closes root. A failed close has no effect on the result.
func closeRoot(root *os.Root) {
	if err := root.Close(); err != nil {
		return
	}
}

// joinClose closes l and returns err, with the error of the close added.
func joinClose(err error, l io.Closer) error {
	if cerr := l.Close(); cerr != nil {
		return fmt.Errorf("%w (close: %w)", err, cerr)
	}

	return err
}

// checkNodeOwner checks the socket node: a socket with mode 0600 and the
// owner uid, with no following of a link.
func checkNodeOwner(root *os.Root, uid uint32) error {
	info, err := root.Lstat(stepchild.HelperSocket)
	if err != nil {
		return fmt.Errorf("stat the socket: %w", err)
	}

	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || info.Mode().Type() != os.ModeSocket || info.Mode().Perm() != ownerFileMode || st.Uid != uid {
		return fmt.Errorf("%w: the socket node has another type, owner or mode", ErrHelperSocket)
	}

	return nil
}

// ownerUmask is the umask of the files that the launcher makes for a step: the
// owner only.
const ownerUmask = 0o077

// effectiveUID returns the effective user ID of the launcher.
func effectiveUID() (uint32, error) {
	uid, err := strconv.ParseUint(strconv.Itoa(os.Geteuid()), 10, 32)
	if err != nil {
		return 0, fmt.Errorf("read the user of the launcher: %w", err)
	}

	return uint32(uid), nil
}
