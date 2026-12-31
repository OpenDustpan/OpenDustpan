package run

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"strings"
	"syscall"

	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/launcher/stepchild"
)

// Errors of a plan file in the checkout.
var (
	// ErrPlanFile reports a plan file that the launcher cannot open, or that is
	// not a regular file of the user of the steps.
	ErrPlanFile = errors.New("the plan file is not usable")
	// errPlanRead reports a plan file whose content the launcher cannot read, or that
	// changed during the read.
	errPlanRead = errors.New("the plan file could not be read")
	// errPlanFileMissing reports a plan file that does not exist.
	errPlanFileMissing = errors.New("the plan file does not exist")
	// errPlanTooLarge reports a plan file above job.MaxPlanPart.
	errPlanTooLarge = errors.New("the plan file is too large")
	// errStateTooLarge reports a recovery file above job.MaxUnstoredStateBytes.
	errStateTooLarge = errors.New("the recovery file is too large")
	// errFileMessage reports a message of the step child that is not one open file.
	errFileMessage = errors.New("the message of the step child is not one open file")
)

// openPlanFile opens the file at path in the checkout to read it, as the user
// of the steps, and returns its size. It follows no link out of the checkout.
// The error wraps errPlanFileMissing when there is no
// file.
func (s stepIdentity) openPlanFile(checkout, path string) (*os.File, int64, error) {
	f, err := s.planFile(checkout, path, "open")
	if err != nil {
		return nil, 0, err
	}

	size, err := checkOwnedFileLimit(f, s.owner().UID, job.MaxPlanPart, errPlanTooLarge)
	if err != nil {
		closeQuietly(f)

		return nil, 0, err
	}

	return f, size, nil
}

// createPlanFile makes the new file at path in the checkout with mode 0600, as
// the user of the steps, and returns it open to write. It refuses an entry that
// exists.
func (s stepIdentity) createPlanFile(checkout, path string) (*os.File, error) {
	f, err := s.planFile(checkout, path, "create")
	if err != nil {
		return nil, err
	}

	if _, err = checkOwnedFileLimit(f, s.owner().UID, job.MaxPlanPart, errPlanTooLarge); err != nil {
		closeQuietly(f)

		return nil, err
	}

	return f, nil
}

// planFile opens or creates the file. With a step user, the launcher cannot
// search the checkout, so the step child opens the file and sends its
// descriptor.
func (s stepIdentity) planFile(checkout, path, operation string) (*os.File, error) {
	// Defense in depth: the caller checks the path, and os.Root and the step
	// child refuse a path out of the checkout; this check stays so that such a
	// path reaches neither.
	if !job.ValidOutputPath(path) {
		return nil, fmt.Errorf("%w: its path is not inside the checkout", ErrPlanFile)
	}

	if s.user == nil {
		return planFileInProcess(checkout, path, operation)
	}

	ends, err := newChannel()
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrPlanFile, err)
	}

	defer closeQuietly(ends.own)

	err = s.runChild([]string{operation, checkout, path}, nil, ends.child)
	// The launcher closes its copy of the child end, so that the read below
	// ends when the child ends.
	closeQuietly(ends.child)

	switch {
	case err != nil && strings.Contains(err.Error(), stepchild.ErrNoFile.Error()):
		return nil, errPlanFileMissing
	case err != nil:
		return nil, fmt.Errorf("%w: %w", ErrPlanFile, err)
	default:
		return receiveFile(int(ends.own.Fd()))
	}
}

// planFileInProcess is planFile for steps that run as the user of the launcher.
func planFileInProcess(checkout, path, operation string) (*os.File, error) {
	root, err := stepchild.OpenCheckout(checkout, os.Geteuid())
	if err != nil {
		return nil, fmt.Errorf("%w: open the checkout: %w", ErrPlanFile, err)
	}

	defer closeRoot(root)

	// O_NONBLOCK: the open of a FIFO that a step left does not wait for a writer.
	create := operation == "create"
	flags := os.O_RDONLY | syscall.O_NONBLOCK

	if create {
		flags = os.O_WRONLY | os.O_CREATE | os.O_EXCL
	}

	f, err := root.OpenFile(path, flags, ownerFileMode)

	switch {
	case errors.Is(err, fs.ErrNotExist) && !create:
		return nil, errPlanFileMissing
	case err != nil:
		return nil, fmt.Errorf("%w: %w", ErrPlanFile, err)
	default:
		return f, nil
	}
}

// openStateFile opens the recovery file at path in the checkout as the user of
// the steps. It applies the rules of openPlanFile with the state upload limit.
func (s stepIdentity) openStateFile(checkout, path string) (*os.File, int64, error) {
	f, err := s.planFile(checkout, path, "open")
	if err != nil {
		return nil, 0, err
	}

	size, err := checkOwnedFileLimit(f, s.owner().UID, job.MaxUnstoredStateBytes, errStateTooLarge)
	if err != nil {
		closeQuietly(f)

		return nil, 0, err
	}

	return f, size, nil
}

// fileTooLargeError is a regular file above the limit of its reader. It keeps
// the size for the caller and still matches the sentinel of the limit.
type fileTooLargeError struct {
	sentinel error
	size     int64
	limit    int64
}

// Error returns the refusal with the size and the limit.
func (e *fileTooLargeError) Error() string {
	return fmt.Sprintf("%s: it has %d bytes, above %d", e.sentinel.Error(), e.size, e.limit)
}

// Unwrap returns the sentinel of the limit.
func (e *fileTooLargeError) Unwrap() error { return e.sentinel }

// checkPlanFile checks the open plan file through its descriptor with the
// limit of a plan part.
func checkPlanFile(f *os.File, uid uint32) (int64, error) {
	return checkOwnedFileLimit(f, uid, job.MaxPlanPart, errPlanTooLarge)
}

// checkOwnedFileLimit checks the open file through its descriptor and returns
// its size: a regular file of the user uid with at most limit bytes.
//
// Defense in depth: the step child checks the type and the owner too; this
// check stays so that a child that lies cannot give the launcher a device, a
// pipe or a file of another user.
func checkOwnedFileLimit(f *os.File, uid uint32, limit int64, tooLarge error) (int64, error) {
	info, err := f.Stat()
	if err != nil {
		return 0, fmt.Errorf("%w: stat: %w", ErrPlanFile, err)
	}

	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.Mode().IsRegular() || st.Uid != uid {
		return 0, fmt.Errorf("%w: it is not a regular file of the user of the steps", ErrPlanFile)
	}

	if info.Size() > limit {
		return 0, &fileTooLargeError{sentinel: tooLarge, size: info.Size(), limit: limit}
	}

	return info.Size(), nil
}

// hashPlanFile returns the hex SHA-256 of the first size bytes of f. It fails
// when f has fewer bytes.
func hashPlanFile(f io.ReaderAt, size int64) (string, error) {
	h := sha256.New()

	n, err := io.Copy(h, io.NewSectionReader(f, 0, size))
	if err != nil {
		return "", fmt.Errorf("%w: %w", errPlanRead, err)
	}

	if n != size {
		return "", fmt.Errorf("%w: it changed during the read", errPlanRead)
	}

	return hex.EncodeToString(h.Sum(nil)), nil
}
