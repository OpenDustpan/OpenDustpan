package run

import (
	"bytes"
	"crypto/rand"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"
	"testing/iotest"
	"time"

	"opendustpan.org/opendustpan/pkg/launcher"
	"opendustpan.org/opendustpan/pkg/launcher/stepchild"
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

// idABase32Lower is the lowercase base32 alphabet of the name of the step root.
const idABase32Lower = "abcdefghijklmnopqrstuvwxyz234567"

// errIDANoRandom is the error of a random reader that fails.
var errIDANoRandom = errors.New("no random bytes")

// TestStepRootName checks the name of the step root: "steps-" and 26
// lowercase base32 characters from the random reader. A failed or a short
// read of the reader refuses the name, and the start of the step root ends the
// launcher with launcher.ExitSandbox and makes no directory.
//
// Removal test: give stepRootName a fallback name on a failed read, and the
// rows of the failed and the short read pass.
func TestStepRootName(t *testing.T) {
	t.Parallel()

	for _, random := range []io.Reader{rand.Reader, bytes.NewReader(make([]byte, stepRootRandomBytes))} {
		name, err := stepRootName(random)
		if err != nil {
			t.Fatalf("stepRootName: %v", err)
		}

		rest, ok := strings.CutPrefix(name, stepRootPrefix)
		if !ok || len(name) != launcher.StepRootBytes ||
			strings.ContainsFunc(rest, func(r rune) bool { return !strings.ContainsRune(idABase32Lower, r) }) {
			t.Fatalf("stepRootName = %q, want %q and %d lowercase base32 characters",
				name, stepRootPrefix, launcher.StepRootBytes-len(stepRootPrefix))
		}
	}

	tests := []struct {
		name   string
		random io.Reader
	}{
		{"a failed read", iotest.ErrReader(errIDANoRandom)},
		{"a short read", bytes.NewReader(make([]byte, stepRootRandomBytes-1))},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			idAStepRootFails(t, tt.random)
		})
	}
}

// idAStepRootFails checks that the random reader gives no name of the step
// root, and that the start of the step root with it ends the launcher with
// launcher.ExitSandbox and makes no directory.
func idAStepRootFails(t *testing.T, random io.Reader) {
	t.Helper()

	if name, err := stepRootName(random); !errors.Is(err, ErrStepRoot) || name != "" {
		t.Fatalf("stepRootName = %q, %v, want ErrStepRoot and no name", name, err)
	}

	self, err := processOwner()
	if err != nil {
		t.Fatalf("processOwner: %v", err)
	}

	volume := t.TempDir()
	r := idcRun(nil, stepIdentity{user: nil, self: self, exe: childExe})
	r.cfg.SecretsDir = volume
	r.cfg.stepRootRandom = random

	if code := r.openStepRoot(t.Context()); code != launcher.ExitSandbox || r.stepRoot != "" || r.stepRootDir != nil {
		t.Fatalf("openStepRoot = %d, root %q, want ExitSandbox and no step root", code, r.stepRoot)
	}

	if entries, err := os.ReadDir(volume); err != nil || len(entries) != 0 {
		t.Fatalf("the volume holds %v, %v, want no entry", entries, err)
	}
}

// idAUserFields returns the names of the fields of typ that hold a user or a
// group of a step outside the step identity: a launcher.StepUser, a pointer to
// one, or a uint32 with a name of a user or a group.
func idAUserFields(typ reflect.Type) []string {
	stepUser := reflect.TypeFor[launcher.StepUser]()

	var found []string

	for f := range typ.Fields() {
		name := strings.ToLower(f.Name)

		isUser := f.Type == stepUser || (f.Type.Kind() == reflect.Pointer && f.Type.Elem() == stepUser)
		isID := f.Type.Kind() == reflect.Uint32 &&
			(strings.Contains(name, "uid") || strings.Contains(name, "gid") ||
				strings.Contains(name, "user") || strings.Contains(name, "group"))

		if isUser || isID {
			found = append(found, f.Name)
		}
	}

	return found
}

