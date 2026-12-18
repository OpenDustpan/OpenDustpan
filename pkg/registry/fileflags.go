package registry

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
)

// ErrFileCorrupt reports a provider release that has a file which failed its
// integrity check on a download. The registry serves no file and no download
// document of such a release, and leaves it out of the version indexes.
var ErrFileCorrupt = errors.New("the release has a file that failed its integrity check")

// MaxFileFlagsBytes is the largest stored text of the file flags of one
// release. A release holds at most MaxArchives archives, a checksums file and
// a signature file, and each flag takes less than 72 bytes of JSON.
const MaxFileFlagsBytes = 8192

// FileRef names one file of a provider release by its SHA-256.
type FileRef struct {
	// Address is the address of the provider.
	Address Address
	// Version is the version of the release.
	Version string
	// SHA256 is the lowercase hex SHA-256 of the file.
	SHA256 string
}

// ValidateSHA256 returns ErrInvalid unless sum is a lowercase hex SHA-256.
func ValidateSHA256(sum string) error {
	if !sha256RE.MatchString(sum) {
		return fmt.Errorf("%w: sha256", ErrInvalid)
	}

	return nil
}

// DecodeFileFlags decodes the stored file flags of a release: a JSON object
// with one key for each SHA-256 that failed its integrity check. It returns
// the sums in order. It returns ErrInvalid for a text over MaxFileFlagsBytes,
// for a value that is not an object and for a key that is not a SHA-256, so
// that a row that another version or a restore wrote cannot add a hidden value.
func DecodeFileFlags(text string) ([]string, error) {
	if len(text) > MaxFileFlagsBytes {
		return nil, fmt.Errorf("%w: file flags over %d bytes", ErrInvalid, MaxFileFlagsBytes)
	}

	var flags map[string]json.RawMessage
	if err := json.Unmarshal([]byte(text), &flags); err != nil || flags == nil {
		return nil, fmt.Errorf("%w: file flags are not a JSON object", ErrInvalid)
	}

	out := make([]string, 0, len(flags))
	for sum := range flags {
		if err := ValidateSHA256(sum); err != nil {
			return nil, fmt.Errorf("file flag: %w", err)
		}

		out = append(out, sum)
	}

	slices.Sort(out)

	return out, nil
}
