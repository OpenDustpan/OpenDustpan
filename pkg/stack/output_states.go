package stack

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/outputshare"
)

// errNoProject is the cause of a unit name that holds no project.
var errNoProject = errors.New("stack name holds no project")

// StateID returns the ID that outputshare.State.ID holds for the checkpoint
// of the stack id at version: the stable ID of the stack, a colon, and the
// version in decimal. The version alone would repeat in every stack, so the ID
// names the stack too. The reads of the checkpoint go by the name of the stack,
// so OutputStates looks the stack up again after them.
func StateID(id ID, version int64) string {
	return id.String() + ":" + strconv.FormatInt(version, 10)
}

// OutputStates serves outputshare.States and outputshare.Outputs for the
// stacks of the Pulumi CLI. The ID of the latest state is StateID of the stack
// and of the version of the latest checkpoint. The Pulumi CLI never encrypts
// the state on the client, so a stack is never client-encrypted.
type OutputStates struct {
	stacks  *Service
	updates *Updates
}

var (
	_ outputshare.States  = (*OutputStates)(nil)
	_ outputshare.Outputs = (*OutputStates)(nil)
)

// NewOutputStates returns the States and Outputs ports over the stacks of
// stacks and the checkpoints of updates.
func NewOutputStates(stacks *Service, updates *Updates) *OutputStates {
	return &OutputStates{stacks: stacks, updates: updates}
}

// Latest implements outputshare.States. It looks the stack up by its
// reference, and then compares the stable ID. It looks the stack up again
// after the read of the checkpoint, because the read goes by name. A reference with no stable ID
// is an unknown producer, after the same lookup as a known one. A stack with
// no state answers the zero State.
func (s *OutputStates) Latest(ctx context.Context, u identity.Object) (outputshare.State, error) {
	state, _, err := s.LatestOutput(ctx, u)
	return state, err
}

// LatestOutput reads the saved state ID and the running flag together.
func (s *OutputStates) LatestOutput(ctx context.Context, u identity.Object) (outputshare.State, bool, error) {
	ref, st, err := s.lookup(ctx, u)
	if err != nil {
		return outputshare.State{}, false, err
	}
	row, err := s.updates.checkpoints.LatestOutputCheckpoint(ctx, ref)
	if err != nil && !errors.Is(err, ErrNoState) {
		return outputshare.State{}, false, fmt.Errorf("read latest output version of %q: %w", u, err)
	}
	if recheckErr := s.recheck(ctx, u); recheckErr != nil {
		return outputshare.State{}, false, recheckErr
	}
	if errors.Is(err, ErrNoState) {
		return outputshare.State{ID: "", ClientEncrypted: false}, false, nil
	}
	if row.StackID != st.ID {
		return outputshare.State{}, false, outputshare.ErrUnknownProducer
	}
	return outputshare.State{ID: StateID(st.ID, row.Version), ClientEncrypted: false}, row.Running, nil
}

// Outputs implements outputshare.Outputs. It checks that the requested version
// is still current, then loads that version even if another update completes.
func (s *OutputStates) Outputs(ctx context.Context, u identity.Object, stateID string) ([]outputshare.Output, error) {
	state, err := s.Latest(ctx, u)
	if err != nil {
		return nil, err
	}
	if state.ID != stateID {
		return nil, fmt.Errorf("%w: stack %q", outputshare.ErrStateMoved, u)
	}
	return s.PinnedOutputs(ctx, u, stateID)
}

// PinnedOutputs reads a state ID selected and authorized earlier in the same
// request. The caller must never take this ID from the client.
func (s *OutputStates) PinnedOutputs(
	ctx context.Context,
	u identity.Object,
	stateID string,
) ([]outputshare.Output, error) {
	ref, st, err := s.lookup(ctx, u)
	if err != nil {
		return nil, err
	}
	_, suffix, _ := strings.Cut(stateID, ":")
	version, err := strconv.ParseInt(suffix, 10, 64)
	if err != nil || version <= 0 || StateID(st.ID, version) != stateID {
		return nil, fmt.Errorf("%w: stack %q", outputshare.ErrStateMoved, u)
	}
	cp, update, err := s.updates.outputMetadata(ctx, ref, OutputRow{StackID: st.ID, Version: version, Running: false})
	if err != nil {
		return nil, s.gone(ctx, u, fmt.Errorf("read checkpoint of %q: %w", u, err))
	}
	outputs, err := s.readOutputValues(ctx, &cp, &update)
	if err != nil {
		return nil, s.gone(ctx, u, err)
	}

	if recheckErr := s.recheck(ctx, u); recheckErr != nil {
		return nil, recheckErr
	}
	return outputs, nil
}

func (s *OutputStates) readOutputValues(ctx context.Context, cp *Checkpoint, u *Update) ([]outputshare.Output, error) {
	// A non-journal update publishes every saved checkpoint immediately.
	if u.JournalVersion == 0 && (u.Status == StatusRunning || u.Status == StatusCanceled || u.Status == StatusFailed) {
		saved, err := s.updates.resolveOutput(ctx, cp)
		if err != nil {
			return nil, err
		}
		return rootOutputs(ctx, saved.Deployment)
	}

	completed, err := s.updates.completedOutput(ctx, cp, u, false)
	if err != nil {
		return nil, err
	}
	return completed.Outputs(ctx)
}

