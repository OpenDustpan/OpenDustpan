package stepchild

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// FilePayload is the data of the message that carries an open file of the
// checkout to the launcher.
const FilePayload = 'F'

// Errors of the open and create operations.
var (
	// ErrNoFile reports a file that does not exist.
	ErrNoFile = errors.New("the file does not exist")
	// ErrFileNode reports a file that is not a regular file of the child user.
	ErrFileNode = errors.New("the file is not a regular file of the step user")
)

// parseFile parses the operations open and create: a clean absolute checkout
// and a clean local path of a file in it.
func parseFile(args []string) (op, error) {
	const argc = 3

	if len(args) != argc || !cleanAbs(args[1]) || !filepath.IsLocal(args[2]) || args[2] == "." ||
		filepath.Clean(args[2]) != args[2] || strings.ContainsRune(args[2], 0) {
		return op{}, fmt.Errorf("%w: %s takes a clean absolute checkout and the path of a file in it", ErrArgs, args[0])
	}

	return newOp(args[0], args[1], args[2]), nil
}

// doFile opens a file of the checkout and sends its descriptor to the launcher
// over standard output, in one message. The launcher reads or writes the file
// through the descriptor, so its content never passes through the child and
// the time limit of the child does not limit the size.
//
// The operation open opens an existing file to read it. The operation create
// makes a new file with mode 0600 to write it, and refuses an entry that exists.
// Both resolve the path in an os.Root of the checkout, so no link leads out of
// it. The checkout itself is no link. O_EXCL refuses a link at the name of a new
// file.
func doFile(o *op, in *IO) error {
	conn, ok := in.Stdout.(syscall.Conn)
	if !ok {
		return ErrNoChannel
	}

	root, err := OpenCheckout(o.dir, in.Sys.Euid())
	if err != nil {
		return err
	}

	// O_NONBLOCK: the open of a FIFO that a step left does not wait for a writer.
	flags := os.O_RDONLY | syscall.O_NONBLOCK
	if o.kind == opCreate {
		in.Sys.Umask(stepUmask)

		flags = os.O_WRONLY | os.O_CREATE | os.O_EXCL
	}

	f, err := root.OpenFile(o.name, flags, ownFileMode)

	switch {
	case errors.Is(err, fs.ErrNotExist) && o.kind == opOpen:
		return closeRoot(root, ErrNoFile)
	case err != nil:
		return closeRoot(root, fmt.Errorf("open the file: %w", err))
	default:
	}

	if err = checkFile(f, in); err == nil {
		err = sendFile(f, conn, []byte{FilePayload})
	}

	return closeRoot(root, joinClose(err, f.Close))
}

// OpenCheckout opens the checkout dir as an os.Root. It refuses a link at dir and
// a directory of a user other than uid: a step can move the checkout and leave a
// link to a directory with credentials in its place.
func OpenCheckout(dir string, uid int) (*os.Root, error) {
	return openOwned(dir, uid)
}

// checkFile checks the open file through its descriptor: a regular file with
// the user of the child as owner.
//
// Defense in depth: the child opens files only in a checkout of its user; this
// check stays so that a file of another user in it is not sent.
func checkFile(f *os.File, in *IO) error {
	info, err := f.Stat()
	if err != nil {
		return fmt.Errorf("stat the file: %w", err)
	}

	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.Mode().IsRegular() || int(st.Uid) != in.Sys.Euid() {
		return ErrFileNode
	}

	return nil
}

// sendFile sends the payload and the descriptor of f in one message over conn.
func sendFile(f *os.File, conn syscall.Conn, payload []byte) error {
	raw, err := conn.SyscallConn()
	if err != nil {
		return fmt.Errorf("get the channel: %w", err)
	}

	var sendErr error

	err = raw.Control(func(ch uintptr) {
		sendErr = syscall.Sendmsg(int(ch), payload, syscall.UnixRights(int(f.Fd())), nil, 0)
	})
	if err = errors.Join(sendErr, err); err != nil {
		return fmt.Errorf("send the descriptor: %w", err)
	}

	return nil
}
