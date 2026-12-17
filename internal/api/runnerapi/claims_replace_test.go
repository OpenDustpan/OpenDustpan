package runnerapi_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"testing"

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
		{"caller graph", `"replace":true,"graph":{}`, http.StatusBadRequest, protocol.ErrorInvalid},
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
