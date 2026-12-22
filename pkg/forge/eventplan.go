package forge

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"strings"

	"opendustpan.org/opendustpan/pkg/durable"
)

// eventStartPrefix starts the start key of the operation of an event.
const eventStartPrefix = "git-host-event/"

// MaxEventInputBytes is the largest input of the operation of an event. No
// statement deletes a finished operation, so the input stays small.
const MaxEventInputBytes = 4 << 10

// maxHintTextBytes bounds the repository name and the delivery ID of a hint.
const maxHintTextBytes = 255

// The forms of the texts of a hint.
var (
	// hintRepoPattern has two or more parts, for a forge with nested groups.
	hintRepoPattern     = regexp.MustCompile(`\A[A-Za-z0-9._-]+(/[A-Za-z0-9._-]+)+\z`)
	hintDeliveryPattern = regexp.MustCompile(`\A[A-Za-z0-9-]+\z`)
)

// EventOperation is the durable operation that acts on an event. Input holds
// IDs, names and hashes, and never the text of a comment, a title or a
// branch: the store keeps it.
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
// makes no call to a store or to a Git host. The operation does that work: it
// reads the installation map and the primary installation of the namespace
// again, takes a fence for its writes, and reads the object through the API
// before it changes a record. An error refuses the delivery and stores no
// receipt.
type EventPlanner func(ev VerifiedEvent) (EventOperation, bool, error)

// EventHint is the input of an operation that needs only the object of an
// event. RepoID is the stable ID of the repository. Repo is its name at the time
// of the event, for the calls that take a name: a person can rename a
// repository. APIAddress is the address of the Git host at that time: the IDs are
// unique on one Git host only, so the operation compares it with the address of
// the registration. DeliveryID is for the record only, because no signature
// covers it.
type EventHint struct {
	Forge          Kind   `json:"forge"`
	APIAddress     string `json:"apiAddress"`
	InstallationID string `json:"installationID"`
	RepoID         string `json:"repoID"`
	Repo           string `json:"repo"`
	ReviewID       string `json:"reviewID"`
	DeliveryID     string `json:"deliveryID"`
}

// HintPlanner returns the planner that starts one operation of kind for each
// event, with an EventHint as its input.
func HintPlanner(kind durable.Kind, version int) EventPlanner {
	return func(ev VerifiedEvent) (EventOperation, bool, error) {
		hint := EventHint{
			Forge: ev.Forge, APIAddress: ev.APIAddress, InstallationID: ev.InstallationID, RepoID: ev.RepoID,
			Repo: ev.Repo, ReviewID: ev.ReviewID, DeliveryID: ev.DeliveryID,
		}

		// An operation with another hint would fail each time, and its receipt
		// would refuse the redelivery.
		if !hint.valid() {
			return EventOperation{}, false, fmt.Errorf("%w: the event does not name an object", ErrInvalid)
		}

		input, err := json.Marshal(hint)
		if err != nil {
			return EventOperation{}, false, fmt.Errorf("encode the hint of an event: %w", err)
		}

		return EventOperation{Kind: kind, Version: version, Input: input}, true, nil
	}
}

// ParseEventHint reads the input of an operation that HintPlanner made. It
// returns ErrInvalid for text that is not exactly the encoding of one EventHint
// whose fields have their form.
//
// Defense in depth: the server writes the input itself, and the adapter of the
// forge checks each field before that. This check stays so that a row that
// another writer of the database changed puts no hostile text in a path or a
// log. It checks the form only: a changed row can still name another
// installation or repository, so the operation reads the installation map again.
func ParseEventHint(input []byte) (EventHint, error) {
	var h EventHint
	if err := json.Unmarshal(input, &h); err != nil {
		return EventHint{}, fmt.Errorf("%w: the input of the event operation does not parse", ErrInvalid)
	}

	// One hint has one encoding. The compare refuses an unknown field, a field
	// that is there twice and a name in other letters, which the decoder takes.
	same, err := json.Marshal(h)
	if err != nil || !bytes.Equal(same, input) {
		return EventHint{}, fmt.Errorf("%w: the input of the event operation is not one hint", ErrInvalid)
	}

	if !h.valid() {
		return EventHint{}, fmt.Errorf("%w: a field of the event operation is not valid", ErrInvalid)
	}

	return h, nil
}

// valid reports whether each field of h has its form.
func (h EventHint) valid() bool {
	return (h.Forge == KindGitHub || h.Forge == KindGitLab) && validHintAddress(h.APIAddress) &&
		ValidNumericID(h.InstallationID) &&
		ValidNumericID(h.RepoID) && ValidNumericID(h.ReviewID) && validHintRepo(h.Repo) &&
		len(h.DeliveryID) <= maxHintTextBytes && hintDeliveryPattern.MatchString(h.DeliveryID)
}

// validHintAddress reports whether address is an https address with a host.
func validHintAddress(address string) bool {
	u, err := url.Parse(address)

	return err == nil && len(address) <= maxHintTextBytes && u.Scheme == "https" && u.Host != "" && u.User == nil
}

// validHintRepo reports whether repo is a repository path with no part that
// names a parent directory.
func validHintRepo(repo string) bool {
	if len(repo) > maxHintTextBytes || !hintRepoPattern.MatchString(repo) {
		return false
	}

	for part := range strings.SplitSeq(repo, "/") {
		if part == "." || part == ".." {
			return false
		}
	}

	return true
}

// checkPlanners refuses a planner that can never run: a nil one, and one for a
// kind of event that names no object.
func checkPlanners(planners map[EventKind]EventPlanner) error {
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

	// Defense in depth: the store checks the size too. This check stays so that
	// a planner that copies text of the event never reaches a store with it.
	if len(req.Input) > MaxEventInputBytes {
		return nil, fmt.Errorf("%w: the input of the operation of an event is too large", ErrInvalid)
	}

	return &req, nil
}
