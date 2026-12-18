package modeladapter

import (
	"fmt"

	"opendustpan.org/opendustpan/internal/agent"
	"opendustpan.org/opendustpan/internal/modeladapter/ownedpath"
)

// CheckSettings refuses settings that would let a connection document change
// a field that the adapter owns, or send an end-user identity in the body or
// in a header. The error wraps agent.ErrInvalid and ownedpath.ErrConflict.
//
// Defense in depth: the parser of the connection document runs the same
// rules when an administrator saves it. This check stays so that an adapter
// alone refuses settings that a new caller builds without the parser, or
// that a document from an older release holds.
func CheckSettings(s agent.ModelSettings) error {
	if err := ownedpath.Conflict(s.OutputField, s.KeyBodyField, s.ProviderFields); err != nil {
		return fmt.Errorf("%w: %w", agent.ErrInvalid, err)
	}

	if err := ownedpath.ReasoningConflict(s.Format, s.ReasoningKeep); err != nil {
		return fmt.Errorf("%w: %w", agent.ErrInvalid, err)
	}

	names := make([]string, 0, len(s.Headers)+len(s.KeyHeaders))
	for _, h := range s.Headers {
		names = append(names, h.Name)
	}

	names = append(names, s.KeyHeaders...)

	for _, name := range names {
		if err := ownedpath.HeaderConflict(name); err != nil {
			return fmt.Errorf("%w: %w", agent.ErrInvalid, err)
		}
	}

	return nil
}

// CheckEndpoint refuses an endpoint with no client, no secret reader or no
// clock, and settings that CheckSettings refuses. Each adapter calls it in
// New, so an adapter fails closed before any call.
func CheckEndpoint(ep *Endpoint) error {
	if ep == nil || ep.Client == nil || ep.Open == nil || ep.Clock == nil {
		return fmt.Errorf("%w: the client, the secret reader and the clock are required", agent.ErrInvalid)
	}

	return CheckSettings(ep.Settings)
}
