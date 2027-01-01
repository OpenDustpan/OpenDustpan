package stepchild

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"opendustpan.org/opendustpan/pkg/launcher/internal/checkout"
)

// The descriptors that the operation files inherits.
const (
	fdManifest = 3
	fdTar      = 4
)

// StagingName is the directory beside the checkout in which the operation files writes the
// tree of a file set, before it moves the tree to the checkout in one step.
const StagingName = "checkout-staging"

// maxFileSetManifest is the largest manifest that a launcher reads, whatever the limit of
// the pool is. The child holds the manifest in its memory.
const maxFileSetManifest = 32 << 20

// Errors of the operation files.
var (
	// ErrNoUnpacker reports a program with no FileSetUnpacker.
	ErrNoUnpacker = errors.New("this program cannot unpack a file set")
	// errManifestSize reports a manifest above its limit.
	errManifestSize = errors.New("the manifest is larger than its limit")
)

// FileSetLimits bounds the files of a file set. A file set above a limit is refused. A
// limit of 0 allows nothing.
type FileSetLimits struct {
	// Manifest is the size of the manifest in bytes.
	Manifest int64 `json:"manifest"`
	// Tar is the size of the tar file in bytes.
	Tar int64 `json:"tar"`
	// Content is the sum of the sizes of the files in bytes, and File the size of one.
	Content int64 `json:"content"`
	File    int64 `json:"file"`
	// Entries is the number of files, links and directories.
	Entries int `json:"entries"`
}

// MaxFileSetLimits returns the highest limits that a launcher accepts. A pool can have
// lower ones. The files of a file set get no more space than the files of a commit.
func MaxFileSetLimits() FileSetLimits {
	top := checkout.DefaultLimits()

	return FileSetLimits{
		Manifest: maxFileSetManifest, Tar: top.Bytes, Content: top.Bytes, File: top.Bytes, Entries: top.Entries,
	}
}

// Valid reports whether each limit is from 1 to its highest value.
func (l FileSetLimits) Valid() bool {
	top := MaxFileSetLimits()

	return l.Manifest > 0 && l.Manifest <= top.Manifest &&
		l.Tar > 0 && l.Tar <= top.Tar &&
		l.Content > 0 && l.Content <= top.Content &&
		l.File > 0 && l.File <= top.File &&
		l.Entries > 0 && l.Entries <= top.Entries
}

// FileSet names the content that a FileSetUnpacker checks.
type FileSet struct {
	// Digest is "sha256:" and the hex SHA-256 of Manifest.
	Digest   string
	Manifest []byte
	// TarSize is the size of the tar file that the assignment names.
	TarSize int64
	Limits  FileSetLimits
}

// FileSetUnpacker checks a file set and writes its files. The program of the launcher
// gives the implementation, because this package has no reader of the format.
type FileSetUnpacker interface {
	// Unpack writes the files of set to the empty directory root. Before the first write,
	// it checks the manifest against the digest, and the size and the SHA-256 of all of
	// tar against the manifest. It returns a *FileSetError for a file set that it
	// refuses, and else the error of tar or of root. No error has a path of the file set.
	// After an error, root can hold files, and the caller removes it.
	Unpack(set *FileSet, tar io.ReadSeeker, root *os.Root) error
}

// FileSetError is the refusal of a file set. Its text is the text of Err.
type FileSetError struct {
	// TooLarge is true for a limit, and false for content that is not valid.
	TooLarge bool
	Err      error
}

// Error implements error.
func (e *FileSetError) Error() string { return e.Err.Error() }

// Unwrap returns the cause.
func (e *FileSetError) Unwrap() error { return e.Err }

// FilesInput is what the launcher writes to the standard input of the operation files, as
// one JSON document. The descriptor 3 is the manifest and the descriptor 4 the tar file.
type FilesInput struct {
	Digest  string        `json:"digest"`
	TarSize int64         `json:"tarSize"`
	Limits  FileSetLimits `json:"limits"`
	// Millis is the time that is left, in milliseconds.
	Millis int64 `json:"millis"`
	// Directory is the path of the empty checkout.
	Directory string `json:"directory"`
	// Outputs are the paths at which the steps of a plan phase write their outputs. The
	// file set must have no entry there.
	Outputs []string `json:"outputs,omitempty"`
}

// EncodeFiles returns the document that the operation files reads.
func EncodeFiles(in *FilesInput) ([]byte, error) {
	raw, err := json.Marshal(in)
	if err != nil {
		return nil, fmt.Errorf("encode the input of the file set: %w", err)
	}

	return raw, nil
}

// parseFiles checks the arguments of the operation files: it has none.
func parseFiles(args []string) (op, error) {
	if len(args) != 1 {
		return op{}, fmt.Errorf("%w: files takes no argument", ErrArgs)
	}

	return newOp(opFiles, "", ""), nil
}

// doFiles writes the files of the file set of the descriptors 3 and 4 to an empty
// checkout of the step user.
func doFiles(in *IO) error {
	input, err := readFilesInput(in.Stdin)
	if err != nil {
		return err
	}

	in.Sys.Umask(stepUmask)

	manifest, tar := in.Sys.File(fdManifest, "manifest"), in.Sys.File(fdTar, "tar")
	if manifest == nil || tar == nil {
		return fmt.Errorf("%w: a descriptor is missing", ErrCheckout)
	}

	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(input.Millis)*time.Millisecond)
	defer cancel()

	err = WriteFiles(ctx, &input, in.Files, manifest, tar)

	return answerCheckout(in.Stdout, nil, errors.Join(err, manifest.Close(), tar.Close()))
}

