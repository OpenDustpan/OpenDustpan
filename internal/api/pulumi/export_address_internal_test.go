package pulumi

import "opendustpan.org/opendustpan/internal/api/route"

// SetAddressGateForTest makes h check the client address with gate. Call it
// before h serves a request.
func SetAddressGateForTest(h *Handler, gate route.AddressChecker) { h.addressGate = gate }
