package registrystore

import (
	"fmt"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/registry"
)

// Publishing is a release that passed the checks before the transaction of its
// publish, with the text of its two JSON columns.
type Publishing struct {
	Release     registry.Release
	Hold        registry.BlobHold
	Archives    string
	StoredFiles string
}

// CheckPublish checks the arguments of a publish and encodes its columns.
func CheckPublish(
	rel registry.Release, hold registry.BlobHold, fence namespace.Fence, e audit.Entry,
) (Publishing, error) {
	if rel.State != registry.Published {
		return Publishing{}, fmt.Errorf("%w: initial release state", registry.ErrInvalid)
	}
	if err := rel.Validate(); err != nil {
		return Publishing{}, fmt.Errorf("publish registry release: %w", err)
	}

	// Defense in depth: the fence check below compares the namespace of the
	// fence with the namespace row. This check stays so that a release of one
	// namespace cannot be written under the fence of another namespace, whatever
	// the audit entry says. It does not rely on the service.
	if rel.Address.Namespace != fence.Namespace {
		return Publishing{}, fmt.Errorf("%w: release names %q, fence names %q",
			namespace.ErrFenced, rel.Address.Namespace, fence.Namespace)
	}

	archives, err := EncodeArchives(rel.Archives)
	if err != nil {
		return Publishing{}, err
	}

	storedFiles, err := EncodeFiles(rel.Files)
	if err != nil {
		return Publishing{}, err
	}

	// The entry is checked first, as the audited transactions of the other
	// stores do, so that an invalid entry answers the same error whatever the
	// fence or the content says.
	if err = e.Validate(); err != nil {
		return Publishing{}, fmt.Errorf("audit entry: %w", err)
	}

	if e.Namespace != fence.Namespace {
		return Publishing{}, fmt.Errorf("%w: entry names %q, fence names %q",
			audit.ErrInvalidEntry, e.Namespace, fence.Namespace)
	}

	return Publishing{Release: rel, Hold: hold, Archives: archives, StoredFiles: storedFiles}, nil
}
