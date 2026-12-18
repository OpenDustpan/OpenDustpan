package modeladapter

import (
	"fmt"
	"syscall"

	"opendustpan.org/opendustpan/pkg/egress"
)

// DialGuard checks the resolved address of each connection of a client when
// the connection opens. Its Control method has the type of
// net.Dialer.Control.
type DialGuard interface {
	// Control refuses the connection to address. The error wraps
	// egress.ErrRefused.
	Control(network, address string, c syscall.RawConn) error
}

// Guard is the DialGuard that applies the egress rules of the installation.
type Guard struct {
	allow      egress.Allowlist
	publicOnly egress.PublicOnly
}

// NewDialGuard returns the guard for the allowlist a.
func NewDialGuard(a egress.Allowlist, publicOnly egress.PublicOnly) Guard {
	return Guard{allow: a, publicOnly: publicOnly}
}

// Control implements DialGuard.
func (g Guard) Control(network, address string, _ syscall.RawConn) error {
	if err := egress.CheckDialAddr(g.allow, g.publicOnly, network, address); err != nil {
		return fmt.Errorf("dial guard: %w", err)
	}

	return nil
}
