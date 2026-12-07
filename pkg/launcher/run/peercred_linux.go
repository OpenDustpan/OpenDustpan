package run

import (
	"fmt"
	"net"
	"syscall"

	"opendustpan.org/opendustpan/pkg/launcher"
)

// peerUID returns the user ID of the peer of c, as the kernel recorded it when
// the connection was made (SO_PEERCRED). An error wraps launcher.ErrPeerCred.
func peerUID(c *net.UnixConn) (uint32, error) {
	raw, err := c.SyscallConn()
	if err != nil {
		return 0, fmt.Errorf("%w: get the connection: %w", launcher.ErrPeerCred, err)
	}

	var cred *syscall.Ucred

	var credErr error

	err = raw.Control(func(fd uintptr) {
		cred, credErr = syscall.GetsockoptUcred(int(fd), syscall.SOL_SOCKET, syscall.SO_PEERCRED)
	})
	if err != nil {
		return 0, fmt.Errorf("%w: control the connection: %w", launcher.ErrPeerCred, err)
	}

	if credErr != nil || cred == nil {
		return 0, fmt.Errorf("%w: SO_PEERCRED: %w", launcher.ErrPeerCred, credErr)
	}

	return cred.Uid, nil
}