// TestPhaseRunHoldsOneIdentity checks that the run holds the user of the steps
// in one field only, the checked step identity. A second field with a step
// user or a user ID could start a step as a user that the launcher did not
// check.
func TestPhaseRunHoldsOneIdentity(t *testing.T) {
	t.Parallel()

	// The check finds each kind of field that it must refuse.
	bad := reflect.TypeFor[struct {
		user     launcher.StepUser
		userPtr  *launcher.StepUser
		stepUID  uint32
		runGroup uint32
		count    uint32
	}]()
	if got := idAUserFields(bad); len(got) != 4 {
		t.Fatalf("the check found %v, want the four fields of a user or a group", got)
	}

	typ := reflect.TypeFor[phaseRun]()

	if got := idAUserFields(typ); len(got) != 0 {
		t.Fatalf("phaseRun has the fields %v of a user or a group; keep the user of the steps in identity only", got)
	}

	identities := 0

	for f := range typ.Fields() {
		if f.Type == reflect.TypeFor[stepIdentity]() {
			identities++
		}
	}

	if identities != 1 {
		t.Fatalf("phaseRun has %d fields of type stepIdentity, want 1", identities)
	}
}

// errIDAHarden is the error of the fake hardening of the child. A child that
// returns it accepted the argument list.
var errIDAHarden = errors.New("the fake child does not harden")

// idAFakeSystem is the system of a child that stops after the check of its
// arguments: the hardening fails, so no operation runs in the test process.
func idAFakeSystem() stepchild.System {
	return stepchild.System{
		Harden: func() error { return errIDAHarden },
		Umask:  func(int) int { return 0 },
		Kill:   func(int, syscall.Signal) error { return syscall.EPERM },
		Euid:   func() int { return -1 },
	}
}

// TestHelperSocketPathBudget checks the path budget of the helper socket with
// the shared constants: the longest memory volume directory, the name of the
// step root and the largest step index give a socket path of the longest
// length that sun_path holds. One byte more is refused by the child.
//
// Removal test: remove the length check of the bind arguments in the child,
// and the row of one byte more passes to the hardening.
func TestHelperSocketPathBudget(t *testing.T) {
	t.Parallel()

	if launcher.SocketFixedBytes+launcher.MaxSecretsDirBytes != stepchild.MaxSocketPath {
		t.Fatalf("the fixed part %d and the volume limit %d do not make the socket path limit %d",
			launcher.SocketFixedBytes, launcher.MaxSecretsDirBytes, stepchild.MaxSocketPath)
	}

	rootName, err := stepRootName(bytes.NewReader(make([]byte, stepRootRandomBytes)))
	if err != nil || len(rootName) != launcher.StepRootBytes {
		t.Fatalf("stepRootName = %q, %v, want %d bytes", rootName, err, launcher.StepRootBytes)
	}

	dirName, err := stepDirName(launcher.MaxStepIndex)
	if err != nil || len(dirName) != launcher.StepDirBytes {
		t.Fatalf("stepDirName(%d) = %q, %v, want %d bytes", launcher.MaxStepIndex, dirName, err, launcher.StepDirBytes)
	}

	tests := []struct {
		name    string
		volume  int
		pathLen int
		want    string
	}{
		{"the longest volume", launcher.MaxSecretsDirBytes, stepchild.MaxSocketPath, errIDAHarden.Error()},
		{
			"one byte more",
			launcher.MaxSecretsDirBytes + 1, stepchild.MaxSocketPath + 1, stepchild.ErrSocketPath.Error(),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			volume := string(filepath.Separator) + strings.Repeat("v", tt.volume-1)
			sDir := filepath.Join(volume, rootName, dirName)
			path := filepath.Join(sDir, stepchild.HelperSocket)

			if len(volume) != tt.volume || len(path) != tt.pathLen {
				t.Fatalf("the volume has %d bytes and the socket path %d, want %d and %d",
					len(volume), len(path), tt.volume, tt.pathLen)
			}

			var stderr bytes.Buffer

			code := stepchild.Main([]string{"bind", sDir, stepchild.HelperSocket}, &stderr, &stepchild.IO{
				Stdin: nil, Stdout: io.Discard, Environ: nil, Sys: idAFakeSystem(),
			})
			if code != 1 || !strings.Contains(stderr.String(), tt.want) {
				t.Fatalf("the child = %d, %q, want 1 and %q", code, stderr.String(), tt.want)
			}
		})
	}
}
