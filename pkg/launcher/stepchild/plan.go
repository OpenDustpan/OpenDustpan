package stepchild

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"
)

// Limits of the plan operations.
const (
	// MaxPlanBytes is the largest plan file that the child reads or writes. It
	// is the largest part of a plan that the server stores.
	MaxPlanBytes = 256 << 20
	// MaxPlanPath is the longest path of a plan file in the checkout.
	MaxPlanPath = 1024
	// MaxPlanRun is the time after which a child with a plan operation ends
	// itself. It is longer than MaxRun, because a plan file can be large.
	MaxPlanRun = time.Minute
)

// The plan operations of the child.
const (
	opPlanRead  = "plan-read"
	opPlanWrite = "plan-write"
)

// Errors of a plan file. The text of each one is complete: it holds no path
// and no content, so the launcher can send it to the server.
var (
	// ErrPlanPath reports a path that is not a clean path inside the checkout,
	// or that goes through a link or an entry that is not a directory.
	ErrPlanPath = errors.New("the path of the plan file is not a path of directories inside the checkout")
	// ErrPlanMissing reports a plan file that does not exist.
	ErrPlanMissing = errors.New("the plan file does not exist")
	// ErrPlanFile reports an entry that is not a regular file.
	ErrPlanFile = errors.New("the plan file is not a regular file")
	// ErrPlanTooLarge reports a plan file above MaxPlanBytes.
	ErrPlanTooLarge = errors.New("the plan file is larger than 256 MiB")
	// ErrPlanExists reports an entry at the path of a plan file that the
	// child must write.
	ErrPlanExists = errors.New("the checkout already has a file at the path of the plan file")
	// ErrPlanContent reports content that does not have the named SHA-256.
	ErrPlanContent = errors.New("the content of the plan file has another SHA-256")
)

// RunLimit returns the time after which the child with the arguments args ends
// itself.
func RunLimit(args []string) time.Duration {
	if len(args) > 0 && (args[0] == opPlanRead || args[0] == opPlanWrite) {
		return MaxPlanRun
	}

	return MaxRun
}

// ReadPlanArgs returns the arguments of the child that runs ReadPlanFile, with
// the content on its standard output.
func ReadPlanArgs(checkout, path string) []string {
	return []string{opPlanRead, checkout, path}
}

// WritePlanArgs returns the arguments of the child that runs WritePlanFile,
// with the content on its standard input.
func WritePlanArgs(checkout, path, sum string) []string {
	return []string{opPlanWrite, checkout, path, sum}
}

// sumRe is a SHA-256 in lowercase hex.
var sumRe = regexp.MustCompile(`^[0-9a-f]{64}$`)

// ValidPlanPath reports whether p can be the path of a plan file in the
// checkout: a clean relative path of at most MaxPlanPath bytes that stays in
// the checkout, with no control character and no backslash.
func ValidPlanPath(p string) bool {
	return len(p) <= MaxPlanPath && p != "." && filepath.IsLocal(p) && filepath.Clean(p) == p &&
		!strings.ContainsFunc(p, func(r rune) bool { return r < ' ' || r == 0x7f || r == '\\' })
}

func parsePlanRead(args []string) (op, error) {
	if len(args) != 3 || !planCheckout(args[1]) || !ValidPlanPath(args[2]) {
		return op{}, fmt.Errorf("%w: plan-read takes a clean absolute checkout and a local path", ErrArgs)
	}

	return newOp(opPlanRead, args[1], args[2]), nil
}

func parsePlanWrite(args []string) (op, error) {
	const argc = 4

	if len(args) != argc || !planCheckout(args[1]) || !ValidPlanPath(args[2]) || !sumRe.MatchString(args[3]) {
		return op{}, fmt.Errorf("%w: plan-write takes a clean absolute checkout, a local path and a SHA-256", ErrArgs)
	}

	o := newOp(opPlanWrite, args[1], args[2])
	o.sub = args[3]

	return o, nil
}

