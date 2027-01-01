// Package launcherfiles unpacks a file set for the launcher. It joins the reader of
// package fileset to the port stepchild.FileSetUnpacker, because the packages of the
// launcher import no internal package.
package launcherfiles

import (
	"errors"
	"fmt"
	"io"
	"os"

	"opendustpan.org/opendustpan/internal/source/fileset"
	"opendustpan.org/opendustpan/pkg/launcher/stepchild"
)

// Unpacker implements stepchild.FileSetUnpacker.
type Unpacker struct{}

// Unpack implements stepchild.FileSetUnpacker.
func (Unpacker) Unpack(in *stepchild.FileSet, tar io.ReadSeeker, root *os.Root) error {
	set, err := fileset.Read(in.Manifest, in.Digest, fileset.Limits{
		Manifest: in.Limits.Manifest, Content: in.Limits.Content, File: in.Limits.File, Entries: in.Limits.Entries,
	})
	if err != nil {
		return refusal(err)
	}

	if set.TarSize() != in.TarSize {
		return refusal(fmt.Errorf("%w: the tar file has another size than the assignment says", fileset.ErrCorrupt))
	}

	// The check of the whole file comes before the first write.
	if err = set.CheckTar(tar); err != nil {
		return refusal(err)
	}

	if _, err = tar.Seek(0, io.SeekStart); err != nil {
		return fmt.Errorf("go back to the start of the tar file: %w", err)
	}

	if err = set.Unpack(tar, root); err != nil {
		return refusal(err)
	}

	return nil
}

// refusal returns err as a *stepchild.FileSetError when package fileset refused the file
// set, and else err.
func refusal(err error) error {
	switch {
	case errors.Is(err, fileset.ErrLimit):
		return &stepchild.FileSetError{TooLarge: true, Err: err}
	case errors.Is(err, fileset.ErrCorrupt):
		return &stepchild.FileSetError{TooLarge: false, Err: err}
	default:
		return err
	}
}
