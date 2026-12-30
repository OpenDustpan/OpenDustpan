package changehold

import (
	"context"
	"time"
)

// JobHold is the public part of an opening. It carries no operation,
// claim, actor or free text. Its zero value means no open hold.
type JobHold struct {
	OpenedAt time.Time
	Reason   OpenCode
}

// JobReader reads the open hold of one job of an already authorized unit.
type JobReader interface {
	JobChangeHold(ctx context.Context, unitID, jobID string) (JobHold, error)
}
