package run

import (
	"errors"
	"io/fs"
	"syscall"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/launcher"
	"opendustpan.org/opendustpan/pkg/runner"
)

// fakeInfo is a fs.FileInfo with an owner.
type fakeInfo struct {
	mode fs.FileMode
	uid  uint32
	gid  uint32
}

func (fakeInfo) Name() string        { return "d" }
func (fakeInfo) Size() int64         { return 0 }
func (f fakeInfo) Mode() fs.FileMode { return f.mode }
func (fakeInfo) ModTime() time.Time  { return time.Time{} }
func (f fakeInfo) IsDir() bool       { return f.mode.IsDir() }
func (f fakeInfo) Sys() any {
	st := new(syscall.Stat_t)
	st.Uid, st.Gid = f.uid, f.gid

	return st
}

// dir returns the info of a directory with mode perm and an owner.
func dir(perm fs.FileMode, uid uint32) fakeInfo {
	return fakeInfo{mode: fs.ModeDir | perm, uid: uid, gid: launcherGID}
}

const (
	launcherUID = 2000
	launcherGID = 2000
	stepUID     = 3000
	stepGID     = 3000
)

// stepCaps are the capability sets of a launcher that has a step user.
func stepCaps() runner.CapabilitySets {
	return runner.StepUserCapabilities()
}

// TestNewStepIdentityRefuses checks each guard of newStepIdentity with its own
// row. Each row calls the function straight and expects its sentinel.
//
// Removal test: remove a guard, and its row returns no error.
func TestNewStepIdentityRefuses(t *testing.T) {
	t.Parallel()

	self := launcher.Owner{UID: launcherUID, GID: launcherGID}
	work := dir(0o777, launcherUID)
	volume := dir(0o711, launcherUID)

	tests := []struct {
		name   string
		user   launcher.StepUser
		caps   runner.CapabilitySets
		work   fs.FileInfo
		volume fs.FileInfo
		want   error
		exit   launcher.ExitCode
	}{
		{
			"user 0",
			launcher.StepUser{UID: 0, GID: stepGID},
			stepCaps(), work, volume,
			ErrStepUserInvalid, launcher.ExitUsage,
		},
		{
			"group 0",
			launcher.StepUser{UID: stepUID, GID: 0},
			stepCaps(), work, volume,
			ErrStepUserInvalid, launcher.ExitUsage,
		},
		{
			"user 4294967295",
			launcher.StepUser{UID: 1<<32 - 1, GID: stepGID},
			stepCaps(), work, volume,
			ErrStepUserInvalid, launcher.ExitUsage,
		},
		{
			"the launcher user",
			launcher.StepUser{UID: launcherUID, GID: stepGID},
			stepCaps(), work, volume,
			ErrStepUserInvalid, launcher.ExitUsage,
		},
		{
			"the launcher group",
			launcher.StepUser{UID: stepUID, GID: launcherGID},
			stepCaps(), work, volume,
			ErrStepUserInvalid, launcher.ExitUsage,
		},
		{
			"a missing capability",
			launcher.StepUser{UID: stepUID, GID: stepGID},
			runner.CapabilitySets{Permitted: 0, Effective: 0, Ambient: 0, NoNewPrivs: true},
			work, volume,
			ErrStepUserCapability, launcher.ExitSandbox,
		},
		{
			"a work directory with the mode 0700 of the launcher",
			launcher.StepUser{UID: stepUID, GID: stepGID},
			stepCaps(), dir(0o700, launcherUID), volume, ErrStepUserWorkDir, launcher.ExitSandbox,
		},
		{
			"a work directory with the mode 0555",
			launcher.StepUser{UID: stepUID, GID: stepGID},
			stepCaps(), dir(0o555, launcherUID), volume, ErrStepUserWorkDir, launcher.ExitSandbox,
		},
		{
			"a work directory that is a file",
			launcher.StepUser{UID: stepUID, GID: stepGID},
			stepCaps(),
			fakeInfo{mode: 0o777, uid: launcherUID, gid: launcherGID},
			volume,
			ErrStepUserWorkDir, launcher.ExitSandbox,
		},
		{
			"a volume with the mode 0755",
			launcher.StepUser{UID: stepUID, GID: stepGID},
			stepCaps(), work, dir(0o755, launcherUID), ErrVolumeMode, launcher.ExitSandbox,
		},
		{
			"a volume with the mode 0777",
			launcher.StepUser{UID: stepUID, GID: stepGID},
			stepCaps(), work, dir(0o777, launcherUID), ErrVolumeMode, launcher.ExitSandbox,
		},
		{
			"a volume with the mode 0700",
			launcher.StepUser{UID: stepUID, GID: stepGID},
			stepCaps(), work, dir(0o700, launcherUID), ErrVolumeMode, launcher.ExitSandbox,
		},
		{
			"a volume that is a link",
			launcher.StepUser{UID: stepUID, GID: stepGID},
			stepCaps(), work,
			fakeInfo{mode: fs.ModeSymlink | 0o711, uid: launcherUID, gid: launcherGID},
			ErrVolumeMode, launcher.ExitSandbox,
		},
		{
			"a volume with the step user as owner",
			launcher.StepUser{UID: stepUID, GID: stepGID},
			stepCaps(), work, dir(0o711, stepUID), ErrVolumeMode, launcher.ExitSandbox,
		},
		{
			"a volume with a third user as owner",
			launcher.StepUser{UID: stepUID, GID: stepGID},
			stepCaps(), work, dir(0o711, 4000), ErrVolumeMode, launcher.ExitSandbox,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			_, err := newStepIdentity(&tt.user, self, tt.caps, tt.work, tt.volume)
			if !errors.Is(err, tt.want) {
				t.Fatalf("error = %v, want %v", err, tt.want)
			}

			if got := exitFor(err); got != tt.exit {
				t.Fatalf("exit code = %d, want %d", got, tt.exit)
			}
		})
	}
}

