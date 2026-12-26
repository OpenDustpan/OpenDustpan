package outputsharesvc

import (
	"context"
	"errors"
	"fmt"

	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/outputshare"
)

// OutputState says what the present state of a unit has under the name of an
// output.
type OutputState string

const (
	// OutputUnknown means that the server does not tell or does not know.
	OutputUnknown OutputState = "unknown"
	// OutputNotFound means that the state has no output with the name.
	OutputNotFound OutputState = "not-found"
	// OutputPlain means that the state has the output, and it is not secret.
	OutputPlain OutputState = "plain"
	// OutputSecret means that the state has the output, and it is secret.
	OutputSecret OutputState = "secret"
)

// OutputStates holds the outputs of the present state of a unit, by name, with
// no value. The zero value knows no output.
type OutputStates struct {
	secret map[string]bool
	known  bool
}

// Of returns the state of the output with the name.
func (s OutputStates) Of(name string) OutputState {
	secret, found := s.secret[name]

	switch {
	case !s.known:
		return OutputUnknown
	case !found:
		return OutputNotFound
	case secret:
		return OutputSecret
	default:
		return OutputPlain
	}
}

// OutputStates returns the outputs of the present state of the producer of a
// rule, for a caller that p names. A producer that is not a unit, a job and a
// principal without unit:read-outputs get the zero value and no error. They
// did not ask for the outputs, so the refusal writes no denied entry.
//
// On each error it returns the zero value, so a caller that goes on shows each
// name as unknown.
func (s *RuleService) OutputStates(
	ctx context.Context, p identity.Principal, r *Reader, producer identity.Object,
) (OutputStates, error) {
	if r == nil || !producer.IsUnit() || isJob(p) {
		return OutputStates{secret: nil, known: false}, nil
	}

	// This check comes before each read of the state. So a caller without the
	// action does not learn that the unit has no state.
	if err := s.service.authorizer.Authorize(ctx, p, identity.ActionUnitReadOutputs, producer); err != nil {
		if errors.Is(err, identity.ErrDenied) {
			return OutputStates{secret: nil, known: false}, nil
		}

		return OutputStates{}, fmt.Errorf("authorize unit:read-outputs on %s: %w", producer, err)
	}

	outputs, err := r.present(ctx, producer)
	if err != nil {
		return OutputStates{}, err
	}

	states := OutputStates{secret: make(map[string]bool, len(outputs)), known: true}
	for i := range outputs {
		// A name that the state has two times is secret when one of them is.
		states.secret[outputs[i].Name] = states.secret[outputs[i].Name] || outputs[i].Secret
	}

	return states, nil
}

// present reads the outputs of the latest state of the unit. A unit with no
// state has none. The caller has checked the principal.
func (r *Reader) present(ctx context.Context, unit identity.Object) ([]outputshare.Output, error) {
	source, ok := r.sources[unit.Tool()]
	if !ok {
		return nil, fmt.Errorf("%w: no output source for %q", outputshare.ErrInvalid, unit)
	}

	latest, load := r.states.Latest, source.Outputs
	if pinned, isPinned := source.(checkpointSource); isPinned {
		latest = func(ctx context.Context, u identity.Object) (outputshare.State, error) {
			state, _, err := pinned.LatestOutput(ctx, u)

			return state, err
		}
		load = pinned.PinnedOutputs
	}

	state, err := latest(ctx, unit)
	if err != nil {
		return nil, fmt.Errorf("read the latest state of %s: %w", unit, err)
	}

	switch {
	case state.ID == "":
		return nil, nil
	case state.ClientEncrypted:
		return nil, fmt.Errorf("read the outputs of %s: %w", unit, outputshare.ErrClientEncrypted)
	}

	outputs, err := load(ctx, unit, state.ID)
	if err != nil {
		return nil, fmt.Errorf("read the outputs of %s: %w", unit, err)
	}

	return outputs, nil
}
