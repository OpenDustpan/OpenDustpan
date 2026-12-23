package backup

import (
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
)

// The actions of the audit entries that a restore writes for the runners and
// the join tokens of the backup that it does not bring back as the backup
// holds them. The server acts on its own here. Each entry names one runner or
// one join token by its ID, never a key, a secret or a hash.
const (
	// ActionKeptRunnerRetired is the action of the entry of a runner that the
	// backup holds active and that the restore leaves retired.
	ActionKeptRunnerRetired = "restore:keep-runner-retired"
	// ActionKeptRunnerKey is the action of the entry of a runner that got
	// another key after the backup. The restore keeps the newer key.
	ActionKeptRunnerKey = "restore:keep-runner-key"
	// ActionKeptJoinTokenEnded is the action of the entry of a join token that
	// the backup holds open and that the restore leaves used or revoked.
	ActionKeptJoinTokenEnded = "restore:keep-join-token-ended" //nolint:gosec // An action name, not a credential.
)

// RunnerChanges is what a swap changed in the runners and the join tokens of
// the backup, for the answer of the restore. The data before the swap only
// takes access away: it never makes a runner or a join token active.
type RunnerChanges struct {
	// RetiredRunners is the count of the runners that the backup holds active
	// and that the swap left retired.
	RetiredRunners int64 `json:"retiredRunners"`
	// KeptRunnerKeys is the count of the runners that kept the key that they
	// got after the backup.
	KeptRunnerKeys int64 `json:"keptRunnerKeys"`
	// EndedJoinTokens is the count of the join tokens that the backup holds
	// open and that the swap left used or revoked.
	EndedJoinTokens int64 `json:"endedJoinTokens"`
	// ActiveRunners and OpenJoinTokens count the runners and the open join
	// tokens that a restore into an empty installation brought back as the
	// backup holds them. An empty installation cannot know which of them ended
	// after the backup. Both are zero for every other restore.
	ActiveRunners  int64 `json:"activeRunners"`
	OpenJoinTokens int64 `json:"openJoinTokens"`
}

// Empty reports whether the swap changed no runner and no join token, and
// brought back none that an operator must check.
func (c RunnerChanges) Empty() bool {
	return c == RunnerChanges{
		RetiredRunners: 0, KeptRunnerKeys: 0, EndedJoinTokens: 0, ActiveRunners: 0, OpenJoinTokens: 0,
	}
}

// valid reports whether no count is negative.
func (c RunnerChanges) valid() bool {
	return min(c.RetiredRunners, c.KeptRunnerKeys, c.EndedJoinTokens, c.ActiveRunners, c.OpenJoinTokens) >= 0
}

// RunnerChange is one runner or join token that a swap did not bring back as
// the backup holds it.
type RunnerChange struct {
	// Action is one of the actions of this file.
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
func (c RunnerChange) Entry(restore RestoreID, at time.Time) audit.Entry {
	name := "restore"
	if restore != "" {
		name += " " + restore.String()
	}

	entry := mfaRestoreEntry(at, c.Action, name+" "+c.text(), c.Reason)
	entry.ObjectID = c.ID

	return entry
}

// text returns the part of the object text of c after the name of the restore.
func (c RunnerChange) text() string {
	switch c.Action {
	case ActionKeptRunnerRetired:
		return "left runner " + c.ID + " of pool " + c.Pool + " retired"
	case ActionKeptRunnerKey:
		return "kept the newer key of runner " + c.ID + " of pool " + c.Pool
	default:
		return "left join token " + c.ID + " of pool " + c.Pool + " ended"
	}
}
