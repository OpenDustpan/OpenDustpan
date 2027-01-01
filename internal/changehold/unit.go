package changehold

import (
	"context"
	"time"
)

// UnitOpening is the part of an open hold that a unit reader may see.
// The job and operation IDs stay out of the unit document.
type UnitOpening struct {
	UnitID    string
	Reference string
	OpenedAt  time.Time
	Reason    OpenCode
}

// UnitReader reads the recorded openings of the units on one authorized
// page. Both SQL inventory stores implement this port.
type UnitReader interface {
	OpenUnitHolds(ctx context.Context, namespace string, ids []string) ([]UnitOpening, error)
}
