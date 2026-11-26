package runnerapi

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/runner/protocol"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// TestApplyClaimRefusalMapping proves that the refusals of the apply claim
// guard answer 409: the blocker and the address for a refused claim, and the
// claim-required code for a claim that ended or never existed.
func TestApplyClaimRefusalMapping(t *testing.T) {
	t.Parallel()

	var refused workspace.Claim

	overlap := workspace.OverlapError{Blocker: "clm-a", Address: "aws_instance.a", Refused: refused}

	status, body, ok := claimRefused(&overlap)
	if !ok || status != http.StatusConflict || body.Code != protocol.ErrorClaimOverlap {
		t.Fatalf("overlap mapping = %d %+v %t, want 409 %s", status, body, ok, protocol.ErrorClaimOverlap)
	}

	if !strings.Contains(body.Message, "clm-a") || !strings.Contains(body.Message, "aws_instance.a") {
		t.Errorf("message %q names no blocker or address", body.Message)
	}

	status, body, ok = claimRefused(fmt.Errorf("%w: job job-1", workspace.ErrClaimRequired))
	if !ok || status != http.StatusConflict || body.Code != protocol.ErrorClaimRequired {
		t.Fatalf("required mapping = %d %+v %t, want 409 %s", status, body, ok, protocol.ErrorClaimRequired)
	}
}
