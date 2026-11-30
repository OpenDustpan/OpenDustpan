// Package runnerproxysvc holds the building blocks of the job proxy of a
// claim on a runner: the outbound guard of the pool, the proxy rules of the
// claim with the built-in tunnel rule to the server, the line that a refused
// request writes to the job log, and the plan that tells where the proxy of a
// claim listens for each isolation kind.
//
// A claim has a job proxy only when its assignment has proxy rules. The job
// proxy is the only exit of the sandbox of the claim. A start that fails, or a
// proxy that stops, fails the claim closed: this package never offers a direct
// route as a fallback.
package runnerproxysvc

import (
	"fmt"
	"net/netip"

	"opendustpan.org/opendustpan/pkg/egress"
)

// Guard is the outbound guard of one job proxy: the rules of pkg/egress with
// the private ranges that the pool allows. Build it with NewGuard. The zero
// value is not a guard: it refuses each address, and no job proxy accepts it.
type Guard struct {
	rules egress.Rules
	set   bool
}

// NewGuard builds the outbound guard from the private ranges that the pool
// allows, for example "10.0.0.0/8". It refuses a range that is too wide. An
// empty list gives the guard that allows public addresses only.
func NewGuard(allowedRanges []string) (Guard, error) {
	ranges, err := egress.ParseAllowedRanges(allowedRanges)
	if err != nil {
		return Guard{}, fmt.Errorf("allowed ranges of the pool: %w", err)
	}

	return Guard{rules: egress.Rules{Allow: ranges, LoopbackForTests: false}, set: true}, nil
}

// CheckAddr returns an error that wraps egress.ErrRefused for an address that
// the guard does not allow. The zero Guard refuses each address.
func (g Guard) CheckAddr(a netip.Addr) error {
	if !g.set {
		return egress.ErrRefused
	}

	if err := g.rules.CheckAddr(a); err != nil {
		return fmt.Errorf("outbound guard: %w", err)
	}

	return nil
}
