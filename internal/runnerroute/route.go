// Package runnerroute holds the network route of the sandbox of a claim
// whose unit has proxy rules: one route to the job proxy of the claim, and a
// drop of each other packet of the sandbox, DNS included. A sandbox adapter
// of the runner.Sandbox port applies it in the network namespace of the
// sandbox, with CAP_NET_ADMIN there and no other right.
//
// The package holds the value that only its constructor makes, the probe
// that the launcher runs before the first step, the refusal of the process
// isolation, and the read of the proxy variables of a sandbox spec. It
// builds with the standard library on every platform, with no build tag. The
// route and the probe matter on Linux only: on a platform whose sandbox
// kinds do not offer the route, a unit with proxy rules fails closed with
// runner.ErrIsolation.
package runnerroute

import (
	"errors"
	"fmt"
	"net/netip"

	"opendustpan.org/opendustpan/pkg/runner"
)

// ErrNoProxyAddress is the error for a route whose constructor got no address
// of the job proxy. A route to nowhere would leave the sandbox without an
// exit and without a drop that names a target, so the constructor refuses it.
var ErrNoProxyAddress = errors.New("the route has no address of the job proxy")

// Route is the one route of the network namespace of the sandbox of a claim:
// one route to the job proxy of the claim, and a drop of each other packet
// of the sandbox, DNS included. The drop is part of the value: a caller
// cannot make a route without it, because the only constructor builds it
// that way. A sandbox adapter applies the route in the namespace that
// Namespace names, and removes it with the sandbox.
type Route struct {
	proxy netip.AddrPort
	ns    string
	drop  bool
}

// New returns the route of the sandbox namespace ns to the job proxy at
// proxy. It returns an error that wraps ErrNoProxyAddress when ns is empty,
// or when proxy is missing or unspecified.
func New(ns string, proxy netip.AddrPort) (Route, error) {
	switch {
	case ns == "":
		return Route{}, fmt.Errorf("%w: the route names no network namespace", ErrNoProxyAddress)
	case !proxy.IsValid():
		return Route{}, fmt.Errorf("%w: the route names no address of the job proxy", ErrNoProxyAddress)
	case proxy.Addr().IsUnspecified():
		return Route{}, fmt.Errorf("%w: the address of the job proxy is unspecified", ErrNoProxyAddress)
	}

	return Route{proxy: proxy, ns: ns, drop: true}, nil
}

// Proxy returns the address of the job proxy of the claim.
func (r Route) Proxy() netip.AddrPort { return r.proxy }

// Namespace returns the name of the network namespace of the sandbox.
func (r Route) Namespace() string { return r.ns }

// DropOther reports whether each packet of the sandbox that does not go to
// the job proxy drops, DNS packets included. It is true for every Route: the
// only constructor sets it, and the type has no way to unset it.
func (r Route) DropOther() bool { return r.drop }

// Capability is the only right that the route step needs, in the network
// namespace of the sandbox. The route step needs no other right, and the
// job proxy runs as a user of its own with no capability.
const Capability = "CAP_NET_ADMIN"

// Refuse reports whether a unit with proxy rules may not run on the
// isolation kind iso. The process isolation has no kernel boundary and
// cannot keep the drop of the other packets, so a unit with proxy rules
// never runs on it: the error wraps runner.ErrIsolation and names the unit.
// A claim whose assignment has no proxy rules never reaches this check, so
// the other kinds run as they do without rules.
func Refuse(iso runner.Isolation, unit string) error {
	if iso != runner.IsolationProcess {
		return nil
	}

	return fmt.Errorf("%w: the unit %s has proxy rules, and the isolation %s cannot keep the drop of the "+
		"other packets; run the unit on firecracker or gvisor isolation", runner.ErrIsolation, unit, iso)
}
