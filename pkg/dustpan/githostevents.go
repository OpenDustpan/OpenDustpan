package dustpan

import (
	"fmt"
	"log/slog"

	"opendustpan.org/opendustpan/internal/githostevent"
	"opendustpan.org/opendustpan/internal/writebacksvc"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/forge"
)

// eventPlanner chooses the operation of a verified event of a Git host.
type eventPlanner = func(ev forge.Event, kind forge.Kind, apiAddress string) (durable.StartRequest, bool, error)

// eventPlanners returns the planner of each kind of event that has a consumer. It
// returns none when the server lacks a store that newWriteBackReviews needs, because
// nothing would run the operations.
func eventPlanners(cfg *settings) map[forge.EventKind]eventPlanner {
	if cfg.jobStore == nil || cfg.durableStore == nil || cfg.authorizer == nil {
		return nil
	}

	return map[forge.EventKind]eventPlanner{forge.EventReview: githostevent.PlanReview()}
}

// newReviewEnded builds the operation that acts on the end of a review request. It
// returns false for a server with no reader of review requests.
func newReviewEnded(
	svc services, cfg *settings, reviews *writebacksvc.Reviews,
) (*githostevent.ReviewEnded, bool, error) {
	if reviews == nil {
		return nil, false, nil
	}

	logger := cfg.logger
	if logger == nil {
		logger = slog.Default()
	}

	ended, err := githostevent.NewReviewEnded(githostevent.ReviewEndedConfig{
		Store: cfg.gitHost.store, Namespaces: gitHostNamespaces{svc.namespaces}, Logger: logger,
		Parts: []githostevent.ReviewPart{reviews.ReviewEnded},
	})
	if err != nil {
		return nil, false, fmt.Errorf("the end of a review request: %w", err)
	}

	return ended, true, nil
}
