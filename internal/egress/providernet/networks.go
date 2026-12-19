package providernet

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"strings"

	"opendustpan.org/opendustpan/pkg/egress"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// Bounds of the provider networks.
const (
	// MaxEntries is the most entries of the provider networks.
	MaxEntries = 64
	// MaxEntryNamespaces is the most namespaces of one entry.
	MaxEntryNamespaces = 32
	// maxHostBytes is the longest host name.
	maxHostBytes = 253
	// maxLabelBytes is the longest label of a host name.
	maxLabelBytes = 63
)

// allNamespaces is the namespaces part of an entry for each namespace.
const allNamespaces = "*"

// ErrNetwork is the error for a value of the provider networks that
// CheckNetworks does not accept. The message names the entry by its
// position, and never echoes a part that is not valid.
var ErrNetwork = errors.New("the provider network entry is not valid")

// providerNetworks holds the private destinations that a profile provider
// can reach, each for some namespaces. The zero value opens no private
// destination.
type providerNetworks struct {
	entries []providerNetwork
}

// providerNetwork is one entry: a CIDR range, or a host and a port, with the
// namespaces that can use it.
type providerNetwork struct {
	prefix     netip.Prefix
	host       string
	namespaces []namespace.ID
	port       uint16
	all        bool
}

// CheckNetworks checks the value of the installation setting of the
// provider networks: the private destinations that a profile provider can
// reach, each for some namespaces. The value holds entries joined with ";".
// Each entry is "<destination>=<namespaces>". The destination is a CIDR range,
// for example 10.20.0.0/16, or a host and a port, for example
// vault.internal:8200 or [fd00::5]:8200. The namespaces are namespace IDs
// joined with ",", or "*" for each namespace. An empty value has no entry.
//
// It refuses, with ErrNetwork: an empty entry, more than
// MaxEntries entries, a range that egress.CheckAllowedRange refuses, a range
// with host bits, a host name with upper-case letters or that is localhost or
// a number, an IP address that is not private or that no range opens, a port
// outside 1 to 65535, a namespace ID that is not valid, a namespace that
// repeats, more than MaxEntryNamespaces namespaces, and "*" with
// other namespaces.
func CheckNetworks(value string) error {
	_, err := parseProviderNetworks(value)

	return err
}

func parseProviderNetworks(value string) (providerNetworks, error) {
	none := providerNetworks{entries: nil}

	if strings.TrimSpace(value) == "" {
		return none, nil
	}

	parts := strings.Split(value, ";")
	if len(parts) > MaxEntries {
		return none, fmt.Errorf("%w: the value has more than %d entries", ErrNetwork, MaxEntries)
	}

	out := make([]providerNetwork, 0, len(parts))

	for i, part := range parts {
		e, err := parseProviderNetwork(strings.TrimSpace(part))
		if err != nil {
			return none, fmt.Errorf("%w: entry %d: %w", ErrNetwork, i+1, err)
		}

		out = append(out, e)
	}

	return providerNetworks{entries: out}, nil
}

// entryError is the reason of an entry that does not parse. It holds no part
// of the entry.
type entryError string

func (e entryError) Error() string { return string(e) }

func parseProviderNetwork(text string) (providerNetwork, error) {
	dest, list, ok := strings.Cut(text, "=")
	if !ok || dest == "" || list == "" {
		return providerNetwork{}, entryError("an entry is <CIDR range or host:port>=<namespace IDs or *>")
	}

	e, err := parseDestination(dest)
	if err != nil {
		return providerNetwork{}, err
	}

	if list == allNamespaces {
		e.all = true

		return e, nil
	}

	names := strings.Split(list, ",")
	if len(names) > MaxEntryNamespaces {
		return providerNetwork{}, entryError(fmt.Sprintf("an entry has at most %d namespaces",
			MaxEntryNamespaces))
	}

	for _, name := range names {
		id, err := namespace.ParseID(name)
		if err != nil || slices.Contains(e.namespaces, id) {
			return providerNetwork{}, entryError("a namespace is not a namespace ID such as ns-0123, " +
				"or it repeats, or * is not alone")
		}

		e.namespaces = append(e.namespaces, id)
	}

	return e, nil
}

