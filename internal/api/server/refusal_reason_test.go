package server_test

import (
	"fmt"
	"testing"

	apiserver "opendustpan.org/opendustpan/internal/api/server"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/pkg/maintenance"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
)

// TestRefusalReason checks the reason of the failure entry of each refusal of
// a break-glass delete, also when the error is wrapped once or twice.
func TestRefusalReason(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		err  error
		want string
	}{
		{namespace.ErrFenced, errcode.NamespaceFenced},
		{maintenance.ErrInMaintenance, errcode.MaintenanceInMaintenance},
		{principal.ErrNotBreakGlass, errcode.PrincipalBreakGlassNoticeRefused},
		{principal.ErrBreakGlassNeedsNotice, errcode.PrincipalBreakGlassNoticeRefused},
	} {
		for depth, err := range []error{
			tc.err,
			fmt.Errorf("delete principal: %w", tc.err),
			fmt.Errorf("serve: %w", fmt.Errorf("delete principal: %w", tc.err)),
		} {
			if got := apiserver.RefusalReasonForTest(err); got != tc.want {
				t.Errorf("reason of %v at depth %d = %q, want %q", tc.err, depth, got, tc.want)
			}
		}
	}
}