// recheck looks the stack of u up again, after a read of its checkpoint by
// name. A delete and a create of the same name between the lookup and the read
// leave a stack with another stable ID, and the read then answered the
// checkpoint of that stack. The second lookup gives ErrUnknownProducer in that
// case, as the first lookup does for a stable ID of another stack. Two lookups
// cannot detect a delete and a restore of the same stable ID inside one read,
// because both lookups then see the same ID. Only a read keyed by the stable ID
// would close that case.
func (s *OutputStates) recheck(ctx context.Context, u identity.Object) error {
	_, _, err := s.lookup(ctx, u)

	return err
}

// lookup returns the reference and the stack of the unit u. It looks the
// stack up by its reference, and then compares the stable ID. A reference
// that no stack can have, an unknown stack and a stable ID of another stack
// give ErrUnknownProducer, after the same lookup as a known stack.
func (s *OutputStates) lookup(ctx context.Context, u identity.Object) (Ref, Stack, error) {
	if !u.IsUnit() {
		return Ref{}, Stack{}, fmt.Errorf("%w: %q is not a unit", outputshare.ErrInvalid, u)
	}

	var (
		ref    Ref
		st     Stack
		getErr error
	)

	project, name, found := strings.Cut(u.UnitName(), "/")

	refErr := errNoProject
	if found {
		ref, refErr = ParseRef(u.Namespace().String(), project, name)
	}

	if refErr == nil {
		st, getErr = s.stacks.Get(ctx, ref)
	}

	switch {
	case refErr != nil, errors.Is(getErr, ErrNotFound):
		return Ref{}, Stack{}, fmt.Errorf("%w: stack %q", outputshare.ErrUnknownProducer, u)
	case getErr != nil:
		return Ref{}, Stack{}, fmt.Errorf("read stack %q: %w", u, getErr)
	case u.UnitID() != st.ID.String():
		return Ref{}, Stack{}, fmt.Errorf("%w: stack %q", outputshare.ErrUnknownProducer, u)
	}

	return ref, st, nil
}

// gone returns the error of a read of the checkpoint of u that failed with
// err, after the lookup of u succeeded. The stores read a missing stack as no
// state, so a stack with no state and a stack that a delete removed give the
// same error here. Another lookup tells them apart: a stack that is gone is an
// unknown producer, and a stack that still exists has a state that moved. Any
// other error stays as it is.
func (s *OutputStates) gone(ctx context.Context, u identity.Object, err error) error {
	if !errors.Is(err, ErrNotFound) && !errors.Is(err, ErrNoState) && !errors.Is(err, ErrUpdateNotFound) {
		return err
	}

	if _, _, lookupErr := s.lookup(ctx, u); lookupErr != nil {
		return lookupErr
	}

	return fmt.Errorf("%w: stack %q has no state", outputshare.ErrStateMoved, u)
}

// rootOutputs returns the root outputs of the deployment of a checkpoint,
// ordered by name. A secret output has no value. The masked read marks a
// secret as an object with a secret member and a path member, and the read
// keeps the marker of a secret inside an object or a list as it is.
func rootOutputs(ctx context.Context, deployment []byte) ([]outputshare.Output, error) {
	masked, err := ReadStateOutputs(ctx, deployment)
	if err != nil {
		return nil, fmt.Errorf("read the outputs of the checkpoint: %w", err)
	}

	root, ok := masked.Outputs.(map[string]any)
	if !ok {
		return []outputshare.Output{}, nil
	}

	secrets, err := secretsOfOutputs(masked.Masked)
	if err != nil {
		return nil, err
	}

	out := make([]outputshare.Output, 0, len(root))

	for _, name := range slices.Sorted(maps.Keys(root)) {
		mark := secrets[EscapePointerToken(name)]
		if mark.whole {
			out = append(out, outputshare.Output{Name: name, Secret: true, Value: nil, HoldsSecret: false})

			continue
		}

		// A secret inside an object or a list stays a marker in the value, so the
		// answer holds no ciphertext either.
		raw, err := json.Marshal(root[name])
		if err != nil {
			return nil, fmt.Errorf("encode output %q: %w", name, err)
		}

		out = append(out, outputshare.Output{Name: name, Secret: false, Value: raw, HoldsSecret: mark.inside})
	}

	return out, nil
}

// secretMark says where the masked read found a secret in one root output.
type secretMark struct {
	// whole is true when the output itself is a secret.
	whole bool
	// inside is true when an object or a list of the output holds a secret.
	inside bool
}

// outputToken is the place of the name of a root output in the path of a
// secret: /resources/<index>/outputs/<name>, split at each slash.
const outputToken = 4

// secretsOfOutputs returns the marks of the root outputs from the paths of the
// masked read, by the escaped name of the output. The paths are the only proof
// of a secret: a plain value can have the shape of the marker. A path that names
// no output means that one secret stands in place of all outputs. The masked read
// then holds only the members of its marker, so the answer is ErrUnreadableState
// and no output.
func secretsOfOutputs(paths []string) (map[string]secretMark, error) {
	marks := make(map[string]secretMark, len(paths))

	for _, path := range paths {
		tokens := strings.Split(path, "/")
		if len(tokens) <= outputToken {
			return nil, fmt.Errorf("%w: the outputs of the stack are one secret", ErrUnreadableState)
		}

		mark := marks[tokens[outputToken]]
		if len(tokens) == outputToken+1 {
			mark.whole = true
		} else {
			mark.inside = true
		}

		marks[tokens[outputToken]] = mark
	}

	return marks, nil
}
