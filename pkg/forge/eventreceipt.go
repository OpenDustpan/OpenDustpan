package forge

import (
	"context"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/durable"
)

// EventReceipt is a verified delivery of a forge event. It makes the next
// delivery of the same event a duplicate. Start is the operation that acts on
// the event.
type EventReceipt struct {
	ReceivedAt time.Time
	// Audit is written in the same transaction as the receipt when it is not
	// nil.
	Audit *audit.Entry
	// Start is the durable operation that acts on the event. The store starts
	// it in the same transaction as the receipt when it is not nil, so no
	// stop of the server loses the effect of a stored event.
	Start          *durable.StartRequest
	Kind           Kind
	DeliveryID     string
	BodyDigest     string // hex SHA-256 of the body
	InstallationID string // empty for a ping
	EventKind      EventKind
	Repo           string
	ReviewID       string
}

// ReceiptStore keeps the event receipts of the last 24 hours.
type ReceiptStore interface {
	// RecordEventReceipt deletes the receipts older than 24 hours, then
	// stores r, in one transaction. It returns false, with no write, when
	// r.DeliveryID or r.BodyDigest is already stored for r.Kind. It returns
	// ErrInvalid for a receipt that fails its checks and ErrReceiptsFull at
	// the bound.
	//
	// It starts r.Start in the transaction of the receipt: a receipt that is
	// not stored starts nothing. It returns ErrEventHandled when the start key
	// names an operation already, in any state, and durable.ErrKeyConflict when
	// that operation has another kind. Each error stores no receipt.
	RecordEventReceipt(ctx context.Context, r EventReceipt) (bool, error)
}
