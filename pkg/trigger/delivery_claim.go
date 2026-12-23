package trigger

import (
	"math"
	"time"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
)

const (
	deliveryLeaseMS      = int64(time.Minute / time.Millisecond)
	deliveryLifeMS       = int64(24 * time.Hour / time.Millisecond)
	maxDeliveryUnitBytes = 100 // Same bound as graph.Unit.
)

// DeliveryClaimRow holds the stable IDs and scheduling columns of one delivery.
// Times are Unix milliseconds from the store clock.
type DeliveryClaimRow struct {
	NamespaceID   namespace.ID
	TriggerID     ID
	VersionID     string
	SourceUnitID  string
	TargetUnitID  string
	RunAsID       string
	Outcome       string
	PublishedAtMS int64
	NextAttemptMS int64
	AttemptCount  int64
	ClaimID       string
}

// ClaimedDelivery holds the proposed row and the time of this try. It gives
// no authority to start a job. Only the store can make the claim durable.
type ClaimedDelivery struct {
	row         DeliveryClaimRow
	claimedAtMS int64
}

// Row returns a copy of the proposed row.
func (d ClaimedDelivery) Row() DeliveryClaimRow { return d.row }

// ClaimDelivery computes the conditional update for a pending
// delivery of the selected trigger. A different trigger looks absent.
// The store must check the fence, select the oldest due row in that namespace
// and apply the update atomically. It must supply a fresh ID for every try.
// ErrDeliveryExpired asks the store to end a due row without another try.
// ErrInvalid reports a damaged row or a bad claim ID. The store must end a
// damaged row in the same transaction, and must check its claim ID first, so
// that a bad ID does not end a good delivery. If it does not, the row stays the oldest
// one and stops the other deliveries of its namespace.
func (id ID) ClaimDelivery(ns namespace.ID, row DeliveryClaimRow, claimID string, nowMS int64,
) (ClaimedDelivery, error) {
	if row.NamespaceID != ns || row.TriggerID != id || row.Outcome != "pending" {
		return ClaimedDelivery{}, ErrNotFound
	}

	if !row.validIDs() || !row.validSchedule() || !ident.Valid(claimID, MaxIDBytes) || claimID == row.ClaimID {
		return ClaimedDelivery{}, ErrInvalid
	}

	if nowMS < row.NextAttemptMS {
		return ClaimedDelivery{}, ErrNotFound
	}

	if nowMS >= row.deadline() {
		return ClaimedDelivery{}, ErrDeliveryExpired
	}

	row.ClaimID = claimID
	row.AttemptCount++
	end := nowMS + deliveryLeaseMS
	row.NextAttemptMS = max(end, row.retryAt(end))

	return ClaimedDelivery{row: row, claimedAtMS: nowMS}, nil
}

// Defense in depth: the state write checks the version and source IDs, and a
// restore checks its rows. This check does not rely on either. The state write
// copies the trigger, target and run-as IDs unchecked. Keep parser
// errors private because they can include bytes from that row.
func (r DeliveryClaimRow) validIDs() bool {
	if _, err := namespace.ParseID(r.NamespaceID.String()); err != nil {
		return false
	}

	if r.RunAsID != "" {
		if _, err := identity.ParsePrincipalObject(r.RunAsID); err != nil {
			return false
		}
	}

	return r.TriggerID.Validate() == nil && validateVersion(r.VersionID) == nil &&
		ident.Valid(r.SourceUnitID, maxDeliveryUnitBytes) && ident.Valid(r.TargetUnitID, maxDeliveryUnitBytes)
}

func (r DeliveryClaimRow) validSchedule() bool {
	// Leave room for a lease that crosses the deadline. Defense in depth: the
	// two bounds of NextAttemptMS refuse a publication time that overflows too.
	// The limit of PublishedAtMS does not rely on them.
	return r.PublishedAtMS > 0 && r.PublishedAtMS <= math.MaxInt64-deliveryLifeMS-deliveryLeaseMS &&
		r.NextAttemptMS >= r.PublishedAtMS && r.NextAttemptMS < r.deadline()+deliveryLeaseMS &&
		r.AttemptCount >= 0 && r.AttemptCount < math.MaxInt64 &&
		(r.ClaimID == "" || (r.AttemptCount > 0 && ident.Valid(r.ClaimID, MaxIDBytes)))
}

func (r DeliveryClaimRow) deadline() int64 { return r.PublishedAtMS + deliveryLifeMS }

// Check compares the claim with the current row in the write transaction.
// The store must also check the current fence and authority in that transaction.
// A live claim at the deadline can only record expiry.
func (d ClaimedDelivery) Check(ns namespace.ID, current DeliveryClaimRow, nowMS int64) error {
	if d.row.ClaimID == "" || ns != d.row.NamespaceID || current != d.row ||
		nowMS < d.claimedAtMS || nowMS >= d.claimedAtMS+deliveryLeaseMS {
		return ErrDeliveryLost
	}

	if nowMS >= d.row.deadline() {
		return ErrDeliveryExpired
	}

	return nil
}

// RetryAtMS returns the next due time after a failed try. The store must
// clear the claim ID when it saves the wait so this try cannot finish twice.
func (d ClaimedDelivery) RetryAtMS(ns namespace.ID, current DeliveryClaimRow, nowMS int64) (int64, error) {
	if err := d.Check(ns, current, nowMS); err != nil {
		return 0, err
	}

	return d.row.retryAt(nowMS), nil
}

func (r DeliveryClaimRow) retryAt(from int64) int64 {
	const (
		secondWait = 5 * time.Minute
		thirdWait  = 15 * time.Minute
	)
	waits := [...]time.Duration{time.Minute, secondWait, thirdWait, time.Hour}
	wait := waits[min(r.AttemptCount, int64(len(waits)))-1].Milliseconds()

	return min(from, r.deadline()-wait) + wait
}
