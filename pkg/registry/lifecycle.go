package registry

import (
	"errors"
	"fmt"
	"strings"

	"opendustpan.org/opendustpan/pkg/audit"
)

// State is the life cycle of one release. Its zero value is Published.
type State uint8

// The states are ordered by the allowed direction of a move (ADR 419).
const (
	Published State = iota
	Deprecated
	Retracted
	Revoked
)

// ErrRevoked reports a blocked download or a move out of the terminal state.
var ErrRevoked = errors.New("the version is revoked")

// ErrYankUnsupported reports a yank (a move to Retracted) of a provider or a
// module version. OpenTofu reads the version list before each download, so a
// pinned version does not survive a yank. Deprecate or revoke the version.
var ErrYankUnsupported = errors.New("a provider or a module version cannot be yanked: deprecate or revoke it")

// ErrReverseMove reports a move to an earlier state. It wraps ErrInvalid, so a
// caller that checks for ErrInvalid also refuses it.
var ErrReverseMove = fmt.Errorf("%w: release state cannot move backwards", ErrInvalid)

// String returns the API and storage name.
func (s State) String() string {
	switch s {
	case Published:
		return "published"
	case Deprecated:
		return "deprecated"
	case Retracted:
		return "retracted"
	case Revoked:
		return "revoked"
	default:
		return "unknown"
	}
}

// ParseState rejects unknown values, including an empty field.
func ParseState(raw string) (State, error) {
	for s := Published; s <= Revoked; s++ {
		if raw == s.String() {
			return s, nil
		}
	}
	return Published, fmt.Errorf("%w: release state", ErrInvalid)
}

// Indexed reports whether clients may select this version.
func (s State) Indexed() bool { return s == Published || s == Deprecated }

// Transition checks the move and returns its audit entry. The store calls it
// under the write lock and skips both writes when changed is false.
func (s State) Transition(to State, e audit.Entry) (audit.Entry, bool, error) {
	if s > Revoked || to < Deprecated || to > Revoked || strings.TrimSpace(e.Reason) == "" {
		return e, false, fmt.Errorf("%w: release state or reason", ErrInvalid)
	}
	if err := audit.ValidateReason(e.Reason); err != nil {
		return e, false, fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	if s == to {
		return e, false, nil
	}
	if s == Revoked {
		return e, false, ErrRevoked
	}
	if to < s {
		return e, false, ErrReverseMove
	}
	old := s.String()
	e.Changes = []audit.Change{{Key: "registry.state", Old: &old, New: to.String(), Layer: "", TakesEffect: ""}}
	return e, true, nil
}

// Move identifies the version and the state requested by its administrator.
type Move struct {
	Address Address
	Version string
	Target  State
}

// Validate checks the release identity and target before the store reads a row.
func (m Move) Validate() error {
	if err := m.Address.Validate(); err != nil {
		return fmt.Errorf("move release: %w", err)
	}
	if err := ValidateVersion(m.Version); err != nil {
		return fmt.Errorf("move release: %w", err)
	}
	if m.Target < Deprecated || m.Target > Revoked {
		return fmt.Errorf("%w: release state", ErrInvalid)
	}
	return nil
}

// CheckTarget checks the target state against the states that the kind of
// the address allows. A provider and a module allow Deprecated and Revoked:
// a move to Retracted returns ErrYankUnsupported. A plugin allows Deprecated,
// Retracted and Revoked. Every other kind or target returns ErrInvalid (fail
// closed).
func (m Move) CheckTarget() error {
	switch m.Address.Kind {
	case KindProvider, KindModule:
		if m.Target == Retracted {
			return ErrYankUnsupported
		}

		if m.Target == Deprecated || m.Target == Revoked {
			return nil
		}
	case KindPlugin:
		if m.Target >= Deprecated && m.Target <= Revoked {
			return nil
		}
	default:
	}

	return fmt.Errorf("%w: release kind or state", ErrInvalid)
}
