package changehold

import (
	"context"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// Release pairs the jobs and reason with the authenticated person and the
// resolved, visible unit. By carries only the request channel, origin, source
// IP, user agent and request ID. It is not the audit entry of a success.
type Release struct {
	Unit      identity.Object
	Fence     namespace.Fence
	Request   ReleaseRequest
	Principal identity.Principal
	By        audit.Entry
}

// Releaser commits a release only after checking the namespace fence, unit,
// exact open holds, live jobs and competing writers in the transaction.
// The release, state fence or stack invalidation and success audit entry
// commit together. The service records refusals after rollback.
type Releaser interface {
	// ReleaseChangeHolds returns ErrNone, ErrChanged, ErrJobRuns or ErrInUse
	// when the unit no longer permits the requested release. A failed
	// commit with an unknown outcome must not report a refusal.
	ReleaseChangeHolds(ctx context.Context, in *Release) error
}
