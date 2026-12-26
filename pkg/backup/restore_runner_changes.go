package backup

// The actions of the audit entries that a restore writes for the runners and
// the join tokens of the backup that it does not bring back as the backup
// holds them. The server acts on its own here. Each entry, except the one of
// ActionKeptRunnersActive, names one runner or one join token by its ID, never a key, a secret or a hash.
const (
	// ActionKeptRunnerRetired is the action of the entry of a runner that the
	// backup holds active and that the restore leaves retired.
	ActionKeptRunnerRetired = "restore:keep-runner-retired"
	// ActionKeptRunnerKey is the action of the entry of a runner whose
	// key in the data before the restore differs from the key in the backup. The
	// restore keeps the key from before it.
	ActionKeptRunnerKey = "restore:keep-runner-key"
	// ActionKeptRunnerDraining is the action of the entry of a runner that was
	// drained after the backup and that the restore leaves drained.
	ActionKeptRunnerDraining = "restore:keep-runner-draining"
	// ActionKeptJoinTokenEnded is the action of the entry of a join token that
	// the backup holds open and that the restore leaves used or revoked.
	ActionKeptJoinTokenEnded = "restore:keep-join-token-ended"
	// ActionKeptRunnersActive is the action of the one entry of a restore into
	// an empty installation that brought back active runners or open join
	// tokens. An operator must check them.
	ActionKeptRunnersActive = "restore:keep-runners-active"
)

// RunnerChanges is what a swap changed in the runners and the join tokens of
// the backup, for the answer of the restore. The data before the swap only
// takes access away: it never makes a runner or a join token active.
type RunnerChanges struct {
	// RetiredRunners is the count of the runners that the backup holds active
	// and that the swap left retired.
	RetiredRunners int64 `json:"retiredRunners"`
	// KeptRunnerKeys is the count of the runners that kept the key that they
	// had before the restore, which is not the key in the backup.
	KeptRunnerKeys int64 `json:"keptRunnerKeys"`
	// DrainingRunners is the count of the runners that were drained after the
	// backup and that the swap left drained.
	DrainingRunners int64 `json:"drainingRunners"`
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
		RetiredRunners: 0, KeptRunnerKeys: 0, DrainingRunners: 0, EndedJoinTokens: 0, ActiveRunners: 0,
		OpenJoinTokens: 0,
	}
}

// valid reports whether no count is negative.
func (c RunnerChanges) valid() bool {
	return min(
		c.RetiredRunners, c.KeptRunnerKeys, c.DrainingRunners, c.EndedJoinTokens, c.ActiveRunners, c.OpenJoinTokens,
	) >= 0
}
