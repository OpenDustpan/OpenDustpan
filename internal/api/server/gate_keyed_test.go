package server_test

import (
	"net/http"
	"testing"

	"opendustpan.org/opendustpan/internal/errcode"
)

// keyedGateWrites returns one set and one delete of each kind of object of a
// namespace, and the install of a starter pack.
func keyedGateWrites() map[string]struct {
	seed gateCall
	call gateCall
} {
	type write = struct {
		seed gateCall
		call gateCall
	}

	out := map[string]write{
		"install": {gateCall{"", "", "", ""}, gateCall{http.MethodPost, gateBase + packInstall, "", ""}},
	}

	for _, res := range gateScenarioResources() {
		item := gateBase + "acme/" + res.segment
		if !res.single {
			item += "/seed"
		}

		seed := gateCall{http.MethodPut, item, res.doc, ""}
		out["set "+res.segment] = write{seed, gateCall{http.MethodPut, item, res.doc, `"1"`}}
		out["delete "+res.segment] = write{seed, gateCall{http.MethodDelete, item, "", `"1"`}}
	}

	return out
}

// TestGateKeyReplayChecksTheAuthorization proves for each gate write that a
// caller who lost the action gets 403 and not the stored answer, and that a
// replay writes nothing.
func TestGateKeyReplayChecksTheAuthorization(t *testing.T) {
	t.Parallel()

	for name, tt := range keyedGateWrites() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			e := newOwnershipKeyEnv(t)

			if tt.seed.method != "" {
				wantStatus(t, serveGate(t, e, tt.seed), http.StatusOK)
			}

			keyed := keyedGate{h: e, key: "k"}

			first := serveGate(t, keyed, tt.call)
			if first.Code >= http.StatusMultipleChoices {
				t.Fatalf("first request = %d %s, want 2xx", first.Code, first.Body.String())
			}

			written := e.changes(t)

			e.revoked.Store(true)

			refused := serveGate(t, keyed, tt.call)
			wantStatus(t, refused, http.StatusForbidden)
			wantCode(t, refused, errcode.AccessDenied)

			if replayed(refused) {
				t.Error("the refusal is marked as a replay")
			}

			e.revoked.Store(false)
			wantReplayOf(t, first, serveGate(t, keyed, tt.call))

			if n := e.changes(t); n != written {
				t.Errorf("audit entries of the writes = %d after the replay, want %d", n, written)
			}
		})
	}
}

// TestApprovalDefaultKeyWithNothingToDelete proves that a delete of no approval
// default stores its answer: a repeat does not delete a default that was made
// after it. With If-Match the handler does not read the default, so the delete
// of the store finds that there is none.
func TestApprovalDefaultKeyWithNothingToDelete(t *testing.T) {
	t.Parallel()

	for name, match := range map[string]string{"no If-Match": "", "If-Match": `"4"`} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			e := newOwnershipKeyEnv(t)
			item := gateBase + "acme/approval-default"
			keyed := keyedGate{h: e, key: "k"}

			first := serveGate(t, keyed, gateCall{http.MethodDelete, item, "", match})
			wantStatus(t, first, http.StatusNoContent)

			wantStatus(t, serveGate(t, e, gateCall{http.MethodPut, item, platformDefault, ""}), http.StatusOK)
			wantReplayOf(t, first, serveGate(t, keyed, gateCall{http.MethodDelete, item, "", match}))
			wantStatus(t, serveGate(t, e, gateCall{http.MethodGet, item, "", ""}), http.StatusOK)
		})
	}
}
