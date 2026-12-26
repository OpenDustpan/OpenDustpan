package selfservice

import (
	"fmt"

	"opendustpan.org/opendustpan/internal/jcs"
)

// CanonicalJSON returns the canonical form of the JSON value data, as
// jcs.Canonical gives it. So 1, 1.0 and 1e0 give 1. It returns ErrInvalid for
// data that is not one JSON value, and for a number that is not a finite
// double.
func CanonicalJSON(data []byte) ([]byte, error) {
	out, err := jcs.Canonical(data)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalid, err)
	}

	return out, nil
}
