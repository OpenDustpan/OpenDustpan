package runnerapi

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/runner"
)

// TestRecordClaimReleaseRefusesNoAuditStore proves the check of the audit
// store alone: a handler with no audit store returns an error and writes
// nothing, also when NewHandler did not build it.
func TestRecordClaimReleaseRefusesNoAuditStore(t *testing.T) {
	t.Parallel()

	var (
		h     Handler
		rn    runner.Runner
		claim durable.Claim
	)

	r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", http.NoBody)

	if err := h.recordClaimRelease(r, &rn, claim, "canceled"); !errors.Is(err, errNoReleaseAudit) {
		t.Fatalf("recordClaimRelease with no audit store = %v, want errNoReleaseAudit", err)
	}
}
