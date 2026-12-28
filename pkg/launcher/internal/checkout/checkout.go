// Package checkout writes the files of one commit from a Git pack that nothing
// checked yet. The content of a repository comes from many people, so the
// package trusts nothing in the pack: it checks the pack, each object, each
// path, each mode and each link that the commit reaches, and only then writes
// the first file.
package checkout

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"

	"opendustpan.org/opendustpan/pkg/launcher/internal/gitpack"
)

var (
	// ErrCorrupt reports a source that does not match its commit, or that holds
	// a path, a mode or a link that is not allowed.
	ErrCorrupt = errors.New("the source is corrupt")
	// ErrTooLarge reports a source above a limit.
	ErrTooLarge = errors.New("the source is too large")
	// ErrNotEmpty reports a checkout directory that has an entry.
	ErrNotEmpty = errors.New("the checkout directory is not empty")
)

// Source names the code that the server recorded for a job.
type Source struct {
	// Commit is the full ID of the commit in lowercase hex.
	Commit string
	// Format is the object format of the repository.
	Format gitpack.Format
	// PackSHA256 is the hash of the complete pack in lowercase hex.
	PackSHA256 string
	// PackSize is the size of the pack in bytes.
	PackSize int64
}

// Input is what Write reads. The caller owns both files.
type Input struct {
	Source Source
	// Pack is the pack, which nothing checked yet.
	Pack io.ReaderAt
	// Spool is an empty file for the results of deltas.
	Spool gitpack.Spool
}

// Limits bounds the work, the memory and the disk space of Write. A source
// above a limit gives ErrTooLarge. A limit of 0 allows nothing.
type Limits struct {
	// Pack is the size of the pack in bytes.
	Pack int64 `json:"pack"`
	// Bytes is the sum of the sizes of the files and links in bytes. The sum of
	// all objects of the pack after decompression has the same limit.
	Bytes int64 `json:"bytes"`
	// Entries is the number of files, links and directories.
	Entries int `json:"entries"`
	// Objects is the number of objects of the pack.
	Objects int `json:"objects"`
	// Delta is the size of the largest object that takes part in a delta, in
	// bytes.
	Delta int64 `json:"delta"`
	// Tree is the size of the largest tree object in bytes.
	Tree int64 `json:"tree"`
}

// The default limits.
const (
	defaultPack    = 2 << 30
	defaultBytes   = 8 << 30
	defaultEntries = 500_000
	defaultObjects = 1_000_000
	defaultDelta   = 512 << 20
	defaultTree    = 64 << 20
)

// DefaultLimits returns the limits of the launcher.
func DefaultLimits() Limits {
	return Limits{
		Pack: defaultPack, Bytes: defaultBytes, Entries: defaultEntries,
		Objects: defaultObjects, Delta: defaultDelta, Tree: defaultTree,
	}
}

// Write checks the pack in against its source and writes the files of the commit
// to dir, which must be empty.
//
// Write returns ErrCorrupt, ErrTooLarge, ErrNotEmpty, the error of the context, or an error
// of the pack, the spool or dir. No file is written before the last check of the content.
// An error of the file system during the write leaves a part of the files, and
// the caller must not use them. ctx needs a deadline: the limits do not bound
// the time that a hostile stream takes.
//
// Write returns at most MaxNotes lines for the log of the job: each submodule and each Git
// LFS file whose content is not in the pack. It returns none for a complete commit.
func Write(ctx context.Context, in Input, dir *os.Root, l Limits) ([]string, error) {
	if err := checkEmpty(dir); err != nil {
		return nil, err
	}

	s := in.Source
	data := &stopReader{stop: ctx.Err, r: in.Pack}
	spool := &stopSpool{Writer: in.Spool, stop: ctx.Err, r: in.Spool}

	if err := checkPack(s, data, l); err != nil {
		return nil, err
	}

	pack, err := gitpack.Read(
		ctx,
		gitpack.Input{Data: data, Size: s.PackSize, Format: s.Format},
		spool,
		gitpack.Limits{Objects: l.Objects, Inflated: l.Bytes, Delta: l.Delta},
	)
	if err != nil {
		return nil, packError(err)
	}

	files, err := newPlan(pack, s, l)
	if err != nil {
		return nil, err
	}

	if err := files.write(ctx, dir); err != nil {
		return nil, err
	}

	return files.missing(), nil
}

