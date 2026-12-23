package session

import (
	"errors"
	"fmt"
	"strings"
)

// ErrBindingLost reports a provider ID of an LDAP directory that has no
// record, while a principal of the ID signed in before. The record was lost,
// so the server cannot know which directory the ID had.
var ErrBindingLost = errors.New("the record of the directory of a sign-in provider is lost")

// errBindingUnproved reports a lost record that a rebind refuses too: no
// principal of the ID came from an LDAP sign-in. It wraps ErrBindingLost.
var errBindingUnproved = fmt.Errorf("%w, and no principal of the ID came from an LDAP sign-in", ErrBindingLost)

// ErrProviderHasDirectory reports a provider ID with no record whose
// principals came from an LDAP sign-in, and a binding of another kind of
// provider. The other provider would take these people.
var ErrProviderHasDirectory = errors.New("the ID of the sign-in provider belongs to the people of an LDAP directory, " +
	"so use another ID")

// rebindProcedure is the end of each start error that a rebind solves. The
// server that refuses to start serves no route, so the text names each step.
const rebindProcedure = "POST /api/server/sign-in-providers/%s/rebind with the new URL and a reason, and " +
	"start with the new URL"

// bindingLostError is the refusal of a start for ErrBindingLost. Its text
// names the provider ID and the procedure.
type bindingLostError struct {
	id string
	// unproved is true when a rebind refuses the ID too.
	unproved bool
}

func (e bindingLostError) Error() string {
	if e.unproved {
		return fmt.Sprintf("the record of the directory URL of sign-in provider %q is lost, and no person of this "+
			"provider came from an LDAP sign-in, so a rebind cannot write the record: restore a backup that has the "+
			"record, or start with a new provider ID", e.id)
	}

	return fmt.Sprintf("the record of the directory URL of sign-in provider %q is lost, and people signed in with "+
		"this provider before, so start without the LDAP flags, call "+rebindProcedure, e.id, e.id)
}

// Unwrap returns ErrBindingLost.
func (bindingLostError) Unwrap() error { return ErrBindingLost }

// CheckFirstBinding decides whether a store may record binding for a provider
// ID that has no record. signedIn is the number of principals of the ID that a
// sign-in made or that signed in, and directory is the number of those that an
// LDAP sign-in made. It returns ErrBindingLost for the binding of a directory
// when signedIn is not zero: the ID had a directory, and its record is gone. It
// returns ErrProviderHasDirectory for any other binding when directory is not
// zero. A store calls it in the transaction that writes the record.
func CheckFirstBinding(binding string, signedIn, directory int64) error {
	if !strings.HasPrefix(binding, directoryBindingPrefix) {
		if directory != 0 {
			return fmt.Errorf("%w: %d principals", ErrProviderHasDirectory, directory)
		}

		return nil
	}

	switch {
	case signedIn == 0:
		return nil
	case directory == 0:
		return errBindingUnproved
	default:
		return fmt.Errorf("%w: %d principals signed in before", ErrBindingLost, signedIn)
	}
}

// DirectoryBinding returns the form in which a store records the directory
// URL url of an LDAP provider, or an error of NormalizeDirectoryURL.
func DirectoryBinding(url string) (string, error) {
	n, err := NormalizeDirectoryURL(url)
	if err != nil {
		return "", err
	}

	return directoryBindingPrefix + n, nil
}

// RecordedDirectory returns the directory URL of a recorded binding, in a form
// that is safe to show, and false for the binding of another kind of provider.
func RecordedDirectory(binding string) (string, bool) {
	return displayRecordedDirectory(binding), strings.HasPrefix(binding, directoryBindingPrefix)
}
