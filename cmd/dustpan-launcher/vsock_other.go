//go:build !linux

package main

import (
	"context"
	"errors"
	"fmt"
	"net"
)

// dialVsock always fails: a sandbox with a vsock port runs on Linux only.
func dialVsock(context.Context, uint32) (net.Conn, error) {
	return nil, fmt.Errorf("vsock: %w", errors.ErrUnsupported)
}
