package backup

import (
	"errors"
	"fmt"
	"slices"
)

// ErrRegistryFilesTooLarge reports a backup with a registry file above
// MaxRegistryFileBytes, the limit that a restore applies. The backup writes no
// manifest, so no backup exists that a restore must refuse. A
// *RegistryFilesTooLargeError matches it.
var ErrRegistryFilesTooLarge = errors.New("a registry file is above the limit of a restore")

// RegistryFilesTooLargeError carries the facts of ErrRegistryFilesTooLarge:
// the release and the version of the file, its size and the limit.
type RegistryFilesTooLargeError struct {
	Release string
	Version string
	// Size is the size of the file in bytes.
	Size int64
	// Max is the limit that the file passed, in bytes.
	Max int64
}

// Error returns the text of the refusal. It names the release, the version,
// the size and the limit.
func (e *RegistryFilesTooLargeError) Error() string {
	return fmt.Sprintf(
		"The registry file of release %q version %q is %d bytes, above the limit of %d bytes for one file. "+
			"A restore refuses such a file, so the backup wrote no manifest.",
		e.Release, e.Version, e.Size, e.Max,
	)
}

// Is reports whether target is ErrRegistryFilesTooLarge.
func (e *RegistryFilesTooLargeError) Is(target error) bool {
	return target == ErrRegistryFilesTooLarge
}

// CheckRegistryFile refuses one registry file of size bytes at backup. It
// returns a *RegistryFilesTooLargeError for a size above the limit that a
// restore applies, and an error that wraps ErrCorrupt for a negative size.
// The restore applies the same constant, so a backup that passes here is not
// refused for its registry files. The sum of the files has no limit.
func CheckRegistryFile(release, version string, size int64) error {
	if size < 0 {
		return fmt.Errorf(
			"registry file of release %q version %q has the size %d: %w", release, version, size, ErrCorrupt,
		)
	}

	if size > MaxRegistryFileBytes {
		return &RegistryFilesTooLargeError{Release: release, Version: version, Size: size, Max: MaxRegistryFileBytes}
	}

	return nil
}

// CheckRegistryFileLimits refuses the registry files of a backup that a
// restore refuses. files holds the entries of each namespace, one for each
// content hash. The service calls it before it copies a blob and before it
// writes the manifest.
//
// Defense in depth: the store collector checks each file when it reads the
// release rows. This check stays so that a store that does not check, or a
// later caller, cannot write a manifest that no restore accepts. It does not
// rely on the collector.
func CheckRegistryFileLimits(files map[string][]RegistryFileEntry) error {
	namespaces := make([]string, 0, len(files))
	for id := range files {
		namespaces = append(namespaces, id)
	}

	slices.Sort(namespaces)

	for _, id := range namespaces {
		for _, e := range files[id] {
			if err := CheckRegistryFile(e.Release, e.Version, e.Size); err != nil {
				return err
			}
		}
	}

	return nil
}