// TestNewStepIdentityWithNoStepUser checks that a nil step user gives the
// launcher user and no credential, and that a launcher with no step user and
// its default capabilities passes: the capability rule applies to a step user
// only.
//
// Removal test: apply the rule to a nil step user, and the row with the full
// sets gives ErrStepUserCapability.
func TestNewStepIdentityWithNoStepUser(t *testing.T) {
	t.Parallel()

	self := launcher.Owner{UID: launcherUID, GID: launcherGID}
	empty := runner.CapabilitySets{Permitted: 0, Effective: 0, Ambient: 0, NoNewPrivs: true}

	got, err := newStepIdentity(
		nil,
		self,
		empty,
		dir(0o700, launcherUID),
		dir(0o700, launcherUID),
	)
	if err != nil || got.hasStepUser() || got.credential() != nil || got.owner() != self {
		t.Fatalf("identity = %+v, %v, want the launcher user and no credential", got, err)
	}

	full := runner.CapabilitySets{Permitted: 1<<41 - 1, Effective: 1<<41 - 1, Ambient: 0, NoNewPrivs: false}
	if got, err = newStepIdentity(nil, self, full, nil, nil); err != nil || got.hasStepUser() {
		t.Fatalf("a launcher with no step user and the full sets = %+v, %v, want the launcher user", got, err)
	}
}

// TestNewStepIdentityRefusesAVolumeMode checks the owners that the memory
// volume directory may have: the launcher user and user 0 pass, and the step
// user and a third user do not.
//
// Removal test: remove the owner check, and the rows of the step user and of
// the third user pass.
func TestNewStepIdentityRefusesAVolumeMode(t *testing.T) {
	t.Parallel()

	self := launcher.Owner{UID: launcherUID, GID: launcherGID}

	for _, tt := range []struct {
		name  string
		owner uint32
		ok    bool
	}{
		{"the launcher user", launcherUID, true},
		{"user 0", 0, true},
		{"the step user", stepUID, false},
		{"a third user", 4000, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			err := checkVolume(dir(0o711, tt.owner), self)
			if tt.ok != (err == nil) || (!tt.ok && !errors.Is(err, ErrVolumeMode)) {
				t.Fatalf("checkVolume error = %v, want ok = %v", err, tt.ok)
			}
		})
	}
}

// TestStepIdentityCredential checks the credential of the step process: the
// step user and its group, and an empty list of other groups.
func TestStepIdentityCredential(t *testing.T) {
	t.Parallel()

	id := stepIdentity{
		user: &launcher.StepUser{UID: stepUID, GID: stepGID},
		self: launcher.Owner{UID: 1, GID: 1},
		exe:  "",
	}

	cred := id.credential()
	if cred == nil || cred.Uid != stepUID || cred.Gid != stepGID || cred.Groups == nil || len(cred.Groups) != 0 ||
		cred.NoSetGroups {
		t.Fatalf("credential = %+v, want the step user, an empty list and setgroups", cred)
	}
}

// TestCheckStepUserDirsRefusesAMissingDirectory sends a nil directory
// straight to the check, as if the caller did not check its Stat.
//
// Removal test: remove the nil checks of checkStepUserDirs, and the nil rows
// panic.
func TestCheckStepUserDirsRefusesAMissingDirectory(t *testing.T) {
	t.Parallel()

	user := launcher.StepUser{UID: stepUID, GID: stepGID}
	self := launcher.Owner{UID: launcherUID, GID: launcherGID}

	tests := []struct {
		name   string
		work   fs.FileInfo
		volume fs.FileInfo
		want   error
	}{
		{"no work directory", nil, dir(0o711, launcherUID), ErrStepUserWorkDir},
		{"no volume directory", dir(0o777, launcherUID), nil, ErrVolumeMode},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			if err := checkStepUserDirs(user, self, tt.work, tt.volume); !errors.Is(err, tt.want) {
				t.Fatalf("checkStepUserDirs = %v, want %v", err, tt.want)
			}
		})
	}
}
