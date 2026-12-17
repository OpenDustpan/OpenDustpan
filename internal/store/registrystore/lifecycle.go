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
