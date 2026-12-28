package triggerstore

import (
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/trigger"
)

// CorruptDeliveryEntry uses the dispatcher's fallback subject and the
// fenced namespace as the object. No value from the delivery is trusted.
func CorruptDeliveryEntry(ns namespace.Name, nowMS int64) audit.Entry {
	var e audit.Entry
	e.At = time.UnixMilli(nowMS).UTC()
	e.Namespace = ns
	e.Subject = "system"
	e.Action = string(trigger.StartAction)
	e.Object = ns.String()
	e.Channel = audit.ChannelAPI
	e.Kind = audit.KindChange
	e.Outcome = audit.OutcomeDenied
	e.Reason = "trigger.delivery-corrupt"
	return e
}
