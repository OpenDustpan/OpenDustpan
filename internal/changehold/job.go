package changehold

import (
	"context"
	"time"
)

// JobHold is the public part of an opening. It carries no operation,
// claim, actor or free text. Its zero value means no open hold.
type JobHold struct {
	// AcceptedOutcome is the signed terminal result of the original attempt.
	// Empty means that the store has no proof of one.
	AcceptedOutcome string
	OpenedAt        time.Time
	Reason          OpenCode
}

// ValidAcceptedOutcome limits stored results to the two terminal outcomes
// a signed finish can establish, or no recorded result.
func ValidAcceptedOutcome(s string) bool {
	return s == "" || s == "succeeded" || s == "failed"
}

// JobReader reads the open hold of one job of an already authorized unit.
type JobReader interface {
	JobChangeHold(ctx context.Context, unitID, jobID string) (JobHold, error)
}