// planCheckout reports whether dir is a directory of a plan operation: a clean
// absolute path with the name of the checkout.
func planCheckout(dir string) bool {
	return cleanAbs(dir) && filepath.Base(dir) == nameCheckout
}

// ReadPlanFile writes the content of the plan file at path in the directory
// checkout to w. The file is a regular file of at most MaxPlanBytes bytes. It
// refuses a link at each part of the path, a device, a FIFO, a socket and a
// directory, and it never opens one of them. On an error, w can have a part of
// the content, which the caller must not use.
func ReadPlanFile(checkout, path string, w io.Writer) error {
	return readPlanUpTo(checkout, path, w, MaxPlanBytes)
}

// readPlanUpTo is ReadPlanFile with the limit of the content.
func readPlanUpTo(checkout, path string, w io.Writer, limit int64) error {
	// Defense in depth: the child checks the path of its argument list, and the
	// launcher checks the paths of the assignment; this check stays so that a
	// new caller cannot read outside the checkout.
	if !ValidPlanPath(path) {
		return ErrPlanPath
	}

	root, err := openRoot(checkout)
	if err != nil {
		return err
	}

	return closeRoot(root, readPlan(root, path, w, limit))
}

func readPlan(root *os.Root, path string, w io.Writer, limit int64) error {
	if err := checkPlanDirs(root, path); err != nil {
		return err
	}

	// The entry itself, before the open: an open of a device can have an
	// effect, and os.Root follows a link that stays inside the root.
	entry, err := root.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return ErrPlanMissing
	}

	if err != nil {
		return fmt.Errorf("%w: %w", ErrPlanPath, errnoOf(err))
	}

	if !entry.Mode().IsRegular() {
		return ErrPlanFile
	}

	f, err := openPlan(root, path)
	if err != nil {
		return err
	}

	err = copyPlan(f, entry, w, limit)
	if cerr := f.Close(); cerr != nil {
		err = errors.Join(err, errnoOf(cerr))
	}

	return err
}

// openPlan opens the plan file for a read. os.Root follows a link that stays
// inside the root, also with O_NOFOLLOW, so copyPlan compares the open file
// with the entry that readPlan checked.
//
// Defense in depth: readPlan refuses a FIFO before the open; O_NONBLOCK stays
// so that a FIFO that took the place of the file never blocks the open.
func openPlan(root *os.Root, path string) (*os.File, error) {
	f, err := root.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, fmt.Errorf("open the plan file: %w", errnoOf(err))
	}

	return f, nil
}

// copyPlan copies the open file f to w. entry is the entry that the caller
// checked before the open.
func copyPlan(f *os.File, entry fs.FileInfo, w io.Writer, limit int64) error {
	info, err := f.Stat()
	if err != nil {
		return fmt.Errorf("stat the plan file: %w", errnoOf(err))
	}

	// Defense in depth: readPlan looks at the entry before the open; this check
	// reads the open descriptor, so that an entry that changed between the two,
	// for example to a link to another file, is refused.
	if !info.Mode().IsRegular() || !os.SameFile(entry, info) {
		return ErrPlanFile
	}

	if info.Size() > limit {
		return ErrPlanTooLarge
	}

	// Defense in depth: the size above is the size at the open; this limit
	// stays so that a file that grows during the copy never passes it.
	n, err := io.Copy(w, io.LimitReader(f, limit+1))
	if err != nil {
		return fmt.Errorf("read the plan file: %w", errnoOf(err))
	}

	if n > limit {
		return ErrPlanTooLarge
	}

	return nil
}

// checkPlanDirs checks that each parent of path in root is a directory and not
// a link.
//
// Defense in depth: os.Root keeps each call inside the root, also through a
// link; this check does not rely on it. It stays so that a link inside the
// checkout never names another file than the path says.
func checkPlanDirs(root *os.Root, path string) error {
	for _, dir := range parentsOf(path) {
		info, err := root.Lstat(dir)
		if errors.Is(err, fs.ErrNotExist) {
			return ErrPlanMissing
		}

		if err != nil || !info.IsDir() {
			return ErrPlanPath
		}
	}

	return nil
}

