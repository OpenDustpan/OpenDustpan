package stepchild

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"syscall"
)

// The socket that the bind operation makes.
const (
	// HelperSocket is the name of the socket node in the step directory.
	HelperSocket = "helper.sock"
	// SocketPayload is the first byte of the data in the message that carries
	// the listener to the launcher.
	SocketPayload = 'L'
	// PayloadLen is the length of the data in that message: SocketPayload, then
	// the device and the inode of the socket node, each as 8 bytes in little
	// endian order. The launcher compares them with its own stat of the node.
	PayloadLen = 1 + 8 + 8
	// MaxSocketPath is the longest path of a socket node: sun_path has 108
	// bytes, and one byte is the end NUL.
	MaxSocketPath = 107
)

// Errors of the bind operation.
var (
	// ErrSocketPath reports a socket path above MaxSocketPath bytes.
	ErrSocketPath = errors.New("the socket path is too long")
	// ErrNoChannel reports a standard output that is not a socket of the launcher.
	ErrNoChannel = errors.New("the standard output is not a channel")
	// ErrSocketNode reports a socket node that is not a socket of the child user with mode 0600.
	ErrSocketNode = errors.New("the socket node has another type, owner or mode")
)

func parseBind(args []string) (op, error) {
	const argc = 3

	if len(args) != argc || !cleanAbs(args[1]) || !stepDirIndex(filepath.Base(args[1])) || args[2] != HelperSocket {
		return op{}, fmt.Errorf("%w: bind takes a step directory and %s", ErrArgs, HelperSocket)
	}

	// Defense in depth: the launcher refuses a volume path that is too long
	// when it starts; this check stays so that the child alone cannot make a
	// node that sun_path cannot hold.
	if len(args[1])+1+len(HelperSocket) > MaxSocketPath {
		return op{}, ErrSocketPath
	}

	return newOp(opBind, args[1], HelperSocket), nil
}

// doBind binds the socket in the step directory, sets its mode 0600, checks
// the node, and sends the listener to the launcher over standard output in one
// message: the byte L, the device and the inode of the node, and one
// SCM_RIGHTS descriptor.
//
// The child opens the step directory once, with no following of a link, and
// binds and checks the node through that descriptor. A link at the step
// directory is refused, and a swap of the directory after the open changes
// nothing.
func doBind(o *op, in *IO) error {
	conn, ok := in.Stdout.(syscall.Conn)
	if !ok {
		return ErrNoChannel
	}

	parent, closeParent, err := openParent(o.dir)
	if err != nil {
		return err
	}

	root, err := openRoot(parent)
	if err != nil {
		return joinClose(err, closeParent)
	}

	in.Sys.Umask(stepUmask)

	return joinClose(closeRoot(root, bindAndSend(root, parent, o, conn, in)), closeParent)
}

func bindAndSend(root *os.Root, parent string, o *op, conn syscall.Conn, in *IO) error {
	// The bind does not unlink an old node: EADDRINUSE fails the step.
	l, err := net.ListenUnix("unix", &net.UnixAddr{Name: filepath.Join(parent, o.name), Net: "unix"})
	if err != nil {
		return fmt.Errorf("bind the socket: %w", err)
	}

	// The node stays after the child ends: the launcher and the helper use it.
	l.SetUnlinkOnClose(false)

	payload, err := checkNode(root, o.name, in)
	if err == nil {
		err = sendListener(l, conn, payload)
	}

	if cerr := l.Close(); cerr != nil {
		err = errors.Join(err, fmt.Errorf("close the listener: %w", cerr))
	}

	return err
}

// checkNode sets the mode 0600 on the node, and checks it again with no
// following of a link: a socket of the child user with mode 0600. It returns
// the data of the message to the launcher: the byte L, then the device and the
// inode of the node.
func checkNode(root *os.Root, name string, in *IO) ([]byte, error) {
	// The mode does not rely on the umask: it is a layer of its own.
	if err := root.Chmod(name, ownFileMode); err != nil {
		return nil, fmt.Errorf("set the mode of the socket: %w", err)
	}

	info, err := root.Lstat(name)
	if err != nil {
		return nil, fmt.Errorf("stat the socket: %w", err)
	}

	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || info.Mode().Type() != fs.ModeSocket || info.Mode().Perm() != ownFileMode ||
		info.Mode()&(fs.ModeSetuid|fs.ModeSetgid|fs.ModeSticky) != 0 || int(st.Uid) != in.Sys.Euid() {
		return nil, ErrSocketNode
	}

	payload := make([]byte, 0, PayloadLen)
	payload = append(payload, SocketPayload)
	id := devIno(st)
	payload = binary.LittleEndian.AppendUint64(payload, id[0])
	payload = binary.LittleEndian.AppendUint64(payload, id[1])

	return payload, nil
}

// sendListener sends the payload and the descriptor of l in one message over conn.
func sendListener(l *net.UnixListener, conn syscall.Conn, payload []byte) error {
	f, err := l.File()
	if err != nil {
		return fmt.Errorf("get the descriptor of the listener: %w", err)
	}

	raw, err := conn.SyscallConn()
	if err != nil {
		return errors.Join(fmt.Errorf("get the channel: %w", err), f.Close())
	}

	var sendErr error

	err = raw.Control(func(ch uintptr) {
		sendErr = syscall.Sendmsg(int(ch), payload, syscall.UnixRights(int(f.Fd())), nil, 0)
	})
	if err != nil {
		sendErr = errors.Join(sendErr, err)
	}

	if cerr := f.Close(); cerr != nil {
		sendErr = errors.Join(sendErr, cerr)
	}

	if sendErr != nil {
		return fmt.Errorf("send the listener: %w", sendErr)
	}

	return nil
}