// checkEmpty returns an error when dir has an entry. A file that is already
// there could be a link, or could stay between the files of the commit.
func checkEmpty(dir *os.Root) error {
	d, err := dir.Open(".")
	if err != nil {
		return fmt.Errorf("open the checkout directory: %w", err)
	}

	_, err = d.Readdirnames(1)
	if closeErr := d.Close(); closeErr != nil {
		return fmt.Errorf("close the checkout directory: %w", closeErr)
	}

	if errors.Is(err, io.EOF) {
		return nil
	}

	if err != nil {
		return fmt.Errorf("read the checkout directory: %w", err)
	}

	return ErrNotEmpty
}

// checkPack compares the size and the hash of the pack with s.
func checkPack(s Source, p io.ReaderAt, l Limits) error {
	if s.PackSize > l.Pack {
		return fmt.Errorf("%w: the pack has %d bytes, and the limit is %d", ErrTooLarge, s.PackSize, l.Pack)
	}

	h := sha256.New()

	// One byte more than the size shows a file that is longer.
	n, err := io.Copy(h, io.NewSectionReader(p, 0, max(s.PackSize, 0)+1))
	if err != nil {
		return fmt.Errorf("read the pack: %w", err)
	}

	if n != s.PackSize {
		return fmt.Errorf("%w: the pack has not the %d bytes that the server recorded", ErrCorrupt, s.PackSize)
	}

	if hex.EncodeToString(h.Sum(nil)) != s.PackSHA256 {
		return fmt.Errorf("%w: the SHA-256 of the pack is not the one that the server recorded", ErrCorrupt)
	}

	return nil
}

// packError gives an error of the package gitpack the errors of this package. It
// returns an error of a file or of the context as it is.
func packError(err error) error {
	switch {
	case errors.Is(err, gitpack.ErrCorrupt), errors.Is(err, gitpack.ErrFormat):
		return fmt.Errorf("%w: %w", ErrCorrupt, err)
	case errors.Is(err, gitpack.ErrTooLarge):
		return fmt.Errorf("%w: %w", ErrTooLarge, err)
	default:
		return err
	}
}

// errRead marks an error of the pack or the spool, and not of the checkout.
var errRead = errors.New("read the pack or the spool")

// stopReader is a file that gives no more bytes after the end of the context. The
// reader of an object has no context of its own.
type stopReader struct {
	r    io.ReaderAt
	stop func() error
}

// ReadAt implements io.ReaderAt.
func (s *stopReader) ReadAt(b []byte, off int64) (int, error) {
	if err := s.stop(); err != nil {
		return 0, fmt.Errorf("%w: %w", errRead, err)
	}

	n, err := s.r.ReadAt(b, off)
	if errors.Is(err, io.EOF) {
		// The callers compare io.EOF with ==.
		return n, io.EOF
	}

	if err != nil {
		return n, fmt.Errorf("%w: %w", errRead, err)
	}

	return n, nil
}

// stopSpool is a spool that gives no more bytes after the end of the context: an
// object that a delta makes is in the spool, and not in the pack.
type stopSpool struct {
	io.Writer
	stopReader
}

// maxQuoted is the largest part of a path in an error, in bytes.
const maxQuoted = 200

// quote returns a name of the commit for the text of an error, in ASCII and with no
// control character. A long name keeps its start and its end.
func quote(name string) string {
	if len(name) > maxQuoted {
		return strconv.QuoteToASCII(name[:maxQuoted/2]) + "..." + strconv.QuoteToASCII(name[len(name)-maxQuoted/2:])
	}

	return strconv.QuoteToASCII(name)
}
