package backup

import (
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/history"
	"opendustpan.org/opendustpan/pkg/identity"
)

// End is how a backup ended. The state follows from Failure, so no caller can
// end a backup as failed and leave out why.
type End struct {
	// EndedAt is the end time.
	EndedAt time.Time
	// Failure is why the backup failed. The zero value is a backup that
	// succeeded.
	Failure Failure
	// Attempt is the attempt of the manifest that the caller checked. A failed
	// backup has none.
	Attempt string
}

// State returns StateFailed for an end with a failure, and StateSucceeded for
// any other end.
func (e End) State() State {
	if e.Failure.cause != "" {
		return StateFailed
	}

	return StateSucceeded
}

// FailedEntry returns the audit entry of the backup id that ended at with
// failure. A store appends it in the transaction that ends the row. The
// subject is the server: a backup ends in a worker, with no request. The entry
// has the cause and not the text, because the text can name a unit of a
// namespace.
func FailedEntry(id ID, at time.Time, failure Failure) audit.Entry {
	return audit.Entry{
		At:            at.UTC(),
		Namespace:     audit.ServerScope,
		Subject:       history.ServerSubject,
		IDPSubject:    "",
		TokenID:       "",
		Action:        string(identity.ActionServerBackup),
		Object:        "backup " + id.String(),
		Version:       "",
		ValuePath:     "",
		ValueCount:    nil,
		Changes:       nil,
		SourceIP:      "",
		UserAgent:     "",
		Channel:       audit.ChannelAPI,
		Kind:          audit.KindChange,
		Outcome:       audit.OutcomeFailure,
		RequestID:     "",
		ObjectID:      "",
		PrevHash:      "",
		Hash:          "",
		Sequence:      0,
		FenceVersion:  0,
		Reason:        "cause " + string(failure.cause),
		PrincipalKind: "",
		JobID:         "",
		Origin:        nil,
	}
}
