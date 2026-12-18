// Package instance names one server process. Each start makes a new instance
// ID. The server logs it once and uses it as the subject of the audit entries
// that the process writes on its own: the start entry and the entry of a
// reload of the configuration file (ADR 63 decisions 9 and 10). The leases and
// the claims of the process hold the instance ID too, so two live processes
// never share a holder.
//
// An operator can also give a process a stable instance name. The version row
// of the process then uses the name in place of the instance ID, so a process
// that starts again after a crash replaces its own row and leaves no stale
// row. The leases and the claims keep the instance ID of each start.
package instance

import (
	"errors"
	"fmt"
	"strings"

	"opendustpan.org/opendustpan/internal/ident"
)

// Prefix starts every instance ID.
const Prefix = "ins-"

// MaxNameLength is the longest instance name, in bytes. It is the longest ID
// of an instance version row.
const MaxNameLength = 64

// ErrInvalidName reports an instance name that is not allowed.
var ErrInvalidName = errors.New("invalid instance name")

// NewID answers a new instance ID: Prefix and 20 random lowercase base32
// characters, as the other opaque IDs. It never uses the hostname: a
// hostname changes, and two instances can have the same one.
func NewID() string {
	return ident.NewID(Prefix)
}

// CheckName returns an error that wraps ErrInvalidName when name is not an
// allowed instance name. A name has 1 to MaxNameLength characters: lowercase
// letters, digits, dot and dash. It starts and ends with a letter or a digit,
// as a Kubernetes pod name does. It does not start with Prefix, so a name and
// an instance ID that the server makes are never equal. The check is an
// allowlist: it refuses a value and never changes it.
func CheckName(name string) error {
	if name == "" || len(name) > MaxNameLength {
		return fmt.Errorf("%w: the name must have 1 to %d characters", ErrInvalidName, MaxNameLength)
	}

	for _, r := range name {
		if !nameChar(r) {
			return fmt.Errorf("%w: the name has a character outside lowercase letters, digits, dot and dash",
				ErrInvalidName)
		}
	}

	if !alnum(rune(name[0])) || !alnum(rune(name[len(name)-1])) {
		return fmt.Errorf("%w: the name must start and end with a lowercase letter or a digit", ErrInvalidName)
	}

	if strings.HasPrefix(name, Prefix) {
		return fmt.Errorf("%w: the name must not start with %s, the prefix of a server-made instance ID",
			ErrInvalidName, Prefix)
	}

	return nil
}

func nameChar(r rune) bool {
	return alnum(r) || r == '-' || r == '.'
}

func alnum(r rune) bool {
	return (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9')
}
