package access

import (
	"context"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// GrantExpirer ends grants whose expiry has passed.
//
// ExpireGrants ends at most limit expired grants in the namespace of fence.
// It checks the fence in the same transaction. It returns the IDs of the
// grants it ended. It returns namespace.ErrFenced when the fence is stale.
// It returns audit.ErrInvalidEntry when the audit entry is not valid for the
// namespace.
type GrantExpirer interface {
	ExpireGrants(ctx context.Context, fence namespace.Fence, now time.Time, limit int, e audit.Entry) ([]string, error)
}
