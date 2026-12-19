package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/pkg/profile"
)

// Limits of a rotator.
const (
	// MaxSlots is the most credentials that a rotator can hold at the
	// remote system at the same time for one block.
	MaxSlots = 8
	// MinSlots is the fewest slots of a rotator that holds a remote
	// credential. A rotation writes into a slot that holds no current
	// credential, so a rotator with one slot could never rotate.
	MinSlots = 2
	// MaxRotationIDBytes is the longest rotation ID.
	MaxRotationIDBytes = 128
)

// RotatorSpec describes the inputs, the target inputs, the outputs and the
// slots of a rotator. The save check, the console and the docs read it.
type RotatorSpec struct {
	// Inputs are the inputs of a rotator block.
	Inputs []Field
	// Targets names the inputs that name the target of the rotation, for
	// example the host and the users of a database. The rotation record is
	// bound to their values. A target input is plain, never a secret.
	Targets []string
	// Outputs are the fields of one credential. The outputs current and
	// previous of a block each hold these fields.
	Outputs []Field
	// ServerMade names the outputs that the server makes before it calls
	// Rotate, for example a new password. Each one is a secret string. Rotate
	// gets them in RotateRequest.Credential and returns them unchanged. An
	// empty list means that the remote system makes the credential.
	ServerMade []string
	// Slots is how many credentials the remote system holds at the same time
	// for one block: 0 for a rotator that holds no remote credential, else
	// MinSlots to MaxSlots.
	Slots int
}

// RotateRequest is one call of Rotate.
type RotateRequest struct {
	// RotationID is the idempotency key of the rotation. A second call with
	// the same ID is the same rotation.
	RotationID string
	// Inputs are the resolved inputs of the block.
	Inputs Value
	// State is the state that the last rotation returned, or nil.
	State Value
	// Login is the result of the login block that the rotator names, or nil.
	Login *Result
	// Credential holds the outputs that the server made (RotatorSpec.ServerMade),
	// or nil when the remote system makes the credential.
	Credential Value
	// Slot is the slot to write: 0 to RotatorSpec.Slots-1, or 0 for a rotator
	// with no slots.
	Slot int
}

// Rotation is the result of one Rotate.
type Rotation struct {
	// Credential holds the outputs of the new credential. Each output that
	// the spec marks as secret has the secret mark.
	Credential Value
	// State is the new state of the rotator. The server seals it into the
	// rotation record and gives it to the next call.
	State Value
	// Identity names the identity that the rotator used, for the audit entry.
	// It is never a credential.
	Identity string
}

// RetireRequest is one call of Retire.
type RetireRequest struct {
	// RotationID is the ID of the rotation that made the credential.
	RotationID string
	// Inputs are the resolved inputs of the block.
	Inputs Value
	// State is the current state of the rotator, or nil.
	State Value
	// Login is the result of the login block that the rotator names, or nil.
	Login *Result
	// Credential holds the outputs of the credential to retire.
	Credential Value
	// Slot is the slot of the credential to retire.
	Slot int
}

// Rotator makes a new credential and retires an old one. A rotation keeps two
// credentials alive for the grace period, so that a run that read the old one
// can end. The server calls Rotate for one block only while it holds the
// rotation lease of that block.
type Rotator interface {
	// Adapter is the name of the adapter, for example "postgres".
	Adapter() string
	// Spec describes the inputs, the target inputs, the outputs and the
	// slots.
	Spec() RotatorSpec
	// Check validates the inputs of one rotator block at save. It calls no
	// network. profile.ErrInvalid names the bad input.
	Check(in Value) error
	// Rotate makes a new credential in the slot of the request, and returns
	// the new state. It never changes the credential of another slot. A
	// second call with the same rotation ID returns the credential of the
	// first call and makes no second credential. When the spec names
	// ServerMade outputs, it uses the credential of the request and makes no
	// other one. profile.ErrInvalid, ErrRemoteDenied, ErrRemoteNotFound,
	// ErrUnavailable (also for a deadline that ends) and ErrTooLarge. On an
	// error it returns a zero Rotation and does not change the request. The
	// message of an error holds no secret input, no credential and no byte
	// of an answer, and has at most MaxErrorBytes.
	Rotate(ctx context.Context, r RotateRequest) (Rotation, error)
	// Retire revokes the credential of an earlier rotation. A credential
	// that is already gone gives nil. profile.ErrInvalid, ErrRemoteDenied
	// and ErrUnavailable.
	Retire(ctx context.Context, r RetireRequest) error
}

// CheckRotatorSpec validates a rotator spec: the fields as CheckSpec does,
// each target names a plain input, each server-made output is a secret
// string output, the slots are 0 or MinSlots to MaxSlots, and at least one
// output is a secret.
func CheckRotatorSpec(s *RotatorSpec) error {
	if err := checkFields("input", s.Inputs); err != nil {
		return err
	}

	if err := checkFields("output", s.Outputs); err != nil {
		return err
	}

	if !slices.ContainsFunc(s.Outputs, func(f Field) bool { return f.Secret }) {
		return fmt.Errorf("%w: a rotator spec needs a secret output", profile.ErrInvalid)
	}

	if s.Slots != 0 && (s.Slots < MinSlots || s.Slots > MaxSlots) {
		return fmt.Errorf("%w: a rotator has 0 slots or %d to %d slots", profile.ErrInvalid, MinSlots, MaxSlots)
	}

	if err := checkNamed("target", s.Targets, s.Inputs, func(f *Field) bool { return !f.Secret }); err != nil {
		return err
	}

	return checkNamed("server-made output", s.ServerMade, s.Outputs,
		func(f *Field) bool { return f.Secret && f.Type == TypeString })
}

