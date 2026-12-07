package run

import (
	"encoding/base32"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

// ErrStepRoot reports a step root with another owner, mode or type, or a link.
var ErrStepRoot = errors.New("the step root has another owner, mode or type")

// ErrStepCredential reports a started process that has another user, group or
// group list than the step identity, or whose status the launcher cannot read.
var ErrStepCredential = errors.New("the started process has another user, group or group list")

const (
	// stepRootPrefix starts the name of the step root.
	stepRootPrefix = "steps-"
	// stepRootRandomBytes is the random part of the name: 128 bits, which give
	// 26 base32 characters.
	stepRootRandomBytes = 16
	// stepRootModeWithUser is the mode of the step root with a step user: the
	// sticky bit, write and search for all, and read for the owner only. The
	// step user can make an entry in it and cannot list it.
	stepRootModeWithUser fs.FileMode = fs.ModeSticky | 0o733
	// stepRootModeAlone is the mode of the step root with no step user.
	stepRootModeAlone fs.FileMode = 0o700
)

// stepRootName returns the name of a step root from the random reader. A short
// or failed read is an error: the launcher does not fall back to a name that it
// can guess.
func stepRootName(random io.Reader) (string, error) {
	b := make([]byte, stepRootRandomBytes)
	if _, err := io.ReadFull(random, b); err != nil {
		return "", fmt.Errorf("%w: read random bytes for the step root: %w", ErrStepRoot, err)
	}

	enc := base32.StdEncoding.WithPadding(base32.NoPadding)

	return stepRootPrefix + strings.ToLower(enc.EncodeToString(b)), nil
}

// stepRootMode returns the mode that the step root has for this identity.
func (s stepIdentity) stepRootMode() fs.FileMode {
	if s.user == nil {
		return stepRootModeAlone
	}

	return stepRootModeWithUser
}

// makeStepRoot makes the step root in the memory volume directory volume, sets
// its mode, and checks it. It returns the path of the root.
func (s stepIdentity) makeStepRoot(volume string, random io.Reader) (string, error) {
	name, err := stepRootName(random)
	if err != nil {
		return "", err
	}

	path := filepath.Join(volume, name)

	if err = os.Mkdir(path, stepRootModeAlone); err != nil {
		return "", fmt.Errorf("%w: make the directory: %w", ErrStepRoot, err)
	}

	// A root that is made but not set or not checked must not stay in the
	// memory volume: it is removed here, and the caller sees both errors.
	if err = s.setAndCheckStepRoot(path); err != nil {
		return "", errors.Join(err, removeStepRoot(path))
	}

	return path, nil
}

// setAndCheckStepRoot sets the mode of the new step root and checks it. The
// mode does not rely on the umask: it is set again here.
func (s stepIdentity) setAndCheckStepRoot(path string) error {
	if err := os.Chmod(path, s.stepRootMode()); err != nil {
		return fmt.Errorf("%w: set the mode: %w", ErrStepRoot, err)
	}

	return s.checkStepRoot(path)
}

// checkStepRoot checks the step root with Lstat: a directory, not a link, owned
// by the launcher user, with the mode of this identity. It is the check of the
// memory volume directory with another mode.
func (s stepIdentity) checkStepRoot(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrStepRoot, err)
	}

	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || info.Mode().Type() != fs.ModeDir || st.Uid != s.self.UID ||
		info.Mode()&(fs.ModePerm|fs.ModeSticky|fs.ModeSetuid|fs.ModeSetgid) != s.stepRootMode() {
		return fmt.Errorf("%w: use a directory of the launcher user with mode %o", ErrStepRoot, s.stepRootMode())
	}

	return nil
}

// removeStepRoot removes the empty step root. A failure is returned.
func removeStepRoot(path string) error {
	if err := syscall.Rmdir(path); err != nil {
		return fmt.Errorf("%w: remove the step root: %w", ErrStepRoot, err)
	}

	return nil
}

// checkStarted reads the status of the started process pid from proc and
// checks that all four user fields and all four group fields are the step
// identity, and that it has no other group. A mismatch, a missing line or a
// failed read is ErrStepCredential: the caller kills the group.
func (s stepIdentity) checkStarted(pid int, proc fs.FS) error {
	if s.user == nil {
		return nil
	}

	status, err := fs.ReadFile(proc, strconv.Itoa(pid)+"/status")
	if err != nil {
		return fmt.Errorf("%w: read the status: %w", ErrStepCredential, err)
	}

	ids, found := statusIDs(string(status))
	if !found {
		return fmt.Errorf("%w: the status has no Uid, Gid or Groups line", ErrStepCredential)
	}

	want := s.user
	for _, v := range ids.uids {
		if v != want.UID {
			return fmt.Errorf("%w: a user field is %d, want %d", ErrStepCredential, v, want.UID)
		}
	}

	for _, v := range ids.gids {
		if v != want.GID {
			return fmt.Errorf("%w: a group field is %d, want %d", ErrStepCredential, v, want.GID)
		}
	}

	if len(ids.groups) != 0 {
		return fmt.Errorf("%w: the process has %d other groups, want none", ErrStepCredential, len(ids.groups))
	}

	return nil
}

// procIDs are the numbers of the lines Uid, Gid and Groups of a status file.
type procIDs struct {
	uids, gids [4]uint32
	groups     []string
}

// statusIDs reads the lines Uid, Gid and Groups of a status file. found is
// false when one of the three lines is missing, or when a Uid or Gid line does
// not have four numbers.
func statusIDs(status string) (procIDs, bool) {
	var (
		ids                       procIDs
		hasUID, hasGID, hasGroups bool
	)

	const idFields = 4

	for line := range strings.SplitSeq(status, "\n") {
		key, value, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}

		fields := strings.Fields(value)

		switch key {
		case "Uid":
			hasUID = parseFour(fields, &ids.uids, idFields)
		case "Gid":
			hasGID = parseFour(fields, &ids.gids, idFields)
		case "Groups":
			hasGroups = true
			ids.groups = fields
		default:
			// Another line of the status file.
		}
	}

	return ids, hasUID && hasGID && hasGroups
}

// parseFour reads four decimal fields into out.
func parseFour(fields []string, out *[4]uint32, n int) bool {
	if len(fields) != n {
		return false
	}

	for i, f := range fields {
		v, err := strconv.ParseUint(f, 10, 32)
		if err != nil {
			return false
		}

		out[i] = uint32(v)
	}

	return true
}
