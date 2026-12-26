package workspace

import (
	"context"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
)

// RemainingResources returns the number of managed resource instances in the current
// state of the workspace id. A workspace with no state has 0. Data sources do not
// count. It returns ErrNotFound for a workspace that does not exist, ErrClientEncrypted
// for a state that the client encrypted, and ErrInvalidState for a state whose resources it cannot count, so a caller
// that needs a
// proof of an empty workspace never takes a damaged state for it.
func (s *Service) RemainingResources(ctx context.Context, id ID) (int64, error) {
	sv, err := s.states.CurrentStateVersion(ctx, id)
	if errors.Is(err, ErrNoState) {
		// A workspace that does not exist has no state too. It is no empty workspace.
		_, err = s.GetByID(ctx, id)

		return 0, err
	}

	if err != nil {
		return 0, fmt.Errorf("current state of %s: %w", id, err)
	}

	state, _, err := s.openStateBytes(ctx, sv.ID)
	if err != nil {
		return 0, err
	}

	if err := rejectEncryptedState(state, sv.ID); err != nil {
		return 0, err
	}

	return countInstances(state)
}

// countedStateVersion is the version of the state format that the count knows. A state of
// another version can keep its resources in another place.
const countedStateVersion = 4

// countedResource is the part of a resource of a state that the count reads.
type countedResource struct {
	Mode      string            `json:"mode"`
	Instances *[]jsontext.Value `json:"instances"`
}

// countInstances counts the instances of the managed resources of a plain state. Each
// value that it does not know gives ErrInvalidState and never a lower count.
func countInstances(state []byte) (int64, error) {
	var doc struct {
		Version   int64              `json:"version"`
		Resources *[]countedResource `json:"resources"`
	}

	// The match of names with no regard to case is the rule of OpenTofu. With it, a
	// second key in another letter case is a repeated key, which is an error. The error
	// of the decoder can quote the state, so it stays out.
	if err := jsonv2.Unmarshal(state, &doc, jsonv2.MatchCaseInsensitiveNames(true)); err != nil {
		return 0, fmt.Errorf("%w: the resources do not parse", ErrInvalidState)
	}

	if doc.Version != countedStateVersion {
		return 0, fmt.Errorf("%w: the count knows only a state of version %d", ErrInvalidState, countedStateVersion)
	}

	if doc.Resources == nil {
		return 0, fmt.Errorf("%w: the state has no list of resources", ErrInvalidState)
	}

	var n int64

	for i, r := range *doc.Resources {
		if r.Mode == modeData {
			continue
		}

		if r.Mode != "managed" || r.Instances == nil {
			return 0, fmt.Errorf("%w: resource %d has an unknown mode or no list of instances", ErrInvalidState, i)
		}

		n += int64(len(*r.Instances))
	}

	return n, nil
}
