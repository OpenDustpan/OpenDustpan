package forge

import (
	"fmt"

	"opendustpan.org/opendustpan/pkg/durable"
)

// eventStartPrefix starts the start key of the operation of an event.
const eventStartPrefix = "git-host-event/"

// MaxEventInputBytes is the largest input of the operation of an event. No
// statement deletes a finished operation, so the input stays small.
const MaxEventInputBytes = 4 << 10

// eventPlanner returns the start request of the operation that acts on a
// verified event, and false for an event that needs none. kind and apiAddress
// name the Git host: they come from the registration that verified the event and
// never from its body.
type eventPlanner = func(ev Event, kind Kind, apiAddress string) (durable.StartRequest, bool, error)

// checkPlanners refuses a planner that can never run: a nil one, and one for a
// kind of event that names no object.
func checkPlanners(planners map[EventKind]eventPlanner) error {
	for kind, planner := range planners {
		if planner == nil {
			return fmt.Errorf("%w: the planner of the event kind %q", ErrMissingDependency, kind)
		}

		if kind != EventReview {
			return fmt.Errorf("%w: an event of the kind %q takes no planner", ErrInvalid, kind)
		}
	}

	return nil
}

// planEvent sets the start request of the operation of ev in receipt. It sets
// none when no planner is set for its kind or the planner needs no operation.
//
// The start key holds the digest of the signed body. The delivery ID is in a
// header that no signature covers, so a key with the delivery ID would let a
// replay of an old body start the operation a second time after the store
// deleted its receipt.
func (s *Service) planEvent(receipt *EventReceipt, ev Event, apiAddress string) error {
	planner := s.planners[ev.Kind]
	if planner == nil {
		return nil
	}

	req, needed, err := planner(ev, receipt.Kind, apiAddress)
	if err != nil {
		return fmt.Errorf("plan the operation of an event: %w", err)
	}

	if !needed {
		return nil
	}

	// The service sets the key, whatever the planner put there.
	req.Key = eventStartPrefix + string(receipt.Kind) + "/" + receipt.BodyDigest

	if err := req.Validate(); err != nil {
		return fmt.Errorf("plan the operation of an event: %w", err)
	}

	// Defense in depth: the store checks the size too. This check stays so that
	// a planner that copies text of the event never reaches a store with it.
	if len(req.Input) > MaxEventInputBytes {
		return fmt.Errorf("%w: the input of the operation of an event is too large", ErrInvalid)
	}

	receipt.Start = &req

	return nil
}
