package run

import (
	"context"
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

// ownerFileMode is the mode of each file that the launcher or the child writes
// for a step.
const ownerFileMode = 0o600

// mkdirProfile makes the directory profile in the directory of a step.
func (s stepIdentity) mkdirProfile(ctx context.Context, sDir string) error {
	root, err := os.OpenRoot(sDir)
	if err != nil {
		return fmt.Errorf("%w: open the directory of the step: %w", ErrStepOwner, err)
	}

	err = s.mkdirIn(ctx, root, sDir, profileDir)

	if cerr := root.Close(); cerr != nil && err == nil {
		err = fmt.Errorf("close the directory of the step: %w", cerr)
	}

	return err
}

// mkdirIn makes name in root. For a step user the child gets the directory of
// the step as its parent argument.
func (s stepIdentity) mkdirIn(ctx context.Context, root *os.Root, sDir, name string) error {
	if s.user == nil {
		return s.mkdir(ctx, root, name)
	}

	if err := s.runChild(ctx, []string{"mkdir", sDir, name}, nil, io.Discard); err != nil {
		return mapMkdirError(err)
	}

	return s.checkDir(root, name)
}

// writeProfile writes the content to a new file with mode 0600 in the profile
// directory of a step. The file must not exist, and a link is not followed.
// The content has at most stepchild.MaxWriteBytes bytes.
func (s stepIdentity) writeProfile(ctx context.Context, sDir, name string, content io.Reader) error {
	if s.user != nil {
		return s.runChild(ctx, []string{"write", sDir, profileDir, name}, content, io.Discard)
	}

	data, err := io.ReadAll(io.LimitReader(content, stepchild.MaxWriteBytes+1))
	if err != nil {
		return fmt.Errorf("read the content: %w", err)
	}

	if len(data) > stepchild.MaxWriteBytes {
		return fmt.Errorf("%w: the content has more than %d bytes", ErrStepChild, stepchild.MaxWriteBytes)
	}

	root, err := os.OpenRoot(filepath.Join(sDir, profileDir))
	if err != nil {
		return fmt.Errorf("open the profile directory: %w", err)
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
		return fmt.Errorf("write the profile file: %w", err)
	}

	return nil
}

// bindHelper makes the socket helper.sock in the directory of a step, with
// mode 0600, and returns its listener. With a step user, the child binds it
// and sends the descriptor over a SOCK_SEQPACKET socketpair on its standard
// output. The launcher checks the descriptor before its first use.
func (s stepIdentity) bindHelper(ctx context.Context, sDir string) (*net.UnixListener, error) {
	want := filepath.Join(sDir, stepchild.HelperSocket)

	if s.user == nil {
		return bindInProcess(sDir, want)
	}

	ends, err := newChannel()
	if err != nil {
		return nil, err
	}

	childEnd, ownEnd := ends.child, ends.own

	defer closeQuietly(ownEnd)

	runErr := s.runChild(ctx, []string{"bind", sDir, stepchild.HelperSocket}, nil, childEnd)
	// The launcher closes its copy of the child end, so that the read below
	// ends when the child ends.
	closeQuietly(childEnd)

	if runErr != nil {
		return nil, fmt.Errorf("%w: %w", ErrHelperSocket, runErr)
	}

	return receiveListener(int(ownEnd.Fd()), want)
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
func bindInProcess(sDir, want string) (*net.UnixListener, error) {
	old := syscall.Umask(ownerUmask)
	defer syscall.Umask(old)

	root, err := os.OpenRoot(sDir)
	if err != nil {
		return nil, fmt.Errorf("%w: open the directory of the step: %w", ErrHelperSocket, err)
	}

	defer closeRoot(root)

	l, err := net.ListenUnix("unix", &net.UnixAddr{Name: want, Net: "unix"})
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
		return nil, joinClose(fmt.Errorf("%w: %w", ErrHelperSocket, err), l)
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
