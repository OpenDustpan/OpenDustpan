package notifystore

import (
	"fmt"
	"maps"
	"slices"

	"opendustpan.org/opendustpan/pkg/notify"
)

// Routed holds the version of each subscription that a route read. An adapter
// compares it with the stored version in the transaction of Enqueue.
type Routed struct {
	versions map[string]int64
	used     []string
}

// NewRouted returns the versions of subs, the subscriptions that the route of ds
// read.
func NewRouted(ds []notify.Delivery, subs []notify.Subscription) Routed {
	versions, used := map[string]int64{}, map[string]bool{}

	for i := range subs {
		versions[subs[i].ID] = subs[i].Version
	}

	for i := range ds {
		if id := ds[i].Subscription; id != "" {
			used[id] = true
		}
	}

	return Routed{versions: versions, used: slices.Sorted(maps.Keys(used))}
}

// Used returns the IDs of the subscriptions that the deliveries name, in the
// order in which a sink write locks them.
func (r Routed) Used() []string { return r.used }

// Check returns notify.ErrConflict when the stored subscription id does not have
// the version that the route read, and when the route did not read it. Each
// suspend and each put of a subscription gives it a new version.
func (r Routed) Check(id string, stored int64) error {
	if version, ok := r.versions[id]; !ok || version != stored {
		return fmt.Errorf("enqueue: %w: the subscription %s changed after the route", notify.ErrConflict, id)
	}

	return nil
}
