package backup

import (
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/history"
)

// ActionEndedSessions is the action of the audit entry that a restore writes
// for the console sessions and the pending sign-ins that it ends. A restore
// ends all of them: the restored rows could hold a session that ended, or a
// sign-in request that was used, after the backup.
const ActionEndedSessions = "restore:end-sessions"

// EndedSessionsEntry returns the audit entry of the swap of restore, at the
// time at, in the scope @server. The swap ended sessions console sessions and
// deleted pending sign-in requests. The server acts on its own here. The entry
// names the counts, never a session ID, a person or a secret. The ID restore is
// empty for a swap that no restore operation started.
func EndedSessionsEntry(restore RestoreID, sessions, pending int64, at time.Time) audit.Entry {
	name := "restore"
	if restore != "" {
		name += " " + restore.String()
	}

	object := name + " ended " + countText(sessions, "console session") + " and " +
		countText(pending, "pending sign-in")

	return audit.Entry{
		At:            at.UTC(),
		Namespace:     audit.ServerScope,
		Subject:       history.ServerSubject,
		IDPSubject:    "",
		TokenID:       "",
		Action:        ActionEndedSessions,
		Object:        object,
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
		ObjectID:      "",
		PrevHash:      "",
		Hash:          "",
		Sequence:      0,
		FenceVersion:  0,
		PrincipalKind: "",
		JobID:         "",
		Reason:        "",
		Origin:        nil,
	}
}
