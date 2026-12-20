package principal

import (
	"context"

	"opendustpan.org/opendustpan/pkg/audit"
)

// EndNamespacePrincipalForTest calls endNamespacePrincipal directly, so a
// test reaches its check without the check of removeStoredPrincipal.
func (s *Service) EndNamespacePrincipalForTest(ctx context.Context, e audit.Entry, p Principal) error {
	return s.endNamespacePrincipal(ctx, e, p)
}
