package run

import (
	"opendustpan.org/opendustpan/pkg/launcher"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// sharedDeniedReason returns the reason of the step end that counts a refusal
// of the check c of a shared-volume read: "shared-" and the check.
func sharedDeniedReason(c launcher.SharedCheck) protocol.HelperDeniedReason {
	return protocol.HelperDeniedReason("shared-" + string(c))
}
