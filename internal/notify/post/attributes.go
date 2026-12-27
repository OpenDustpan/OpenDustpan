package post

import (
	"maps"

	"opendustpan.org/opendustpan/pkg/notify"
)

const (
	// DeliveryDelayed identifies a notice of a delayed follows delivery.
	DeliveryDelayed notify.Type = "trigger.delivery-delayed"
	// SourceUnitID names the attribute that only the reader needs.
	SourceUnitID = "sourceUnitId"
)

// Attributes returns a copy for a sink. The reader needs the source ID to
// check access to both units. Only the target belongs in the outage notice.
// An empty map keeps the webhook field an object even when no keys remain.
//
// Defense in depth: the reader must check access to both units before a send.
// This filter does not rely on it, because the messages of a sink can reach
// more people than the reader checks.
func Attributes(kind notify.Type, stored map[string]string) map[string]string {
	attrs := make(map[string]string, len(stored))
	maps.Copy(attrs, stored)

	if kind == DeliveryDelayed {
		delete(attrs, SourceUnitID)
	}

	return attrs
}
