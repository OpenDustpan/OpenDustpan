package session

import (
	"errors"
	"fmt"
	"strings"
)

// ErrBindingLost reports a provider ID whose binding record is missing.
// The server cannot tell which identity source the ID had.
var ErrBindingLost = errors.New("the binding record of a sign-in provider is lost")

// errBindingUnproved reports a lost record that a rebind refuses too: the
// principals of the ID do not show that it had a directory. It wraps
// ErrBindingLost.
var errBindingUnproved = fmt.Errorf("%w, and the principals of the ID do not all come from an LDAP sign-in",
	ErrBindingLost)

// ErrProviderHasPeople reports a provider ID with no record whose principals
// signed in before, and a binding that is not a directory. The record was lost,
// or an account with the prefix of the ID signed in with a passkey. The new
// provider would take these people.
var ErrProviderHasPeople = errors.New("accounts with the prefix of this ID of a sign-in provider signed in before, " +
	"and the ID has no record of a provider, so use another ID, or restore a backup if the record was lost")

// rebindProcedure is the end of the start error of another directory URL. The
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
		return fmt.Sprintf(
			"sign-in provider %q has no record of a directory URL, and accounts with the prefix of this ID "+
				"signed in before that do not all come from an LDAP sign-in, so a rebind cannot write the record: start with a "+
				"new provider ID, or restore a backup if the record was lost",
			e.id,
		)
	}

	return fmt.Sprintf("the record of the directory URL of sign-in provider %q is lost, and people signed in with "+
		"this provider before, so start without the LDAP flags, call POST /api/server/sign-in-providers/%s/rebind with "+
		"the new URL, the subject attribute that the provider had and a reason, and start with the new URL", e.id, e.id)
}

// Unwrap returns ErrBindingLost.
func (bindingLostError) Unwrap() error { return ErrBindingLost }

// CheckFirstBinding decides whether a store may record binding for a provider
// ID that has no record and that has people. Each provider gets its record
// before its first sign-in. So a principal that signed in shows that the record
// was lost, or that a break-glass account with the prefix of the ID signed in
// with a passkey. Both are refused: the provider would take these accounts.
// signedIn is the number of principals that a sign-in made or that
// signed in, directory is the number that an LDAP sign-in made, and other is the
// number that came from another kind of provider. It returns ErrBindingLost for
// the binding of a directory, and ErrProviderHasPeople for any other binding. A store calls it in the
// transaction that writes the record.
func CheckFirstBinding(binding string, signedIn, directory, other int64) error {
	switch {
	case signedIn == 0 && directory == 0 && other == 0:
		return nil
	case !strings.HasPrefix(binding, directoryBindingPrefix):
		return fmt.Errorf("%w: %d principals", ErrProviderHasPeople, signedIn)
	case directory == 0 || other != 0:
		return errBindingUnproved
	default:
		return fmt.Errorf("%w: %d principals signed in before", ErrBindingLost, signedIn)
	}
}

// ErrDirectorySubject reports a subject attribute of an LDAP provider that is
// not on the list.
var ErrDirectorySubject = errors.New("the subject attribute of an LDAP provider must be entryUUID or objectGUID")

// subjectMark separates the directory URL and the subject attribute in a
// recorded binding. No recorded URL holds it.
const subjectMark = "#"

// ValidDirectorySubject reports whether name is the exact name of an attribute
// that a directory sets once for a person and never changes: entryUUID or
// objectGUID.
func ValidDirectorySubject(name string) bool {
	return name == "entryUUID" || name == "objectGUID"
}

// DirectoryBinding returns the form in which a store records the directory
// URL url and the subject attribute subject of an LDAP provider. It returns an
// error of NormalizeDirectoryURL, or ErrDirectorySubject.
func DirectoryBinding(url, subject string) (string, error) {
	n, err := NormalizeDirectoryURL(url)
	if err != nil {
		return "", err
	}

	if !ValidDirectorySubject(subject) {
		return "", ErrDirectorySubject
	}

	return directoryBindingPrefix + n + subjectMark + subject, nil
}

// RecordedDirectorySubject returns the subject attribute of a recorded binding,
// or an empty text for a binding with none and for one that is not valid.
func RecordedDirectorySubject(binding string) string {
	rest, ok := strings.CutPrefix(binding, directoryBindingPrefix)
	_, subject, found := strings.Cut(rest, subjectMark)

	if !ok || !found || !ValidDirectorySubject(subject) {
		return ""
	}

	return subject
}

// RecordedDirectory returns the directory URL of a recorded binding, in a form
// that is safe to show, and false for the binding of another kind of provider.
func RecordedDirectory(binding string) (string, bool) {
	return displayRecordedDirectory(binding), strings.HasPrefix(binding, directoryBindingPrefix)
}

// DirectoryRecord returns the record of the directory URL url, in the form of
// NormalizeDirectoryURL, with no subject attribute.
func DirectoryRecord(url string) string { return directoryBindingPrefix + url }

// DirectoryRecordPrefix returns the start of each record of the directory URL url
// with a subject attribute.
func DirectoryRecordPrefix(url string) string { return DirectoryRecord(url) + subjectMark }
