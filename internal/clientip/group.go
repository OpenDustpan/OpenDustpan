package clientip

import "net/netip"

// The lengths of the prefixes that Client and Network keep.
const (
	ipv6ClientBits  = 64
	ipv4NetworkBits = 24
	ipv6NetworkBits = 48
)

// Client returns the text of the client that addr stands for: an IPv4 address
// in full, and an IPv6 address as its /64 prefix, because one client can use
// each address of a /64. It returns "" for an address that is not valid.
func Client(addr netip.Addr) string {
	// Defense in depth: Of already reads an IPv4-mapped address as its IPv4
	// address. This line stays so that an address from another source cannot
	// reach the prefix step in mapped form: every mapped IPv4 client would then
	// share the one key ::/64. It does not rely on Of.
	addr = addr.Unmap()
	if addr.Is4() {
		return addr.String()
	}

	return prefixText(addr, ipv6ClientBits)
}

// Network returns the network of addr: an IPv4 /24 or an IPv6 /48. It returns
// "" for an address that is not valid.
func Network(addr netip.Addr) string {
	// Defense in depth: see Client; a mapped address must not give the network
	// ::/48. This does not rely on Of or on Client.
	addr = addr.Unmap()
	if addr.Is4() {
		return prefixText(addr, ipv4NetworkBits)
	}

	return prefixText(addr, ipv6NetworkBits)
}

// prefixText returns the prefix of addr with the length bits, or "" when addr
// is not valid.
func prefixText(addr netip.Addr, bits int) string {
	prefix, err := addr.Prefix(bits)
	if err != nil || !prefix.IsValid() {
		return ""
	}

	return prefix.String()
}
