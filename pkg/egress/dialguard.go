package egress

import (
	"fmt"
	"net/netip"
)

// CheckDialAddr checks the resolved address of one connection of a model
// client when the connection opens. network is the network of the dial and
// address is the resolved "ip:port". It refuses an address in the
// always-denied list first, also when a CIDR entry has it. A public address
// passes. A private address, which includes loopback, passes only when a CIDR
// entry has it with the port of the dial, and never with publicOnly set. It
// fails closed: an address that does not parse, a zone and a network that is
// not TCP are refused. The error wraps ErrRefused.
//
// Defense in depth: CheckModelURL and CheckModelAddrs check the URL and the
// resolved addresses before the call. This check stays so that the client
// alone refuses an address that a resolver answers at the moment of the dial
// (DNS rebinding), and so that a new caller cannot skip the check.
func CheckDialAddr(a Allowlist, publicOnly PublicOnly, network, address string) error {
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

	if publicOnly {
		return fmt.Errorf("%w: %s is not a public address: --egress-public-only denies it", ErrRefused, addr)
	}

	if !cidrAllows(a.CIDRs, addr, int(ap.Port())) {
		return fmt.Errorf("%w: %s is not in a CIDR entry for port %d", ErrRefused, addr, ap.Port())
	}

	return nil
}
