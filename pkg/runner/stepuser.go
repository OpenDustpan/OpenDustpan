package runner

// StepUser is the user and the group that the steps of a phase run as, when
// they run as a user other than the user of the launcher. The launcher sends
// it in the session request. A session with no step user has a nil *StepUser.
type StepUser struct {
	// UID is the user ID of the steps. It is not 0, and it is not the user ID
	// of the launcher.
	UID uint32 `json:"uid"`
	// GID is the group ID of the steps. It is not 0, and it is not the group ID
	// of the launcher.
	GID uint32 `json:"gid"`
}

// MaxStepID is the largest user ID or group ID of a step user. The kernel
// reads 4294967295 as "no change" in the calls that set an ID, so no ID of a
// step user is that value.
const MaxStepID = 1<<32 - 2
