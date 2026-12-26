package runnerapi_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// TestRegisterClaimReplaceHostile checks the claim list after each refusal.
// The addresses alone look disjoint, but the server has no plan proof.
func TestRegisterClaimReplaceHostile(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name, fields string
		status       int
		code         string
	}{
		{"no proof", `"replace":true`, http.StatusConflict, protocol.ErrorClaimClosureUnproven},
		{"duplicate", `"replace":true,"replace":false`, http.StatusBadRequest, protocol.ErrorInvalid},
		{"case alias", `"replace":true,"Replace":false`, http.StatusBadRequest, protocol.ErrorInvalid},
		{"caller graph", `"replace":true,"graph":{}`, http.StatusConflict, protocol.ErrorClaimClosureUnproven},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			w := newClaimWorld(t, allowAllAuthorizer{})
			w.registerClaim(t, "job-1", "aws_instance.a")
			before := listReplacementClaims(t, w)
			body := fmt.Sprintf(`{"base":%q,"addresses":["aws_instance.b"],"jobID":"job-2",%s}`, w.base, tc.fields)

			status, raw := w.call(t, http.MethodPost, claimPath(w.wsID), w.bearer("job-2"), json.RawMessage(body))
			if status != tc.status {
				t.Errorf("register = %d, want %d", status, tc.status)
			} else if got := decodeClaimError(t, raw).Code; got != tc.code {
				t.Errorf("code = %q, want %q", got, tc.code)
			}

			if after := listReplacementClaims(t, w); !reflect.DeepEqual(before, after) {
				t.Errorf("claims changed from %+v to %+v", before, after)
			}
		})
	}
}

func listReplacementClaims(t *testing.T, w *claimWorld) claimListDoc {
	t.Helper()

	status, raw := w.call(t, http.MethodGet, claimPath(w.wsID), "token "+adminToken, nil)
	if status != http.StatusOK {
		t.Fatalf("list = %d, want 200", status)
	}

	return decodeClaimList(t, raw)
}

// TestRegisterClaimBadBodyAudited proves that a register body that the handler
// refuses writes one denied audit entry: the authenticated principal, the
// action unit:claim-register, the server scope and the reason code, with no
// text of the body and no workspace.
func TestRegisterClaimBadBodyAudited(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name, fields, reason string
		status               int
	}{
		{"case alias", `"addresses":["aws_instance.b"],"replace":true,"Replace":false`, "invalid-body", http.StatusBadRequest},
		{"control address", `"addresses":["aws_instance.b\u0007"]`, "invalid-claim", http.StatusUnprocessableEntity},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			log := newTestAudit()
			w := newClaimWorldAudited(t, allowAllAuthorizer{}, log)
			body := fmt.Sprintf(`{"base":%q,"jobID":"job-2",%s}`, w.base, tc.fields)

			status, raw := w.call(t, http.MethodPost, claimPath(w.wsID), w.bearer("job-2"), json.RawMessage(body))
			if status != tc.status {
				t.Fatalf("register = %d %s, want %d", status, raw, tc.status)
			}

			entries := deniedEntries(t, log, string(identity.ActionUnitClaimRegister))
			if len(entries) != 1 {
				t.Fatalf("denied entries = %d, want 1", len(entries))
			}

			e := entries[0]
			if e.Subject != "ada" || !strings.HasPrefix(e.Reason, tc.reason+" ") ||
				e.Object != identity.ServerObject().String() || e.Namespace != audit.ServerScope || e.ObjectID != "" ||
				strings.Contains(e.Reason, "aws_instance") || strings.Contains(e.Reason, w.wsID) {
				t.Fatalf("entry = %+v, want ada, %s, the server object and no workspace", e, tc.reason)
			}
		})
	}
}
