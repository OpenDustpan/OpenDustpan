package changehold

import "context"

// Candidate is the address of a hold whose original claim was no longer live
// at the read. It contains no claim token. Before opening the hold, a writer
// must check the fence, the actual hold and its lease again in the transaction
// that appends the audit entry and notification.
type Candidate struct {
	Key         Key
	NamespaceID string
	Tool        string
}

// Scanner reads candidates in primary key order, without reading any job body.
// Start with an empty key. A later page starts after the last key of the
// previous page. Each sweep starts over to see leases that expired behind it.
type Scanner interface {
	ListExpiredHolds(ctx context.Context, after Key, limit int32) ([]Candidate, error)
}
