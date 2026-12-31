package server_test

import (
	"net/http"
	"testing"

	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/internal/errcode/errcodetest"
	"opendustpan.org/opendustpan/pkg/gate"
)

// TestMachineAndWindowRefusedOnSave covers both edits with enough people
// to satisfy the requirement even if no machine approves.
func TestMachineAndWindowRefusedOnSave(t *testing.T) {
	t.Parallel()

	const (
		window  = `{"count":1,"approvers":{"users":["alice"]},"freshAuthSeconds":300}`
		machine = `{"count":1,"approvers":{"users":["alice"],"machineIds":["prn-machine"]}}`
		both    = `{"count":1,"approvers":{"users":["alice"],"machineIds":["prn-machine"]},"freshAuthSeconds":300}`
		every   = `{"count":1,"approvers":{"users":["alice"],"machineIds":["prn-machine"]},"freshAuthSeconds":0}`
	)

	for _, tc := range []struct {
		name, path, requirement, first, edit string
	}{
		{"default adds a machine", gateDefault, "default/namespace/acme", window, both},
		{"default adds a window", gateDefault, "default/namespace/acme", machine, every},
		{"rule adds a machine", gateRulesURL + "/ops", "ops", window, both},
		{"rule adds a window", gateRulesURL + "/ops", "ops", machine, every},
		{"ownership adds a machine", "/ownership-rules/net", "owners/net", window, both},
		{"ownership adds a window", "/ownership-rules/net", "owners/net", machine, every},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			_, h := newGateHandler(t, adminGates())
			path := gateBase + "acme" + tc.path
			wantStatus(t, serveGate(t, h, gateCall{http.MethodPut, path, tc.first, ""}), http.StatusOK)
			read := gateCall{http.MethodGet, path, "", ""}
			before := serveGate(t, h, read)
			wantStatus(t, before, http.StatusOK)

			rec := serveGate(t, h, gateCall{http.MethodPut, path, tc.edit, `"1"`})
			wantStatus(t, rec, http.StatusUnprocessableEntity)
			errcodetest.CheckAnswer(t, errcodetest.ShapeCamelCase, http.StatusUnprocessableEntity,
				rec.Body.Bytes(), errcodetest.Want{Code: errcode.GateInvalid, Args: nil, RequestBody: nil})
			wantMessage(t, rec.Body.Bytes(), gate.ErrInvalid.Error()+": requirement "+tc.requirement+
				" cannot have both machineIds and freshAuthSeconds: remove the window or give the machine its own requirement")

			after := serveGate(t, h, read)
			wantStatus(t, after, http.StatusOK)
			if after.Body.String() != before.Body.String() {
				t.Fatal("refused edit changed the stored requirement")
			}
		})
	}
}
