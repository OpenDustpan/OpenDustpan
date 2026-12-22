package profile

import (
	"errors"
	"fmt"
	"slices"
)

// CheckRestoreReads checks the reads of the newest revision of a deleted
// profile before a restore brings the profile back. doc is the document of
// that revision, reads are the IDs of the reads that the store holds for it,
// and live returns the ID of the live profile with a name, or ErrNotFound.
//
// Each read of the document must name a live profile whose ID is in reads.
// A purge of a profile that the document reads removes its read from the
// store, and a new profile can take its name. The document reads by name, so
// each case would let the restored profile read a profile that nobody
// checked. It returns ErrConflict that names the read, ErrInvalid for a
// document that does not parse, or the error of live.
func CheckRestoreReads(doc []byte, reads []ID, live func(Name) (ID, error)) error {
	d, err := ParseDocument(doc)
	if err != nil {
		return fmt.Errorf("stored newest revision: %w", err)
	}

	refs, err := d.references()
	if err != nil {
		return fmt.Errorf("stored newest revision: %w", err)
	}

	for _, ref := range refs {
		id, liveErr := live(ref.Name)
		if errors.Is(liveErr, ErrNotFound) {
			return fmt.Errorf("%w: the profile reads %s, which is not live: restore it first",
				ErrConflict, ref.Name)
		}

		if liveErr != nil {
			return liveErr
		}

		if !slices.Contains(reads, id) {
			return fmt.Errorf("%w: the profile reads %s, and the live profile %s with that name is not the "+
				"profile that it read: the profile that it read was purged", ErrConflict, ref.Name, id)
		}
	}

	return nil
}
