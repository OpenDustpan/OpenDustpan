package forge

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"opendustpan.org/opendustpan/pkg/durable"
)

// eventStartPrefix starts the start key of the operation of an event.
const eventStartPrefix = "git-host-event/"

// EventOperation is the durable operation that acts on an event. Input holds
// IDs and hashes only, and never text that a person wrote on the Git host: the
// store keeps it, and a person can read it in the status of the operation.
type EventOperation struct {
	Kind    durable.Kind
	Version int
	Input   []byte
}

// VerifiedEvent is an event that passed each check of the intake, with the
// app registration that verified it. Forge is the kind of that registration
// and APIAddress is its API address: they come from the server and never from
// the body of the event.
type VerifiedEvent struct {
	Event

	Forge      Kind
	APIAddress string
}

// EventPlanner returns the operation that acts on a verified event, and false
// for an event that needs none. It runs in the request of the delivery, so it
// makes no call to a store or to a Git host. The operation does that work, and
// it reads the object through the API before it changes a record. An error
// refuses the delivery and stores no receipt.
type EventPlanner func(ev VerifiedEvent) (EventOperation, bool, error)

// EventHint is the input of an operation that needs only the names of the
// object of an event.
type EventHint struct {
	Forge          Kind   `json:"forge"`
	InstallationID string `json:"installationID"`
	Repo           string `json:"repo"`
	ReviewID       string `json:"reviewID"`
	DeliveryID     string `json:"deliveryID"`
}

// HintPlanner returns the planner that starts one operation of kind for each
// event, with an EventHint as its input.
func HintPlanner(kind durable.Kind, version int) EventPlanner {
	return func(ev VerifiedEvent) (EventOperation, bool, error) {
		input, err := json.Marshal(EventHint{
			Forge: ev.Forge, InstallationID: ev.InstallationID, Repo: ev.Repo, ReviewID: ev.ReviewID,
			DeliveryID: ev.DeliveryID,
		})
		if err != nil {
			return EventOperation{}, false, fmt.Errorf("encode the hint of an event: %w", err)
		}

		return EventOperation{Kind: kind, Version: version, Input: input}, true, nil
	}
}

// ParseEventHint reads the input of an operation that HintPlanner made. It
// returns ErrInvalid for text that is not one EventHint with each field set.
//
// Defense in depth: the server writes the input itself. This check stays so
// that a row that another writer of the database changed never names an object
// that the checks of the intake did not see. It does not rely on the store.
func ParseEventHint(input []byte) (EventHint, error) {
	var h EventHint

	dec := json.NewDecoder(bytes.NewReader(input))
	dec.DisallowUnknownFields()

	if err := dec.Decode(&h); err != nil {
		return EventHint{}, fmt.Errorf("%w: the input of the event operation does not parse", ErrInvalid)
	}

	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return EventHint{}, fmt.Errorf("%w: the input of the event operation has more than one value", ErrInvalid)
	}

	if h.Forge == "" || !ValidNumericID(h.InstallationID) || h.Repo == "" || h.ReviewID == "" || h.DeliveryID == "" {
		return EventHint{}, fmt.Errorf("%w: the input of the event operation misses a field", ErrInvalid)
	}

	return h, nil
}

// planEvent returns the start request of the operation of ev, or nil when no
// planner is set for its kind or the planner needs no operation.
//
// The start key holds the digest of the signed body. The delivery ID is in a
// header that no signature covers, so a key with the delivery ID would let a
// replay of an old body start the operation a second time after the store
// deleted its receipt.
func (s *Service) planEvent(ev VerifiedEvent, bodyDigest string) (*durable.StartRequest, error) {
	planner := s.planners[ev.Kind]
	if planner == nil {
		return nil, nil //nolint:nilnil // No operation: the event has no consumer.
	}

	op, needed, err := planner(ev)
	if err != nil {
		return nil, fmt.Errorf("plan the operation of an event: %w", err)
	}

	if !needed {
		return nil, nil //nolint:nilnil // No operation: the planner needs none for this event.
	}

	var req durable.StartRequest

	req.Key = eventStartPrefix + string(ev.Forge) + "/" + bodyDigest
	req.Kind, req.Version, req.Input = op.Kind, op.Version, op.Input

	if err := req.Validate(); err != nil {
		return nil, fmt.Errorf("plan the operation of an event: %w", err)
	}

	return &req, nil
}