func parseDestination(dest string) (providerNetwork, error) {
	var e providerNetwork

	if strings.Contains(dest, "/") {
		p, err := netip.ParsePrefix(dest)
		if err != nil || p.Addr().Zone() != "" || p.Masked() != p || p.Addr().Is4In6() {
			return e, entryError("the range is not a CIDR range with no host bits, such as 10.20.0.0/16")
		}

		if err := egress.CheckAllowedRange(p); err != nil {
			return e, entryError("the range is too wide, or starts in a loopback, link-local or metadata address")
		}

		e.prefix = p

		return e, nil
	}

	host, portText, err := net.SplitHostPort(dest)
	if err != nil {
		return e, entryError("the destination is not a CIDR range or a host:port")
	}

	port, err := strconv.ParseUint(portText, 10, 16)
	if err != nil || port == 0 || portText != strconv.FormatUint(port, 10) {
		return e, entryError("the port is not a number from 1 to 65535")
	}

	if err := checkProviderHost(host); err != nil {
		return e, err
	}

	e.host, e.port = host, uint16(port)

	return e, nil
}

// checkProviderHost accepts a lower-case DNS name that is not localhost and
// not a number, or a private IP address that a range could open.
func checkProviderHost(host string) error {
	if a, err := netip.ParseAddr(host); err == nil {
		return checkProviderAddr(a)
	}

	if host == "" || len(host) > maxHostBytes {
		return entryError("the host is not a host name")
	}

	for l := range strings.SplitSeq(host, ".") {
		if !validLabel(l) {
			return entryError("the host is not a lower-case host name")
		}
	}

	// The rules of each outbound URL refuse localhost and a host that is a
	// number, which some resolvers read as an IPv4 address.
	if err := egress.CheckURL("https://"+host+"/", egress.HTTPSOnly); err != nil {
		return entryError("the host is localhost or a number, not a name")
	}

	return nil
}

// checkProviderAddr accepts a private IP address that a range could open.
func checkProviderAddr(a netip.Addr) error {
	if a.Zone() != "" || a.Is4In6() || !a.IsPrivate() || neverOpened(a) {
		return entryError("the address is not a private address: loopback and link-local addresses stay refused")
	}

	return nil
}

// validLabel reports whether l is a label of lower-case letters, digits
// and hyphens, at most maxLabelBytes long, with no hyphen at an end.
func validLabel(l string) bool {
	if l == "" || len(l) > maxLabelBytes || l[0] == '-' || l[len(l)-1] == '-' {
		return false
	}

	for i := range len(l) {
		c := l[i]
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '-' {
			return false
		}
	}

	return true
}

// neverOpened reports whether no entry may open the address a: loopback,
// link-local, unspecified, multicast or a cloud metadata address. The egress
// rules refuse a range of the one address a for these classes.
func neverOpened(a netip.Addr) bool {
	return egress.CheckAllowedRange(netip.PrefixFrom(a, a.BitLen())) != nil
}

// grants reports whether the entry is for the namespace ns.
func (e *providerNetwork) grants(ns namespace.ID) bool {
	return e.all || slices.Contains(e.namespaces, ns)
}

// opens reports whether the entry opens the address a on port for a URL
// whose host is host.
func (e *providerNetwork) opens(host string, a netip.Addr, port uint16) bool {
	if e.prefix.IsValid() {
		return e.prefix.Contains(a)
	}

	if e.port != port {
		return false
	}

	if ip, err := netip.ParseAddr(e.host); err == nil {
		return ip == a
	}

	return e.host == host
}

