// Package githostevent makes and reads the input of the operations that act on an
// event of a Git host.
package githostevent

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"strings"

	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/forge"
)

// maxHintTextBytes bounds the repository name and the delivery ID of a hint.
const maxHintTextBytes = 255

// The forms of the texts of a hint.
var (
	// hintRepoPattern has two or more parts, for a forge with nested groups.
	hintRepoPattern     = regexp.MustCompile(`\A[A-Za-z0-9._-]+(/[A-Za-z0-9._-]+)+\z`)
	hintDeliveryPattern = regexp.MustCompile(`\A[A-Za-z0-9-]+\z`)
)

// Hint is the input of an operation that needs only the object of an
// event. RepoID is the stable ID of the repository. Repo is its name at the time
// of the event, for the calls that take a name: a person can rename a
// repository. APIAddress is the address of the Git host at that time: the IDs are
// unique on one Git host only, so the operation compares it with the address of
// the registration. DeliveryID is for the record only, because no signature
// covers it.
type Hint struct {
	Forge          forge.Kind `json:"forge"`
	APIAddress     string     `json:"apiAddress"`
	InstallationID string     `json:"installationID"`
	RepoID         string     `json:"repoID"`
	Repo           string     `json:"repo"`
	ReviewID       string     `json:"reviewID"`
	DeliveryID     string     `json:"deliveryID"`
}

// PlanHint returns the planner that starts one operation of kind for each
// event, with an Hint as its input.
func PlanHint(
	kind durable.Kind, version int,
) func(forge.Event, forge.Kind, string) (durable.StartRequest, bool, error) {
	return func(ev forge.Event, host forge.Kind, apiAddress string) (durable.StartRequest, bool, error) {
		var req durable.StartRequest

		hint := Hint{
			Forge: host, APIAddress: apiAddress, InstallationID: ev.InstallationID, RepoID: ev.RepoID,
			Repo: ev.Repo, ReviewID: ev.ReviewID, DeliveryID: ev.DeliveryID,
		}

		// An operation with another hint would fail each time, and its receipt
		// would refuse the redelivery.
		if !hint.valid() {
			return durable.StartRequest{}, false, fmt.Errorf("%w: the event does not name an object", forge.ErrInvalid)
		}

		input, err := json.Marshal(hint)
		if err != nil {
			return durable.StartRequest{}, false, fmt.Errorf("encode the hint of an event: %w", err)
		}

		req.Kind, req.Version, req.Input = kind, version, input

		return req, true, nil
	}
}

// ParseHint reads the input of an operation that PlanHint made. It
// returns ErrInvalid for text that is not exactly the encoding of one Hint
// whose fields have their form.
//
// Defense in depth: the server writes the input itself, and the adapter of the
// forge checks each field before that. This check stays so that a row that
// another writer of the database changed puts no hostile text in a path or a
// log. It checks the form only: a changed row can still name another
// installation or repository, so the operation reads the installation map again.
func ParseHint(input []byte) (Hint, error) {
	var h Hint
	if err := json.Unmarshal(input, &h); err != nil {
		return Hint{}, fmt.Errorf("%w: the input of the event operation does not parse", forge.ErrInvalid)
	}

	// One hint has one encoding. The compare refuses an unknown field, a field
	// that is there twice and a name in other letters, which the decoder takes.
	same, err := json.Marshal(h)
	if err != nil || !bytes.Equal(same, input) {
		return Hint{}, fmt.Errorf("%w: the input of the event operation is not one hint", forge.ErrInvalid)
	}

	if !h.valid() {
		return Hint{}, fmt.Errorf("%w: a field of the event operation is not valid", forge.ErrInvalid)
	}

	return h, nil
}

// valid reports whether each field of h has its form.
func (h Hint) valid() bool {
	return (h.Forge == forge.KindGitHub || h.Forge == forge.KindGitLab) && validHintAddress(h.APIAddress) &&
		forge.ValidNumericID(h.InstallationID) &&
		forge.ValidNumericID(h.RepoID) && forge.ValidNumericID(h.ReviewID) && validHintRepo(h.Repo) &&
		len(h.DeliveryID) <= maxHintTextBytes && hintDeliveryPattern.MatchString(h.DeliveryID)
}

// validHintAddress reports whether address is an https address with a host.
func validHintAddress(address string) bool {
	u, err := url.Parse(address)
	if err != nil || u == nil {
		return false
	}

	return len(address) <= maxHintTextBytes && u.Scheme == "https" && u.Host != "" && u.User == nil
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
