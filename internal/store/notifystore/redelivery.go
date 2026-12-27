package notifystore

import "opendustpan.org/opendustpan/pkg/notify"

// Redelivery is the result of a redelivery that a store adapter gives to the
// idempotency.Completion of the request: the stored delivery and its sink. Sink is
// the zero Sink for a delivery to a contact, and when the sink is gone or fails its
// checks.
type Redelivery struct {
	Delivery notify.Delivery
	Sink     notify.Sink
}