// CheckDial checks the resolved address of one connection of a
// profile provider call for the namespace ns when the connection opens.
// networks is the value of the provider networks, host is the host of the URL
// of the call, network is the network of the dial and address is the
// resolved "ip:port".
//
// A public address passes. A private address (RFC 1918 or unique local)
// passes only when an entry for ns opens it: a range that holds it, or a
// host:port entry with the host of the URL and the port of the dial (for a
// host that is an IP address, the address and the port). It refuses, with
// egress.ErrRefused, every other address: loopback, link-local, multicast,
// unspecified, a cloud metadata address and the other reserved ranges, also
// inside a range. It fails closed: a value of networks that does not parse,
// a namespace ID that is not valid, an address that does not parse, a zone
// and a network that is not TCP are refused.
func CheckDial(networks string, ns namespace.ID, host, network, address string) error {
	n, err := parseProviderNetworks(networks)
	if err != nil {
		return fmt.Errorf("%w: the provider networks do not parse", egress.ErrRefused)
	}

	ap, err := providerDialAddr(ns, network, address)
	if err != nil {
		return err
	}

	a := ap.Addr().Unmap()

	// Defense in depth: CheckAddr below refuses these classes too, and no
	// entry can name them. This check stays so that a change to either one
	// cannot open them.
	if neverOpened(a) {
		return fmt.Errorf("%w: %s is a loopback, link-local or metadata address", egress.ErrRefused, a)
	}

	if egress.CheckAddr(a) == nil {
		return nil
	}

	if !a.IsPrivate() {
		return fmt.Errorf("%w: %s is in a reserved range that no entry opens", egress.ErrRefused, a)
	}

	host = strings.TrimSuffix(strings.ToLower(host), ".")

	for i := range n.entries {
		if e := &n.entries[i]; e.grants(ns) && e.opens(host, a, ap.Port()) {
			return nil
		}
	}

	return fmt.Errorf(
		"%w: %s is a private address that no provider network opens for the namespace",
		egress.ErrRefused,
		a,
	)
}

// providerDialAddr checks the namespace, the network and the address of a
// dial, and returns the address.
func providerDialAddr(ns namespace.ID, network, address string) (netip.AddrPort, error) {
	switch network {
	case "tcp", "tcp4", "tcp6":
	default:
		return netip.AddrPort{}, fmt.Errorf("%w: the network %q is not tcp", egress.ErrRefused, network)
	}

	if _, err := namespace.ParseID(string(ns)); err != nil {
		return netip.AddrPort{}, fmt.Errorf("%w: the call has no valid namespace", egress.ErrRefused)
	}

	ap, err := netip.ParseAddrPort(address)
	if err != nil || ap.Addr().Zone() != "" {
		return netip.AddrPort{}, fmt.Errorf("%w: the dial address does not parse or has a zone", egress.ErrRefused)
	}

	return ap, nil
}

// Widen reports whether the change of the provider networks
// from old to next opens a destination for a namespace that old does not
// open: an entry, or a namespace of an entry, that no entry of old covers. A
// range covers a smaller range inside it and a host:port entry whose host is
// an address inside it. A host:port entry covers the same host and port only.
// It fails closed: a value that does not parse counts as a wider list.
func Widen(old, next string) bool {
	o, err := parseProviderNetworks(old)
	if err != nil {
		return true
	}

	n, err := parseProviderNetworks(next)
	if err != nil {
		return true
	}

	for i := range n.entries {
		e := &n.entries[i]

		if e.all {
			if !o.covers(e, func(c *providerNetwork) bool { return c.all }) {
				return true
			}

			continue
		}

		for _, ns := range e.namespaces {
			if !o.covers(e, func(c *providerNetwork) bool { return c.grants(ns) }) {
				return true
			}
		}
	}

	return false
}

func (n providerNetworks) covers(e *providerNetwork, grants func(c *providerNetwork) bool) bool {
	return slices.ContainsFunc(n.entries, func(c providerNetwork) bool {
		return grants(&c) && destinationCovers(&c, e)
	})
}

func destinationCovers(o, e *providerNetwork) bool {
	if !o.prefix.IsValid() {
		return !e.prefix.IsValid() && o.host == e.host && o.port == e.port
	}

	if e.prefix.IsValid() {
		return o.prefix.Bits() <= e.prefix.Bits() && o.prefix.Contains(e.prefix.Addr())
	}

	ip, err := netip.ParseAddr(e.host)

	return err == nil && o.prefix.Contains(ip)
}
