package registrystore

import (
	"fmt"
	"slices"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/registry"
)

// CheckProviderRef checks the address and the version of a provider release
// before a store reads or writes its file flags.
func CheckProviderRef(addr registry.Address, version string) error {
	if addr.Kind != registry.KindProvider || addr.Validate() != nil || registry.ValidateVersion(version) != nil {
		return fmt.Errorf("%w: provider address or version", registry.ErrInvalid)
	}

	return nil
}

// CheckFlag binds a file flag and its audit entry to the fenced namespace.
func CheckFlag(ref registry.FileRef, fence namespace.Fence, e audit.Entry) error {
	if err := CheckProviderRef(ref.Address, ref.Version); err != nil {
		return err
	}
	// Defense in depth: the service flags only the SHA-256 of a file that it
	// found in the release, and the store checks the membership in the
	// transaction, and the queries take the sum as a JSON key and never as a
	// path. This allowlist stays so that no other text reaches the SQL. It
	// does not rely on the service, the membership check or the query.
	if err := registry.ValidateSHA256(ref.SHA256); err != nil {
		return fmt.Errorf("flag provider file: %w", err)
	}
	if ref.Address.Namespace != fence.Namespace {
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

// CheckFlagMember returns registry.ErrNotFound unless rel is the release of
// ref and holds the file of ref.
func CheckFlagMember(rel registry.Release, ref registry.FileRef) error {
	// Defense in depth: the service flags a file that it found in the release
	// it read. This check runs again in the transaction of the write, so that
	// a caller cannot flag a file of another release. It does not rely on the
	// service.
	if rel.Address != ref.Address || rel.Version != ref.Version || !slices.Contains(rel.FileHashes(), ref.SHA256) {
		return registry.ErrNotFound
	}

	return nil
}
