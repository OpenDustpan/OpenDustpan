// Package jobexpiry finds the stored plans and the versions of job logs whose
// retention period ended, so that a sweep can redact them.
package jobexpiry

import (
	"context"
	"time"

	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/secret"
)

// MaxLimit is the most items of one page of Store.ListExpired.
const MaxLimit = 1000

// Item is one plan or log version whose retention period ended. It is also the
// place after which the next page of a list starts.
type Item struct {
	// ID is the ID of the plan or the log version.
	ID string
	// ExpiresMs is the end of the retention period in Unix milliseconds.
	ExpiresMs int64
}

// Query selects the items of Store.ListExpired.
type Query struct {
	Now       time.Time
	Namespace namespace.Name
	// Kind is secret.ItemKindPlan or secret.ItemKindJobLog.
	Kind secret.ItemKind
	// After is the last item of the page before. The zero value starts at the
	// first item.
	After Item
	// Limit is the most items of the page, from 1 to MaxLimit.
	Limit int
}

// Store finds the plans and the log versions whose retention period ended. The
// job store of each SQL adapter implements it. Its conformance suite is
// jobexpirytest.Run.
type Store interface {
	// ListExpired returns the items of q.Kind in q.Namespace whose period ended
	// at q.Now or before, ordered by the end of the period and then by the ID.
	// It leaves out a reserve and a redacted item, because they hold no content,
	// and a plan of a job that has not ended. The list grants nothing: the
	// redaction checks the item again in its own transaction. It returns
	// job.ErrInvalid for another kind, a zero time or a limit out of range.
	ListExpired(ctx context.Context, q Query) ([]Item, error)
}
