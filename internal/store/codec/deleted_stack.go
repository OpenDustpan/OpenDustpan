package codec

import (
	"strings"

	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/stack"
)

// TerminalStackHistory requires a decoded writer with a real end and either
// no job attribution or a complete historic job claim. The transaction also
// rules out running operations, pending journal data and post-deletion writes.
func TerminalStackHistory(u *stack.Update) bool {
	if _, err := stack.ParseUpdateID(u.ID.String()); err != nil {
		return false
	}
	if !u.Status.Terminal() || u.EndedAt.IsZero() || !u.Lease.ExpiresAt.IsZero() || u.Revision <= 0 {
		return false
	}
	claim := u.JobClaim
	if u.JobID == "" {
		var empty stack.JobClaim
		return claim == empty
	}
	return job.ValidID(job.ID(u.JobID)) && strings.TrimSpace(claim.Operation) != "" && claim.Token > 0 &&
		claim.Fence > 0
}
