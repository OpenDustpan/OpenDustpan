//go:build !linux

package run

import (
	"errors"
	"fmt"
	"net"
	"os"
)

// checkSocket refuses each descriptor: the launcher runs steps with a step
// user on Linux only.
func checkSocket(int) error {
	return fmt.Errorf("%w: a helper socket needs Linux", ErrHelperSocket)
}

// receiveListener refuses each message: see the Linux build.
func receiveListener(int, string, uint32) (*net.UnixListener, error) {
	return nil, fmt.Errorf("%w: a helper socket needs Linux", ErrHelperSocket)
}

// newChannel refuses: see the Linux build.
func newChannel() (channelEnds, error) {
	return channelEnds{}, fmt.Errorf("%w: a helper socket needs Linux", ErrHelperSocket)
}

// channelEnds are the two ends of the channel of a bind.
type channelEnds struct {
	child *os.File
	own   *os.File
}

// shutdownListener refuses: the launcher serves a helper socket on Linux only.
// The error is reported, so that a stop of a listener on another system is not
// a silent close alone.
func shutdownListener(*net.UnixListener) error {
	return fmt.Errorf("%w: shut down the listener: %w", ErrHelperSocket, errors.ErrUnsupported)
}
