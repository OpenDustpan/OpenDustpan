package run

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"syscall"

	"opendustpan.org/opendustpan/pkg/launcher"
	"opendustpan.org/opendustpan/pkg/runner"
)

// The refusals of the step identity. Each message names what failed.
var (
	// ErrStepUserInvalid reports a step user with UID 0, GID 0, the UID of the
	// launcher or the GID of the launcher. It wraps launcher.ErrUsage.
	ErrStepUserInvalid = fmt.Errorf("%w: the step user is not valid", launcher.ErrUsage)
	// ErrStepUserCapability reports capability sets of the launcher that the
	// capability rule refuses.
	ErrStepUserCapability = errors.New("the capabilities of the launcher are not valid")
	// ErrStepUserWorkDir reports a work directory that the step user cannot
	// search and write.
	ErrStepUserWorkDir = errors.New("the step user cannot use the work directory")
	// ErrThreadCapabilities reports threads of the launcher that do not all have
	// the same capability sets.
	ErrThreadCapabilities = errors.New("the threads of the launcher do not have the same capabilities")
	// ErrVolumeMode reports a memory volume directory that is not a directory
	// with mode 0711 and the launcher user or user 0 as owner.
	ErrVolumeMode = errors.New("the memory volume directory has another mode or owner")
	// ErrStepOwner reports a directory that exists, or that has another owner,
	// mode or type after the step child made it.
	ErrStepOwner = errors.New("the directory of the step has another owner, mode or type")
	// ErrStepDirRemove reports a directory of a step that the launcher could
	// not remove.
	ErrStepDirRemove = errors.New("the directory of the step could not be removed")
	// ErrStepSignal reports a signal to a process group that failed for a
	// reason other than an empty group.
	ErrStepSignal = errors.New("the launcher could not signal the process group of the step")
	// ErrStepChild reports a step child that failed or did not end.
	ErrStepChild = errors.New("the step child failed")
	// ErrHelperSocket reports a helper socket that fails a check, or a bind
	// that gets EADDRINUSE.
	ErrHelperSocket = errors.New("the helper socket is not valid")
)

// childExe is the program that starts as the step child: the launcher itself.
const childExe = "/proc/self/exe"

// volumeMode is the mode of the memory volume directory with a step user:
// search for all, and no read for the group and for others.
const volumeMode fs.FileMode = 0o711

// stepIdentity is the checked user of the steps. Only newStepIdentity makes
// one. It holds the step user, or none for the launcher user.
type stepIdentity struct {
	user *launcher.StepUser
	self launcher.Owner
	// exe is the program that starts as the step child. Only a test changes it.
	exe string
}

// newStepIdentity checks the step user once, at the start of the launcher. It
// returns an identity of the launcher user for a nil u. self is the user and
// the group of the launcher, caps its capability sets, work the work
// directory and volume the memory volume directory, both read with Lstat.
//
// Each refusal is a sentinel of this package. ErrStepUserInvalid wraps
// launcher.ErrUsage, so its exit code is launcher.ExitUsage. The other
// refusals give launcher.ExitSandbox.
func newStepIdentity(
	u *launcher.StepUser, self launcher.Owner, caps runner.CapabilitySets, work, volume fs.FileInfo,
) (stepIdentity, error) {
	var step *runner.StepUser
	if u != nil {
		step = &runner.StepUser{UID: u.UID, GID: u.GID}
	}

	if u != nil {
		if err := checkStepUser(*u, self); err != nil {
			return stepIdentity{}, err
		}
	}

	// Defense in depth: cmd/dustpan-launcher empties the sets of a launcher
	// with no step user before it calls Run. This check does not rely on the
	// result of that drop: the sets are those of every thread, and a launcher
	// that still holds a capability starts no step.
	if err := runner.CheckLauncherCapabilities(caps, step); err != nil {
		return stepIdentity{}, fmt.Errorf("%w: %w", ErrStepUserCapability, err)
	}

	if u == nil {
		return stepIdentity{user: nil, self: self, exe: childExe}, nil
	}

	if err := checkStepUserDirs(*u, self, work, volume); err != nil {
		return stepIdentity{}, err
	}

	copied := *u

	return stepIdentity{user: &copied, self: self, exe: childExe}, nil
}

