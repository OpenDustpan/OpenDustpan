package errcode

// The codes of the area. A code is never removed and never changes its
// meaning.
const (
	// SinkAccessToken means that the access token of the notification destination is not valid for its platform.
	SinkAccessToken = "sink.access-token"
	// SinkConflict means that the notification destination changed since the caller read it.
	SinkConflict = "sink.conflict"
	// SinkDeliveryNotFound means that the delivery does not exist in the namespace.
	SinkDeliveryNotFound = "sink.delivery-not-found"
	// SinkDeliveryNotRedeliverable means that the delivery cannot be sent again now.
	SinkDeliveryNotRedeliverable = "sink.delivery-not-redeliverable"
	// SinkDeliveryRedeliverLimit means that the delivery has no redeliveries left.
	SinkDeliveryRedeliverLimit = "sink.delivery-redeliver-limit"
	// SinkDeliveryTooSoon means that the delivery stopped too recently to be sent again.
	SinkDeliveryTooSoon = "sink.delivery-too-soon"
	// SinkInvalid means that the notification destination is not valid.
	SinkInvalid = "sink.invalid"
	// SinkNoSender means that the server cannot send to this kind of notification destination.
	SinkNoSender = "sink.no-sender"
	// SinkNoURL means that the notification destination has no URL that the server can use.
	SinkNoURL = "sink.no-url"
	// SinkNoSigningKeys means that the kind of the notification destination has no signing keys.
	SinkNoSigningKeys = "sink.no-signing-keys"
	// SinkNotFound means that the notification destination does not exist.
	SinkNotFound = "sink.not-found"
	// SinkPlatformHost means that the URL of the notification destination names a host of the platform.
	SinkPlatformHost = "sink.platform-host"
	// SinkSigningKeyLast means that the signing key is the only one of the notification destination.
	SinkSigningKeyLast = "sink.signing-key-last"
	// SinkSigningKeyLimit means that the notification destination has two signing keys, which is the limit.
	SinkSigningKeyLimit = "sink.signing-key-limit"
	// SinkSigningKeyNotFound means that the notification destination has no signing key with the ID.
	SinkSigningKeyNotFound = "sink.signing-key-not-found"
	// SinkSubscriptionConflict means that the subscription changed since the caller read it.
	SinkSubscriptionConflict = "sink.subscription-conflict"
	// SinkSubscriptionInvalid means that the subscription is not valid.
	SinkSubscriptionInvalid = "sink.subscription-invalid"
	// SinkSubscriptionNotFound means that the subscription does not exist in the namespace.
	SinkSubscriptionNotFound = "sink.subscription-not-found"
	// SinkSubscriptionObjectNotFound means that a filter entry of the subscription names a unit or a collection
	// that the namespace does not hold.
	SinkSubscriptionObjectNotFound = "sink.subscription-object-not-found"
	// SinkSubscriptionSinkNotFound means that the subscription names a notification destination that the namespace
	// does not hold.
	SinkSubscriptionSinkNotFound = "sink.subscription-sink-not-found"
	// SinkTestLimitUnavailable means that the server cannot count the tests of notification destinations, so it
	// refuses the test.
	SinkTestLimitUnavailable = "sink.test-limit-unavailable"
	// SinkTestRateLimited means that the request is over the limit of tests of the notification destination or of the
	// namespace.
	SinkTestRateLimited = "sink.test-rate-limited"
)

// sinkSpecs are the codes of the notification destinations.
func sinkSpecs() []Spec {
	return []Spec{
		{
			Code:    SinkAccessToken,
			Meaning: "the access token of the notification destination is not valid for its platform",
			Args:    nil,
		},
		{Code: SinkConflict, Meaning: "the notification destination changed since the caller read it", Args: nil},
		{Code: SinkDeliveryNotFound, Meaning: "the delivery does not exist in the namespace", Args: nil},
		{Code: SinkDeliveryNotRedeliverable, Meaning: "the delivery cannot be sent again now", Args: nil},
		{Code: SinkDeliveryRedeliverLimit, Meaning: "the delivery has no redeliveries left", Args: nil},
		{Code: SinkDeliveryTooSoon, Meaning: "the delivery stopped too recently to be sent again", Args: nil},
		{Code: SinkInvalid, Meaning: "the notification destination is not valid", Args: nil},
		{Code: SinkNoSender, Meaning: "the server cannot send to this kind of notification destination", Args: nil},
		{Code: SinkNoURL, Meaning: "the notification destination has no URL that the server can use", Args: nil},
		{Code: SinkNoSigningKeys, Meaning: "the kind of the notification destination has no signing keys", Args: nil},
		{Code: SinkNotFound, Meaning: "the notification destination does not exist", Args: nil},
		{
			Code:    SinkPlatformHost,
			Meaning: "the URL of the notification destination names a host of the platform",
			Args:    nil,
		},
		{
			Code:    SinkSigningKeyLast,
			Meaning: "the signing key is the only one of the notification destination",
			Args:    nil,
		},
		{
			Code:    SinkSigningKeyLimit,
			Meaning: "the notification destination has two signing keys, which is the limit",
			Args:    nil,
		},
		{
			Code:    SinkSigningKeyNotFound,
			Meaning: "the notification destination has no signing key with the ID",
			Args:    nil,
		},
		{
			Code:    SinkSubscriptionConflict,
			Meaning: "the subscription changed since the caller read it",
			Args:    nil,
		},
		{Code: SinkSubscriptionInvalid, Meaning: "the subscription is not valid", Args: nil},
		{Code: SinkSubscriptionNotFound, Meaning: "the subscription does not exist in the namespace", Args: nil},
		{
			Code:    SinkSubscriptionObjectNotFound,
			Meaning: "a filter entry of the subscription names a unit or a collection that the namespace does not hold",
			Args:    nil,
		},
		{
			Code:    SinkSubscriptionSinkNotFound,
			Meaning: "the subscription names a notification destination that the namespace does not hold",
			Args:    nil,
		},
		{
			Code:    SinkTestLimitUnavailable,
			Meaning: "the server cannot count the tests of notification destinations, so it refuses the test",
			Args:    nil,
		},
		{
			Code:    SinkTestRateLimited,
			Meaning: "the request is over the limit of tests of the notification destination or of the namespace",
			Args:    []Arg{{Name: argRetryAfterSeconds, Kind: KindQuantity}},
		},
	}
}
