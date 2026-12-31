package changehold

import (
	"context"

	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// Opening pairs the address seen by the scan with the current live unit and
// its namespace fence. A writer must check all three again.
type Opening struct {
	Candidate Candidate
	Unit      identity.Object
	Fence     namespace.Fence
}

// Opener opens a hold only for a lost lease. It reports true only for the
// transaction that opened the hold and recorded both the audit and the notice.
type Opener interface {
	OpenExpiredHold(ctx context.Context, in Opening, auth identity.Authorizer) (bool, error)
}
