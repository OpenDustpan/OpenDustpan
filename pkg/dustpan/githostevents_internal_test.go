package dustpan

import (
	"testing"

	"opendustpan.org/opendustpan/pkg/forge"
)

// TestEventPlannersNeedTheStores proves that a server that lacks a store records no
// operation, because nothing would run it.
func TestEventPlannersNeedTheStores(t *testing.T) {
	t.Parallel()

	w := newAbandonWorld(t)

	if eventPlanners(w.cfg)[forge.EventReview] == nil {
		t.Error("a server with each store has no planner for a review request")
	}

	for name, remove := range map[string]func(cfg *settings){
		"the job store":     func(cfg *settings) { cfg.jobStore = nil },
		"the durable store": func(cfg *settings) { cfg.durableStore = nil },
		"the authorizer":    func(cfg *settings) { cfg.authorizer = nil },
	} {
		cfg := *w.cfg
		remove(&cfg)

		if got := eventPlanners(&cfg); len(got) != 0 {
			t.Errorf("without %s: %d planners, want none", name, len(got))
		}
	}
}
