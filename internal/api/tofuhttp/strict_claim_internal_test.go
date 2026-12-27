package tofuhttp

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/workspace"
)

// TestClassifyStrictClaim proves that a write during the claim of an apply gets
// 423, with the claim, its job and its case for a strict claim.
func TestClassifyStrictClaim(t *testing.T) {
	t.Parallel()

	held := func(c workspace.StrictCase) error {
		return fmt.Errorf("write state: %w", &workspace.WholeUnitHeldError{Claim: "clm-1", Job: "job-a", Case: c})
	}

	for name, tc := range map[string]struct {
		err  error
		want string
	}{
		"strict claim": {
			held(workspace.StrictDataSource),
			"claim clm-1 of job job-a holds the workspace, case data-source: wait for the apply to finish",
		},
		"claim with no case": {held(workspace.StrictNone), "an apply holds the workspace: wait for it to finish"},
		"no claim named":     {workspace.ErrWholeUnitLocked, "an apply holds the workspace: wait for it to finish"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			status, text, ok := classifyAccess(tc.err)
			if !ok || status != http.StatusLocked || text != tc.want {
				t.Fatalf("classifyAccess = %d %q %t, want 423 %q", status, text, ok, tc.want)
			}
		})
	}
}

// TestClassifySupersededBase proves that the job of a strict claim gets 409 when
// another version became current after its base.
func TestClassifySupersededBase(t *testing.T) {
	t.Parallel()

	status, text, ok := classifyAccess(fmt.Errorf("write state: %w", workspace.ErrBaseSuperseded))
	if !ok || status != http.StatusConflict || !strings.Contains(text, "plan again in a new job") {
		t.Fatalf("classifyAccess = %d %q %t, want 409 and the step that helps", status, text, ok)
	}
}
