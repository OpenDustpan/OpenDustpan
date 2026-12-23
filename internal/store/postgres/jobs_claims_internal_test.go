package postgres

import (
	"errors"
	"testing"

	"opendustpan.org/opendustpan/internal/store/jobstore"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/workspace"
	"opendustpan.org/opendustpan/pkg/workspace/workspacetest"
)

// TestWithUnitClaimsChecksTheWorkspace proves that the claims of a job open only for
// a workspace that exists in the namespace of the fence, also when no caller
// checked the unit.
func TestWithUnitClaimsChecksTheWorkspace(t *testing.T) {
	t.Parallel()

	s := openKeepLockStore(t, testPostgresURL(t))
	fence, ws := workspacetest.SeedClaimWorkspace(t, s)

	for _, tt := range []struct {
		name string
		ns   namespace.Name
		unit string
		want error
	}{
		{"the workspace", fence.Namespace, ws.String(), nil},
		{"no such workspace", fence.Namespace, "ws-none", workspace.ErrNotFound},
		{"a workspace of another namespace", "other", ws.String(), workspace.ErrNotFound},
	} {
		called := false

		err := jobRunner{s: s}.Write(t.Context(), fence, func(tx jobstore.Tx) error {
			of := namespace.Fence{Namespace: tt.ns, FailoverVersion: fence.FailoverVersion}

			return tx.WithUnitClaims(t.Context(), of, tt.unit, func(workspace.ClaimTx) error {
				called = true

				return nil
			})
		})
		if !errors.Is(err, tt.want) || called != (tt.want == nil) {
			t.Errorf("%s: WithUnitClaims = %v, called %v; want %v", tt.name, err, called, tt.want)
		}
	}
}
