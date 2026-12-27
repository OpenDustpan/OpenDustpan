package selfservicestore

import (
	"fmt"

	"opendustpan.org/opendustpan/internal/selfservice"
)

// StagedRequest is a request of a staged backup with the rows that it refers
// to. A reference is nil when the backup does not have its row.
type StagedRequest struct {
	Namespace *string
	// Last is the number of the last revision.
	Last *int64
	// Applied is the state of the applied revision.
	Applied *string
	// Unit is the number of the revision that has the unit.
	Unit *int64
	Row  RequestRow
}

// Check reports whether the store can serve the request after the restore.
// Otherwise it returns ErrCorruptRequest.
func (s *StagedRequest) Check() error {
	if s.Namespace == nil || s.Last == nil {
		return fmt.Errorf("%w: request %q has no namespace or no last revision", ErrCorruptRequest, s.Row.ID)
	}

	if s.Row.AppliedRevision != 0 && (s.Applied == nil || *s.Applied != string(selfservice.StateApplied)) {
		return fmt.Errorf("%w: revision %d of request %q is not applied",
			ErrCorruptRequest, s.Row.AppliedRevision, s.Row.ID)
	}

	if s.Row.UnitRevision != 0 && s.Unit == nil {
		return fmt.Errorf("%w: revision %d of request %q has the unit and is not there",
			ErrCorruptRequest, s.Row.UnitRevision, s.Row.ID)
	}

	s.Row.Namespace = *s.Namespace
	_, err := Request(&s.Row)

	return err
}

// StagedRevision is a revision of a staged backup with the rows that it refers
// to. A reference is nil when the backup does not have its row.
type StagedRevision struct {
	Namespace   *string
	Blueprint   *string
	Name        *string
	Reservation *string
	// Last is the number of the last revision of the request.
	Last *int64
	// Version is the number of the blueprint version.
	Version *int64
	Row     RevisionRow
}

// Check reports whether the store can serve the revision after the restore.
// Otherwise it returns ErrCorruptRequest.
func (s *StagedRevision) Check() error {
	switch {
	case s.Namespace == nil || s.Blueprint == nil || s.Name == nil || s.Last == nil:
		return s.corrupt("has no request")
	case s.Row.Number > *s.Last:
		return s.corrupt("is after the last revision")
	case s.Version == nil:
		return s.corrupt("has no blueprint version")
	case s.Row.ReservationID != "" && s.Reservation == nil:
		return s.corrupt("has no reservation")
	default:
	}

	s.Row.Namespace, s.Row.Blueprint, s.Row.Name = *s.Namespace, *s.Blueprint, *s.Name
	_, err := Revision(&s.Row)

	return err
}

func (s *StagedRevision) corrupt(why string) error {
	return fmt.Errorf("%w: revision %d of request %q %s", ErrCorruptRequest, s.Row.Number, s.Row.RequestID, why)
}
