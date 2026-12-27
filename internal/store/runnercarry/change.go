package runnercarry

import (
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/history"
)

// Change is one runner or join token that a swap did not bring back as the
// backup holds it, or the record of all that an empty installation got back
// active.
type Change struct {
	// Action is one of the actions backup.ActionKeptRunnerRetired,
	// backup.ActionKeptRunnerKey, backup.ActionKeptRunnerDraining and
	// backup.ActionKeptJoinTokenEnded, or backup.ActionKeptRunnersActive, which
	// names no single row.
	Action string
	// ID is the ID of the runner or of the join token, and Pool the ID of its
	// pool.
	ID, Pool string
	// Reason says why the restore made the change.
	Reason string
}

// Entry returns the audit entry of c for the swap of restore, at the time at,
// in the scope @server. The ID restore is empty for a swap that no restore
// operation started.
func (c Change) Entry(restore backup.RestoreID, at time.Time) audit.Entry {
	name := "restore"
	if restore != "" {
		name += " " + restore.String()
	}

	return audit.Entry{
		At:            at.UTC(),
		Namespace:     audit.ServerScope,
		Subject:       history.ServerSubject,
		IDPSubject:    "",
		TokenID:       "",
		Action:        c.Action,
		Object:        name + " " + c.text(),
		Version:       "",
		ValuePath:     "",
		ValueCount:    nil,
		Changes:       nil,
		SourceIP:      "",
		UserAgent:     "",
		Channel:       audit.ChannelAPI,
		Kind:          audit.KindChange,
		Outcome:       audit.OutcomeSuccess,
		RequestID:     "",
		ObjectID:      c.ID,
		PrevHash:      "",
		Hash:          "",
		Sequence:      0,
		FenceVersion:  0,
		PrincipalKind: "",
		JobID:         "",
		Reason:        c.Reason,
		Origin:        nil,
	}
}

// text returns the part of the object text of c after the name of the restore.
func (c Change) text() string {
	switch c.Action {
	case backup.ActionKeptRunnersActive:
		return "brought back runners or open join tokens active"
	case backup.ActionKeptRunnerRetired:
		return "left runner " + c.ID + " of pool " + c.Pool + " retired"
	case backup.ActionKeptRunnerKey:
		return "kept the key of runner " + c.ID + " of pool " + c.Pool + " from before the restore"
	case backup.ActionKeptRunnerDraining:
		return "left runner " + c.ID + " of pool " + c.Pool + " drained"
	default:
		return "left join token " + c.ID + " of pool " + c.Pool + " ended"
	}
}