// readFilesInput reads the input strictly: one document, with no unknown field, a clean
// absolute directory, clean local paths, a time in its limit and valid limits.
//
// Defense in depth: the launcher checks the assignment before it starts the child; these
// checks stay so that a wrong caller cannot name another place or start with no limit.
func readFilesInput(r io.Reader) (FilesInput, error) {
	var none, input FilesInput

	if err := readInput(r, &input); err != nil {
		return none, err
	}

	if err := checkInputPlace(input.Millis, input.Directory); err != nil {
		return none, err
	}

	if err := checkOutputPaths(input.Outputs); err != nil {
		return none, err
	}

	if !input.Limits.Valid() || input.TarSize <= 0 || input.TarSize > input.Limits.Tar {
		return none, fmt.Errorf("%w: a limit or the size of the tar file is not in its range", ErrCheckout)
	}

	return input, nil
}

// WriteFiles writes the files of the file set of input to its directory, which must be
// empty. It writes them to a new directory beside it and moves that directory in one step,
// so the checkout holds all files or none. The launcher calls it in its own process when
// the steps have no user of their own. Only ctx limits its time.
func WriteFiles(ctx context.Context, input *FilesInput, unpacker FileSetUnpacker, manifest, tar *os.File) error {
	if unpacker == nil {
		return ErrNoUnpacker
	}

	raw, err := readManifest(manifest, input.Limits.Manifest)
	if err != nil {
		return err
	}

	if emptyErr := checkEmpty(input.Directory); emptyErr != nil {
		return emptyErr
	}

	parent, closeParent, err := openParent(filepath.Dir(input.Directory))
	if err != nil {
		return err
	}

	staging := filepath.Join(parent, StagingName)

	// A directory of an earlier try can hold files of a step, so it is refused.
	if err = syscall.Mkdir(staging, ownDirMode); err != nil {
		return joinClose(fmt.Errorf("make the staging directory: %w", err), closeParent)
	}

	set := &FileSet{Digest: input.Digest, Manifest: raw, TarSize: input.TarSize, Limits: input.Limits}

	err = stageFiles(ctx, input, func(root *os.Root) error {
		return unpacker.Unpack(set, &stoppable{file: tar, stopped: ctx.Err}, root)
	})
	if err == nil {
		// os.Rename refuses each directory at the target. The system call replaces an empty
		// one in one step, and refuses a link and a directory that has an entry.
		if err = syscall.Rename(staging, filepath.Join(parent, filepath.Base(input.Directory))); err != nil {
			err = fmt.Errorf("move the files to the checkout: %w", err)
		}
	}

	if err != nil {
		err = errors.Join(err, removeEntry(staging))
	}

	return joinClose(err, closeParent)
}

// stageFiles writes the files to the staging directory with unpack and checks the result.
func stageFiles(ctx context.Context, input *FilesInput, unpack func(root *os.Root) error) error {
	root, err := OpenCheckout(filepath.Join(filepath.Dir(input.Directory), StagingName), os.Geteuid())
	if err != nil {
		return err
	}

	if err = unpack(root); err == nil {
		err = findCode(root, ".")
	}

	for i := 0; err == nil && i < len(input.Outputs); i++ {
		err = outputFree(root, "", input.Outputs[i])
	}

	if err == nil {
		err = ctx.Err()
	}

	return closeRoot(root, err)
}

// checkEmpty refuses a checkout that has an entry, that is a link or that is a directory
// of another user.
//
// Defense in depth: the move refuses a link and an entry too; this check stays so that a
// file set is not unpacked for nothing, and so that the owner of the checkout is checked.
func checkEmpty(dir string) error {
	root, err := OpenCheckout(dir, os.Geteuid())
	if err != nil {
		return err
	}

	f, err := root.Open(".")
	if err != nil {
		return closeRoot(root, fmt.Errorf("open the checkout: %w", pathCause(err)))
	}

	_, err = f.Readdirnames(1)

	switch {
	case err == nil:
		err = checkout.ErrNotEmpty
	case errors.Is(err, io.EOF):
		err = nil
	default:
		err = fmt.Errorf("list the checkout: %w", pathCause(err))
	}

	return closeRoot(root, errors.Join(err, f.Close()))
}

// readManifest reads all of f, at most limit bytes.
func readManifest(f *os.File, limit int64) ([]byte, error) {
	raw, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, fmt.Errorf("read the manifest: %w", pathCause(err))
	}

	if int64(len(raw)) > limit {
		return nil, &FileSetError{TooLarge: true, Err: errManifestSize}
	}

	return raw, nil
}

// stoppable is a file whose reads fail after stopped returns an error.
type stoppable struct {
	file    *os.File
	stopped func() error
}

// Read implements io.Reader.
func (s *stoppable) Read(p []byte) (int, error) {
	if err := s.stopped(); err != nil {
		return 0, err
	}

	n, err := s.file.Read(p)
	if err != nil && !errors.Is(err, io.EOF) {
		err = fmt.Errorf("read the file: %w", pathCause(err))
	}

	return n, err
}

// Seek implements io.Seeker.
func (s *stoppable) Seek(offset int64, whence int) (int64, error) {
	at, err := s.file.Seek(offset, whence)
	if err != nil {
		return at, fmt.Errorf("seek in the file: %w", pathCause(err))
	}

	return at, nil
}
