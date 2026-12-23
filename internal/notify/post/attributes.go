package post

import (
	"maps"

	"opendustpan.org/opendustpan/pkg/notify"
)

// Attributes returns a copy for a sink. The reader needs the source ID to
// check access to both units. Only the target belongs in the outage notice.
// An empty map keeps the webhook field an object even when no keys remain.
func Attributes(kind notify.Type, stored map[string]string) map[string]string {
	attrs := make(map[string]string, len(stored))
	maps.Copy(attrs, stored)

	if kind == "trigger.delivery-delayed" {
		delete(attrs, "sourceUnitId")
	}

	return attrs
}
