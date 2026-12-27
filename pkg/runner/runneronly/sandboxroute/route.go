// Package sandboxroute is for the runner of OpenDustpan only. It is not for
// direct integration, and it can change in any release without notice.
//
// The package holds the parts of the sandbox of a claim whose unit has proxy
// rules that do not depend on the isolation kind. Such a sandbox has no
// network but loopback. Its only way out is the Unix socket or the vsock port
// of the job proxy of the claim, which a forwarder in the sandbox offers on a
// loopback address.
//
// The package holds the address of the forwarder, the probe that the launcher
// runs before the first step, the refusal of the process isolation, and the
// read of the proxy variables of a sandbox spec. It builds with the standard
// library on every platform, with no build tag. The probe matters on Linux
// only: on a platform whose sandbox kinds do not offer a sandbox with no
// network, a unit with proxy rules fails closed with runner.ErrIsolation.
package sandboxroute

import (
	"fmt"

	"opendustpan.org/opendustpan/pkg/runner"
)

// ForwarderAddr is the address in the sandbox that the forwarder listens on,
// and that the proxy variables of the steps name. Each sandbox has its own
// loopback interface, so one fixed address serves each claim.
const ForwarderAddr = "127.0.0.1:3128"

// Refuse reports whether a unit with proxy rules may not run on the
// isolation kind iso. The process isolation has no kernel boundary and
// cannot keep a step off the network of the host, so a unit with proxy rules
// never runs on it: the error wraps runner.ErrIsolation and names the unit.
// A claim whose assignment has no proxy rules never reaches this check, so
// the other kinds run as they do without rules.
func Refuse(iso runner.Isolation, unit string) error {
	if iso != runner.IsolationProcess {
		return nil
	}

	return fmt.Errorf("%w: the unit %s has proxy rules, and the isolation %s cannot keep a step off the network; "+
		"run the unit on firecracker or gvisor isolation", runner.ErrIsolation, unit, iso)
}