// parentsOf returns each parent directory of the clean relative path, the
// outermost first: "a" and "a/b" for "a/b/c".
func parentsOf(path string) []string {
	var dirs []string

	for i, r := range path {
		if r == filepath.Separator {
			dirs = append(dirs, path[:i])
		}
	}

	return dirs
}

// WritePlanFile writes the content of r to a new file at path in the directory
// checkout, with mode 0600, and makes the parent directories that are missing
// with mode 0700. sum is the SHA-256 of the content in lowercase hex. It
// refuses an entry that exists, a link at each part of the path, content above
// MaxPlanBytes, and content with another hash. It removes the file again when
// it fails, so that no step can read a part of a plan.
func WritePlanFile(checkout, path, sum string, r io.Reader) error {
	return writePlanUpTo(checkout, path, sum, r, MaxPlanBytes)
}

// writePlanUpTo is WritePlanFile with the limit of the content.
func writePlanUpTo(checkout, path, sum string, r io.Reader, limit int64) error {
	// Defense in depth: the child checks the path and the hash of its argument
	// list, and the launcher checks those of the assignment; this check stays
	// so that a new caller cannot write outside the checkout.
	if !ValidPlanPath(path) {
		return ErrPlanPath
	}

	root, err := openRoot(checkout)
	if err != nil {
		return err
	}

	return closeRoot(root, writePlan(root, path, sum, io.LimitReader(r, limit+1), limit))
}

func writePlan(root *os.Root, path, sum string, r io.Reader, limit int64) error {
	for _, dir := range parentsOf(path) {
		if err := root.Mkdir(dir, ownDirMode); err != nil && !errors.Is(err, fs.ErrExist) {
			return fmt.Errorf("%w: %w", ErrPlanPath, errnoOf(err))
		}
	}

	if err := checkPlanDirs(root, path); err != nil {
		return err
	}

	// O_EXCL refuses each entry that exists, also a link with no target.
	f, err := root.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, ownFileMode)
	if errors.Is(err, fs.ErrExist) {
		return ErrPlanExists
	}

	if err != nil {
		return fmt.Errorf("create the plan file: %w", errnoOf(err))
	}

	err = fillPlan(f, sum, r, limit)
	if cerr := f.Close(); cerr != nil {
		err = errors.Join(err, errnoOf(cerr))
	}

	if err != nil {
		if rerr := root.Remove(path); rerr != nil {
			err = errors.Join(err, fmt.Errorf("remove the plan file: %w", errnoOf(rerr)))
		}
	}

	return err
}

// fillPlan writes r to the new file f and checks its size and its hash.
func fillPlan(f *os.File, sum string, r io.Reader, limit int64) error {
	h := sha256.New()

	n, err := io.Copy(io.MultiWriter(f, h), r)
	if err != nil {
		return fmt.Errorf("write the plan file: %w", errnoOf(err))
	}

	if n > limit {
		return ErrPlanTooLarge
	}

	// Defense in depth: the session client compares the hash of the answer with
	// the hash of the assignment before the launcher writes the file; this
	// check stays so that content that changed on its way to this process, or a
	// caller that skips that check, never leaves a file that a step reads.
	if hex.EncodeToString(h.Sum(nil)) != sum {
		return ErrPlanContent
	}

	return nil
}

// errnoOf returns the cause of a file error with no path: a path of the
// checkout never goes to a message.
func errnoOf(err error) error {
	if pathErr, ok := errors.AsType[*fs.PathError](err); ok {
		return pathErr.Err
	}

	return err
}

// doPlanRead writes the plan file to standard output.
func doPlanRead(o *op, in *IO) error {
	return ReadPlanFile(o.dir, o.name, in.Stdout)
}

// doPlanWrite writes standard input to a new plan file. o.sub is its SHA-256.
func doPlanWrite(o *op, in *IO) error {
	in.Sys.Umask(stepUmask)

	return WritePlanFile(o.dir, o.name, o.sub, in.Stdin)
}
