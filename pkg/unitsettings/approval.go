package unitsettings

import (
	"fmt"
	"slices"
)

// ApprovedLocation is the code location that a unit may give its profiles to.
// The zero value is no approval: a job of a unit that a profile covers does not
// start.
type ApprovedLocation struct {
	// Connection is the ID of the effective Git host connection. A change of the
	// default connection of the namespace does not change it.
	Connection string
	// Repository is the repository of the code location.
	Repository string
}

// LocationOf returns the location that an approval names for the repository and
// its effective connection. A unit with no repository has no location.
func LocationOf(connection, repository string) ApprovedLocation {
	if repository == "" {
		return ApprovedLocation{Connection: "", Repository: ""}
	}

	return ApprovedLocation{Connection: connection, Repository: repository}
}

// String returns the text of the audit log.
func (l ApprovedLocation) String() string {
	switch {
	case l.Repository == "":
		return ""
	case l.Connection == "":
		return l.Repository
	default:
		return l.Repository + " through " + l.Connection
	}
}

// Validate returns an error that wraps ErrInvalid for a connection or a
// repository that settings could not name.
func (l ApprovedLocation) Validate() error {
	if l.Repository == "" && l.Connection != "" {
		return fmt.Errorf("%w: an approved location with a connection needs a repository", ErrInvalid)
	}

	return CodeLocation{Connection: l.Connection, Repository: l.Repository, Ref: "", Directory: ""}.validate()
}

// Approval lets a write set the approved location of the unit. The caller made
// it after it checked the actions of the person on each profile that covers the
// unit.
type Approval struct {
	// Location is the effective location after the write.
	Location ApprovedLocation
	// Attachments are the IDs of the profile attachments that covered the unit at
	// the check, in any order. The store refuses the write when others cover it.
	Attachments []string
}

// Approve returns the approved location after a write of s over old, which is
// nil for a unit with no record. held are the IDs of the attachments that cover
// the unit in the transaction of the write. A write with no approval keeps the
// old value, so a caller that skips the check gives no unit a new location.
//
// It returns ErrInvalid for an approval of another location than the one of s,
// and ErrConflict when the attachments are not the ones of the approval.
func Approve(old, s *Settings, held []string) (ApprovedLocation, error) {
	var kept ApprovedLocation
	if old != nil {
		kept = old.Approved
	}

	if s.Approval == nil {
		return kept, nil
	}

	l := s.Approval.Location
	if err := l.Validate(); err != nil {
		return kept, err
	}

	// An empty connection of s is the default connection of the namespace. The
	// caller read it, and the job start compares it again.
	named := s.CodeLocation.Connection
	if l.Repository != s.CodeLocation.Repository || (named != "" && l != LocationOf(named, l.Repository)) {
		return kept, fmt.Errorf("%w: the approval names another code location than the settings", ErrInvalid)
	}

	if !sameIDs(held, s.Approval.Attachments) {
		return kept, fmt.Errorf("%w: the profile attachments of the unit changed", ErrConflict)
	}

	return l, nil
}

func sameIDs(a, b []string) bool {
	return slices.Equal(slices.Sorted(slices.Values(a)), slices.Sorted(slices.Values(b)))
}
