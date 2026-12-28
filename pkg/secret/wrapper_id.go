package secret

import (
	"errors"
	"fmt"
	"strconv"
)

// MaxWrapperIDBytes bounds the ID of a key-encryption key.
const MaxWrapperIDBytes = 256

// ErrInvalidWrapperID reports an ID of a key-encryption key that is not 1 to
// MaxWrapperIDBytes printable ASCII characters, or that holds a space or a
// comma.
var ErrInvalidWrapperID = errors.New("the ID of a key-encryption key is not valid: " +
	"use 1 to 256 printable ASCII characters and no space or comma")

// CheckWrapperID returns nil when id has the form that Wrapper.ID needs, else
// an error that wraps ErrInvalidWrapperID. The error holds the start of the ID
// only, so its length has a bound for each input.
func CheckWrapperID(id string) error {
	if id == "" || len(id) > MaxWrapperIDBytes {
		return fmt.Errorf("%w: %s has %d bytes", ErrInvalidWrapperID, quoteWrapperID(id), len(id))
	}

	for i := range len(id) {
		if c := id[i]; c <= ' ' || c > '~' || c == ',' {
			return fmt.Errorf("%w: %s", ErrInvalidWrapperID, quoteWrapperID(id))
		}
	}

	return nil
}

// quoteWrapperID returns the start of id, quoted, for an error text.
func quoteWrapperID(id string) string {
	const shown = 64

	if len(id) > shown {
		return strconv.Quote(id[:shown]) + "..."
	}

	return strconv.Quote(id)
}
