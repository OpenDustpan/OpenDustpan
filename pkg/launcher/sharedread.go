package launcher

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// MaxSharedRead is the largest file that the helper reads from the shared
// checkout volume: 16 MiB. The helper refuses a larger file.
const MaxSharedRead = 16 << 20

// ErrSharedRefused reports a file on the shared checkout volume that the helper
// refuses to read. Each error that wraps it is a *SharedRefusalError.
var ErrSharedRefused = errors.New("the file on the shared volume is refused")

// SharedCheck names the check of a shared file that failed.
type SharedCheck string

// The checks of a shared file.
const (
	SharedName       SharedCheck = "name"
	SharedSymlink    SharedCheck = "symlink"
	SharedNotRegular SharedCheck = "not-regular"
	SharedHardLink   SharedCheck = "hard-link"
	SharedTooLarge   SharedCheck = "too-large"
	SharedChanged    SharedCheck = "changed"
	SharedMissing    SharedCheck = "missing"
)

// SharedChecks returns each check of a shared file, in a fixed order.
func SharedChecks() []SharedCheck {
	return []SharedCheck{
		SharedName, SharedSymlink, SharedNotRegular, SharedHardLink, SharedTooLarge, SharedChanged, SharedMissing,
	}
}

// SharedRefusalError is one refusal of a file on the shared volume. Name is
// the name of the file in the volume. It never holds the content.
type SharedRefusalError struct {
	Check SharedCheck
	Name  string
}

func (e *SharedRefusalError) Error() string {
	return fmt.Sprintf("%s (%s): %q", ErrSharedRefused.Error(), e.Check, e.Name)
}

// Unwrap returns ErrSharedRefused.
func (e *SharedRefusalError) Unwrap() error { return ErrSharedRefused }

// SharedCheckOf returns the check of the *SharedRefusalError in err, and false
// when err holds none.
func SharedCheckOf(err error) (SharedCheck, bool) {
	if r, ok := errors.AsType[*SharedRefusalError](err); ok {
		return r.Check, true
	}

	return "", false
}

// DeniedReason returns the reason of the step end that counts a refusal of
// the check c: "shared-" and the check.
func (c SharedCheck) DeniedReason() protocol.HelperDeniedReason {
	return protocol.HelperDeniedReason("shared-" + string(c))
}

func refuseShared(check SharedCheck, name string) error {
	return &SharedRefusalError{Check: check, Name: name}
}

// ReadShared reads the file name on the shared checkout volume root. User code
// can write that volume, so the helper reads only a regular file with one
// link, at most MaxSharedRead bytes. It refuses:
//   - a name that is not local and clean, or that holds a NUL (SharedName),
//   - a symbolic link, also one inside the volume (SharedSymlink),
//   - a FIFO, a device, a socket or a directory (SharedNotRegular),
//   - a file with more than one hard link (SharedHardLink),
//   - a file above MaxSharedRead, also one that grows during the read
//     (SharedTooLarge),
//   - a file that another file replaced between the check and the open
//     (SharedChanged).
//
// It checks the entry with no link followed first, then opens it with
// O_NOFOLLOW and O_NONBLOCK, so that a FIFO cannot block the open, and checks
// the open file again.
func ReadShared(root *os.Root, name string) ([]byte, error) {
	if root == nil || !filepath.IsLocal(name) || filepath.Clean(name) != name || strings.ContainsRune(name, 0) {
		return nil, refuseShared(SharedName, name)
	}

	before, err := root.Lstat(name)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, refuseShared(SharedMissing, name)
		}

		return nil, fmt.Errorf("%w: read the entry %q: %w", ErrSharedRefused, name, err)
	}

	if infoErr := checkSharedInfo(before, name); infoErr != nil {
		return nil, infoErr
	}

	f, err := openShared(root, name)
	if err != nil {
		return nil, err
	}

	data, err := readOpenShared(f, before, name)
	if closeErr := f.Close(); err == nil && closeErr != nil {
		err = fmt.Errorf("%w: close %q: %w", ErrSharedRefused, name, closeErr)
	}

	if err != nil {
		return nil, err
	}

	return data, nil
}

// readOpenShared checks the open file f against the entry before and reads it.
func readOpenShared(f *os.File, before fs.FileInfo, name string) ([]byte, error) {
	after, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("%w: stat %q: %w", ErrSharedRefused, name, err)
	}

	if !os.SameFile(before, after) {
		return nil, refuseShared(SharedChanged, name)
	}

	// Defense in depth: checkSharedInfo checked the entry before the open.
	// This check of the open file stays so that a change between the check
	// and the open is refused. It does not rely on the first check.
	if infoErr := checkSharedInfo(after, name); infoErr != nil {
		return nil, infoErr
	}

	return readCapped(f, name)
}

// readCapped reads r up to MaxSharedRead bytes.
//
// Defense in depth: ReadShared checks the size of the file before the read.
// This check stays so that a file that grows during the read is refused. It
// does not rely on the size checks.
func readCapped(r io.Reader, name string) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(r, MaxSharedRead+1))
	if err != nil {
		return nil, fmt.Errorf("%w: read %q: %w", ErrSharedRefused, name, err)
	}

	if len(data) > MaxSharedRead {
		return nil, refuseShared(SharedTooLarge, name)
	}

	return data, nil
}

// checkSharedInfo checks the type, the links and the size of info.
func checkSharedInfo(info fs.FileInfo, name string) error {
	mode := info.Mode()

	switch {
	case mode&fs.ModeSymlink != 0:
		return refuseShared(SharedSymlink, name)
	case !mode.IsRegular():
		return refuseShared(SharedNotRegular, name)
	case linksOf(info) != 1:
		return refuseShared(SharedHardLink, name)
	case info.Size() > MaxSharedRead:
		return refuseShared(SharedTooLarge, name)
	}

	return nil
}

// linksOf returns the number of hard links of info, or 0 when the platform
// gives none: a count of 0 is refused.
func linksOf(info fs.FileInfo) uint64 {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return 0
	}

	return linkCount(st.Nlink)
}

// linkCount converts a link count to uint64. The type of the field depends on
// the platform: uint16 on darwin, uint32 or uint64 on linux.
func linkCount[T uint16 | uint32 | uint64](n T) uint64 {
	return uint64(n)
}

// CheckEmptyCheckout checks that the checkout volume root holds no entry
// before the first step: a checkout of an earlier operation is refused. It
// returns a *PodRefusalError with RefusedWorkspaceReuse.
func CheckEmptyCheckout(root *os.Root) error {
	if root == nil {
		return refuse(RefusedWorkspaceReuse, "no checkout volume")
	}

	dir, err := root.Open(".")
	if err != nil {
		return refuse(RefusedWorkspaceReuse, "the checkout volume cannot be read")
	}

	names, err := dir.Readdirnames(1)
	if closeErr := dir.Close(); closeErr != nil {
		return refuse(RefusedWorkspaceReuse, "the checkout volume cannot be closed")
	}

	switch {
	case errors.Is(err, io.EOF):
		return nil
	case err != nil:
		return refuse(RefusedWorkspaceReuse, "the checkout volume cannot be read")
	default:
		return refuse(RefusedWorkspaceReuse, "the checkout volume holds %q before the first step", names[0])
	}
}