// checkStepUser refuses a step user that is user 0, group 0, the user of the
// launcher or the group of the launcher.
func checkStepUser(u launcher.StepUser, self launcher.Owner) error {
	switch {
	case u.UID == 0:
		return fmt.Errorf("%w: the step user must not be user 0", ErrStepUserInvalid)
	case u.GID == 0:
		return fmt.Errorf("%w: the step group must not be group 0", ErrStepUserInvalid)
	case u.UID > runner.MaxStepID || u.GID > runner.MaxStepID:
		return fmt.Errorf("%w: the step user or group is above %d", ErrStepUserInvalid, runner.MaxStepID)
	case u.UID == self.UID:
		return fmt.Errorf("%w: the step user must not be the user of the launcher (%d)", ErrStepUserInvalid, self.UID)
	case u.GID == self.GID:
		return fmt.Errorf("%w: the step group must not be the group of the launcher (%d)", ErrStepUserInvalid, self.GID)
	default:
		return nil
	}
}

// checkStepUserDirs checks the work directory and the memory volume directory
// for a step user.
func checkStepUserDirs(u launcher.StepUser, self launcher.Owner, work, volume fs.FileInfo) error {
	// Defense in depth: newStepIdentity and its caller refuse a failed Stat
	// before this call; this check stays so that a new caller cannot pass a
	// missing directory and skip the mode checks below.
	if work == nil {
		return fmt.Errorf("%w: the work directory is missing", ErrStepUserWorkDir)
	}

	if volume == nil {
		return fmt.Errorf("%w: the memory volume directory is missing", ErrVolumeMode)
	}

	if !searchAndWrite(work, u) {
		return fmt.Errorf("%w: give the user %d or its group %d the modes to search and write it",
			ErrStepUserWorkDir, u.UID, u.GID)
	}

	return checkVolume(volume, self)
}

// searchAndWrite reports whether the user u can search and write the
// directory that info describes, from its mode and owner.
func searchAndWrite(info fs.FileInfo, u launcher.StepUser) bool {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.IsDir() {
		return false
	}

	const searchAndWriteBits = 0o3

	perm := info.Mode().Perm()

	switch {
	case st.Uid == u.UID:
		perm >>= 6
	case st.Gid == u.GID:
		perm >>= 3
	default:
		// The bits of others are the low bits of perm already.
	}

	return perm&searchAndWriteBits == searchAndWriteBits
}

// checkVolume checks the memory volume directory: a directory, not a link,
// with mode 0711 and the launcher user or user 0 as owner. The owner is never
// the step user or a third user, because such an owner could change the mode.
func checkVolume(volume fs.FileInfo, self launcher.Owner) error {
	st, ok := volume.Sys().(*syscall.Stat_t)
	if !ok || !volume.IsDir() || volume.Mode().Type() != fs.ModeDir ||
		volume.Mode()&(fs.ModePerm|fs.ModeSetuid|fs.ModeSetgid|fs.ModeSticky) != volumeMode ||
		(st.Uid != self.UID && st.Uid != 0) {
		return fmt.Errorf("%w: use a directory with mode 0711 that the launcher user or user 0 owns", ErrVolumeMode)
	}

	return nil
}

// credential returns the credential of the step process: the step user and its
// group with an empty list of other groups. It is nil for the launcher user.
func (s stepIdentity) credential() *syscall.Credential {
	if s.user == nil {
		return nil
	}

	return &syscall.Credential{Uid: s.user.UID, Gid: s.user.GID, Groups: []uint32{}, NoSetGroups: false}
}

// hasStepUser reports whether the steps run as a step user.
func (s stepIdentity) hasStepUser() bool {
	return s.user != nil
}

// owner returns the user and the group of the processes of the steps.
func (s stepIdentity) owner() launcher.Owner {
	if s.user == nil {
		return s.self
	}

	return s.user.Owner()
}

// exitFor returns the exit code of the launcher for a refusal of the step
// identity.
func exitFor(err error) launcher.ExitCode {
	if errors.Is(err, launcher.ErrUsage) {
		return launcher.ExitUsage
	}

	return launcher.ExitSandbox
}

// runAs returns the user and the group of the steps for the step end, as raw
// JSON, or nil for the user of the launcher. The server needs it only for a
// session with a step user.
func (s stepIdentity) runAs() json.RawMessage {
	if s.user == nil {
		return nil
	}

	raw, err := json.Marshal(s.user)
	if err != nil {
		// A struct of two numbers always encodes; an error here sends no runAs,
		// and the server refuses the step end of a session with a step user.
		return nil
	}

	return raw
}

// credentialMatches reports whether cred is the credential of this identity:
// nil for the launcher user, and the step user and group with an empty list of
// other groups for a step user.
func (s stepIdentity) credentialMatches(cred *syscall.Credential) bool {
	want := s.credential()
	if want == nil || cred == nil {
		return want == nil && cred == nil
	}

	return cred.Uid == want.Uid && cred.Gid == want.Gid && len(cred.Groups) == 0 && !cred.NoSetGroups
}
