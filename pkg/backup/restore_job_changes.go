package backup

// JobChanges counts what the swap of a restore did with the jobs of the backup.
// The restore row holds it, so an operator reads it after the restore.
type JobChanges struct {
	// Canceled is the count of the jobs that the swap ended as canceled: their
	// change did not begin.
	Canceled int64 `json:"canceled"`
	// Failed is the count of the jobs that the swap ended as failed: their
	// change began, or a runner had them. The reason of each job says if its
	// result is not known.
	Failed int64 `json:"failed"`
	// LockedWorkspaces is the count of the workspaces that a restore keeps
	// locked after the swap, until a person examines them. It includes the
	// locks of earlier restores.
	LockedWorkspaces int64 `json:"lockedWorkspaces"`
}

// Ended returns the count of the jobs that the swap ended.
func (c JobChanges) Ended() int64 {
	return c.Canceled + c.Failed
}

// Empty reports whether the swap ended no job and no workspace stays locked.
func (c JobChanges) Empty() bool {
	return c == JobChanges{Canceled: 0, Failed: 0, LockedWorkspaces: 0}
}

// valid reports whether no count is negative.
func (c JobChanges) valid() bool {
	return min(c.Canceled, c.Failed, c.LockedWorkspaces) >= 0
}
