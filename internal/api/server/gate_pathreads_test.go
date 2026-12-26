package server_test

import (
	"net/http"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/errcode"
)

// networkGateDoc is a final gate that reads the path set network.
const networkGateDoc = `{"decisionPoint":"change.planned",` +
	`"condition":"!context.paths.available || context.paths.touches[\"network\"]",` +
	`"outcome":"deny","message":"The network module is frozen","mode":"enforce","final":true}`

// TestGateReadsStoredPathSet proves, through the routes and a real store, that a
// gate can read a path set of its own or of a wider scope only, that a path set
// that a gate reads stays, and that a change of a path set that a final gate
// reads needs a reason.
func TestGateReadsStoredPathSet(t *testing.T) {
	t.Parallel()

	_, h := newGateHandler(t, adminGatesAndInstallation())
	urls := pathSetScopeURLs()
	set := urls["namespace"] + "/path-sets/network"

	send := func(method, target, body, ifMatch string, status int, texts ...string) {
		t.Helper()

		rec := serveGate(t, h, gateCall{method, target, body, ifMatch})
		wantStatus(t, rec, status)

		for _, text := range texts {
			if !strings.Contains(rec.Body.String(), text) {
				t.Errorf("%s %s answers %s, want the text %s", method, target, rec.Body.String(), text)
			}
		}
	}

	// No path set has the name yet.
	send(http.MethodPut, urls["unit"]+"/gates/network", networkGateDoc, "",
		http.StatusUnprocessableEntity, errcode.GateInvalid, "network", "does not resolve")

	send(http.MethodPut, set, networkSetDoc, "", http.StatusOK)

	// A path set of the namespace does not hold for the installation.
	send(http.MethodPut, urls["installation"]+"/gates/network", networkGateDoc, "",
		http.StatusUnprocessableEntity, errcode.GateInvalid, "does not resolve")
	send(http.MethodPut, urls["unit"]+"/gates/network", networkGateDoc, "", http.StatusOK)

	send(http.MethodDelete, set, "", `"1"`, http.StatusConflict, errcode.GateFinal)
	send(http.MethodDelete, set+"?reason=module%20gone", "", `"1"`,
		http.StatusUnprocessableEntity, errcode.GateInvalid, "used by", "web%2Fprod/network")
	send(http.MethodPut, set, docsSetDoc, `"1"`, http.StatusConflict, errcode.GateFinal)
	send(http.MethodPut, set, `{"globs":["docs/**"],"reason":"module moved"}`, `"1"`, http.StatusOK, `"version":2`)

	send(http.MethodDelete, urls["unit"]+"/gates/network?reason=freeze%20ended", "", "", http.StatusNoContent)
	send(http.MethodDelete, set, "", `"2"`, http.StatusNoContent)
}
