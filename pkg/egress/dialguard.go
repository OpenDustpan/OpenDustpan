package egress

import (
	"fmt"
	"net/netip"
	"syscall"
)

// DialGuard checks the resolved address of each connection of a model
// client when the connection opens. Its Control method has the type of
// net.Dialer.Control, so the client sets it on the dialer that it owns.
type DialGuard interface {
	// Control refuses the connection to address, which is the resolved
	// "ip:port" of the dial. It returns an error that wraps ErrRefused.
	Control(network, address string, c syscall.RawConn) error
}

// Guard is the DialGuard of NewDialGuard.
type Guard struct {
	allow      Allowlist
	publicOnly PublicOnly
}

// NewDialGuard returns the guard for the allowlist a. An address in the
// always-denied list is refused first, also when a CIDR entry has it. A
// public address passes. A private address, which includes loopback, passes
// only when a CIDR entry has it with the port of the dial, and never with
// publicOnly set.
//
// Defense in depth: CheckModelURL and CheckModelAddrs check the URL and the
// resolved addresses before the call. This guard stays so that the client
// alone refuses an address that a resolver answers at the moment of the
// dial (DNS rebinding), and so that a new caller cannot skip the check.
func NewDialGuard(a Allowlist, publicOnly PublicOnly) Guard {
	return Guard{allow: a, publicOnly: publicOnly}
}

// Control implements DialGuard. It fails closed: an address that does not
// parse, a zone and a network that is not TCP are refused.
func (g Guard) Control(network, address string, _ syscall.RawConn) error {
	switch network {
	case "tcp", "tcp4", "tcp6":
	default:
		return fmt.Errorf("%w: the network %q is not tcp", ErrRefused, network)
	}

	ap, err := netip.ParseAddrPort(address)
	if err != nil {
		return fmt.Errorf("%w: the dial address does not parse", ErrRefused)
	}

	addr := ap.Addr()
	if addr.Zone() != "" {
		return fmt.Errorf("%w: the address has a zone", ErrRefused)
	}

	addr = addr.Unmap()

	if alwaysDenied(addr) {
		return fmt.Errorf("%w: %s is in the always-denied list", ErrRefused, addr)
	}

	if CheckAddr(addr) == nil {
		return nil
	}

	if g.publicOnly {
		return fmt.Errorf("%w: %s is not a public address: --egress-public-only denies it", ErrRefused, addr)
	}

	if !cidrAllows(g.allow.CIDRs, addr, int(ap.Port())) {
		return fmt.Errorf("%w: %s is not in a CIDR entry for port %d", ErrRefused, addr, ap.Port())
	}

	return nil
}
