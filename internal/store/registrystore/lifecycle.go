package registrystore

import (
	"fmt"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/registry"
)

// CheckMove binds the release and its audit entry to the fenced namespace.
func CheckMove(move registry.Move, fence namespace.Fence, e audit.Entry) error {
	if err := move.Validate(); err != nil {
		return fmt.Errorf("validate move: %w", err)
	}
	// Defense in depth: the HTTP handler and the service refuse a target that
	// the kind does not allow, for example a yank of a provider. This check
	// stays so that a new caller of the store cannot write that state. It does
	// not rely on the handler or on the service.
	if err := move.CheckTarget(); err != nil {
		return fmt.Errorf("check move target: %w", err)
	}
	if move.Address.Namespace != fence.Namespace {
		return namespace.ErrFenced
	}
	if e.Namespace != fence.Namespace {
		return audit.ErrInvalidEntry
	}
	if err := e.Validate(); err != nil {
		return fmt.Errorf("audit entry: %w", err)
	}
	return nil
}
