package backup

import (
	"fmt"

	"opendustpan.org/opendustpan/pkg/secret"
)

// MaxWrapperIDs bounds the key-encryption keys that one backup names. The list
// has one ID for each key-encryption key and not one for each item key, so a
// backup of any size names one ID, or two when an earlier key wrapped some of
// its records. The bound is far above that number.
const MaxWrapperIDs = 1000

// checkWrapperIDs refuses a list of key-encryption key IDs that has more than
// MaxWrapperIDs entries, an ID of another form than a server uses, or an ID two
// times. It changes nothing in the list. The writer of a backup and each reader
// use this one function, so no backup that the server makes is refused later.
func checkWrapperIDs(ids []string) error {
	if len(ids) > MaxWrapperIDs {
		return fmt.Errorf("%d key-encryption keys, more than the limit of %d: %w", len(ids), MaxWrapperIDs, ErrCorrupt)
	}

	seen := make(map[string]struct{}, len(ids))

	for _, id := range ids {
		if err := secret.CheckWrapperID(id); err != nil {
			return fmt.Errorf("%w: %w", err, ErrCorrupt)
		}

		if _, repeated := seen[id]; repeated {
			return fmt.Errorf("the key-encryption key %q is named two times: %w", id, ErrCorrupt)
		}

		seen[id] = struct{}{}
	}

	return nil
}