// checkNamed checks that each name of names is a field of fields that ok
// accepts, and that no name repeats.
func checkNamed(group string, names []string, fields []Field, ok func(*Field) bool) error {
	seen := make(map[string]bool, len(names))

	for _, name := range names {
		i := slices.IndexFunc(fields, func(f Field) bool { return f.Name == name })
		if i < 0 || !ok(&fields[i]) || seen[name] {
			return fmt.Errorf("%w: the %s %s is not a valid field of the spec", profile.ErrInvalid, group,
				safeName(name))
		}

		seen[name] = true
	}

	return nil
}

// CheckRotateRequest validates r against s before a call reaches the network:
// the inputs as CheckInputs does, the rotation ID, the slot, and the server-made
// credential. A rotator calls it first in Rotate. It returns
// profile.ErrInvalid, and the message never holds a value of r.
func CheckRotateRequest(s *RotatorSpec, r *RotateRequest) error {
	if err := checkCall(s, r.RotationID, r.Slot, r.Inputs, r.State); err != nil {
		return err
	}

	if len(s.ServerMade) == 0 {
		if r.Credential != nil {
			return fmt.Errorf("%w: the rotator makes its own credential, and the request holds one",
				profile.ErrInvalid)
		}

		return nil
	}

	if len(r.Credential) != len(s.ServerMade) {
		return fmt.Errorf("%w: the request needs exactly the server-made outputs %s", profile.ErrInvalid,
			strings.Join(s.ServerMade, ", "))
	}

	for _, name := range s.ServerMade {
		leaf, ok := r.Credential[name]
		if text, isText := leaf.Value.(string); !ok || !isText || text == "" || !leaf.Secret {
			return fmt.Errorf("%w: the server-made output %s is not a secret string", profile.ErrInvalid, name)
		}
	}

	return nil
}

// CheckRetireRequest validates r against s as CheckRotateRequest does, and
// checks that the credential holds only outputs of the spec.
func CheckRetireRequest(s *RotatorSpec, r *RetireRequest) error {
	if err := checkCall(s, r.RotationID, r.Slot, r.Inputs, r.State); err != nil {
		return err
	}

	if len(r.Credential) == 0 {
		return fmt.Errorf("%w: the request holds no credential to retire", profile.ErrInvalid)
	}

	if err := checkOutputs(&Spec{Inputs: nil, Outputs: s.Outputs, MintsTokens: false}, r.Credential); err != nil {
		return fmt.Errorf("%w: the credential to retire: %w", profile.ErrInvalid, err)
	}

	return nil
}

// checkCall checks the parts that a Rotate and a Retire share.
func checkCall(s *RotatorSpec, id string, slot int, in, state Value) error {
	if !ident.Valid(id, MaxRotationIDBytes) {
		return fmt.Errorf("%w: a rotation ID has 1 to %d bytes of letters, digits, '-', '_' and '.' only",
			profile.ErrInvalid, MaxRotationIDBytes)
	}

	if slot < 0 || slot >= max(s.Slots, 1) {
		return fmt.Errorf("%w: the slot is not 0 to %d", profile.ErrInvalid, max(s.Slots, 1)-1)
	}

	for name, leaf := range state {
		if checkName(name) != nil || CheckTree(leaf.Value) != nil {
			return fmt.Errorf("%w: the state holds a name or a value that is not valid", profile.ErrInvalid)
		}
	}

	return CheckInputs(&Spec{Inputs: s.Inputs, Outputs: nil, MintsTokens: false}, in)
}

// CheckRotation validates the result of Rotate for the request r: each output
// is an output of the spec with its secret mark and its type, each required
// output is present, each server-made output equals the one of the request,
// the state holds valid names and values, the size is at most MaxResultBytes,
// and the identity holds no secret output. It returns ErrAdapter or
// ErrTooLarge.
func CheckRotation(s *RotatorSpec, r *RotateRequest, rot *Rotation) error {
	if err := checkCredential(s, r, rot.Credential); err != nil {
		return err
	}

	for name, leaf := range rot.State {
		if checkName(name) != nil || CheckTree(leaf.Value) != nil {
			return fmt.Errorf("%w: the state holds a name or a value that is not valid", ErrAdapter)
		}
	}

	raw, err := json.Marshal([]Value{rot.Credential, rot.State})
	if err != nil {
		return fmt.Errorf("%w: the rotation does not encode", ErrAdapter)
	}

	if len(raw)+len(rot.Identity) > MaxResultBytes {
		return fmt.Errorf("%w: the rotation is above %d bytes", ErrTooLarge, MaxResultBytes)
	}

	for _, secret := range append(secretsOf(rot.Credential), secretsOf(rot.State)...) {
		if secret != "" && strings.Contains(rot.Identity, secret) {
			return fmt.Errorf("%w: the identity holds a secret", ErrAdapter)
		}
	}

	return nil
}

// checkCredential checks the outputs of a new credential against the spec
// and the server-made outputs of the request.
func checkCredential(s *RotatorSpec, r *RotateRequest, credential Value) error {
	if err := checkOutputs(&Spec{Inputs: nil, Outputs: s.Outputs, MintsTokens: false}, credential); err != nil {
		return err
	}

	for i := range s.Outputs {
		if _, ok := credential[s.Outputs[i].Name]; s.Outputs[i].Required && !ok {
			return fmt.Errorf("%w: the rotation has no output %s", ErrAdapter, s.Outputs[i].Name)
		}
	}

	for _, name := range s.ServerMade {
		got, want := credential[name], r.Credential[name]
		gotText, gotOK := got.Value.(string)
		wantText, wantOK := want.Value.(string)

		if !gotOK || !wantOK || gotText != wantText || !got.Secret {
			return fmt.Errorf("%w: the output %s is not the credential that the server made", ErrAdapter, name)
		}
	}

	return nil
}
