package dustpan_test

import (
	"net/http"
	"strings"
	"testing"
)

// TestTfeAgentTokenWired proves that the server gives the TFE adapter the
// runner pool store: a server built with the default store answers the agent
// token create for an unknown pool ID with the not-found of a runner pool.
// Without the lookup the route answers 500.
func TestTfeAgentTokenWired(t *testing.T) {
	t.Parallel()

	f := newBuiltinSQLiteFixture(t)

	status, _, body := f.doRaw(t, http.MethodPost,
		"/api/v2/agent-pools/rp-unknown0123456789ab/authentication-tokens", "Bearer "+adminToken)

	if status != http.StatusNotFound || !strings.Contains(body, `"runner.not-found"`) {
		t.Fatalf("agent token create of an unknown pool: status %d, body %s, want 404 runner.not-found",
			status, body)
	}
}
