//go:build !linux

package run

import (
	"fmt"
	"net"

	"opendustpan.org/opendustpan/pkg/launcher"
)

// peerUID refuses every connection on a platform without the SO_PEERCRED option
// that peercred_linux.go reads. The helper server then answers no request:
// it fails closed.
func peerUID(_ *net.UnixConn) (uint32, error) {
	return 0, fmt.Errorf("%w: this platform has no SO_PEERCRED check", launcher.ErrPeerCred)
}
