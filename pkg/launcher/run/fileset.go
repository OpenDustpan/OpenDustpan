package run

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"opendustpan.org/opendustpan/pkg/launcher/stepchild"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// digestPrefix starts the digest of a file set.
const digestPrefix = "sha256:"

// errFileSet reports a file set that the launcher refuses.
var errFileSet = errors.New("the file set is not the file set of the assignment")

// writeFileSet downloads the manifest and the tar file of set to files with no name, and
// writes the files of the file set to the checkout.
func (r *phaseRun) writeFileSet(ctx context.Context, set *protocol.FileSet, times *sourceTimes) error {
	if err := checkFileSet(set); err != nil {
		return err
	}

	manifest, err := newWorkFile(r.cfg.WorkDir)
	if err != nil {
		return err
	}

	defer manifest.close()

	tar, err := newWorkFile(r.cfg.WorkDir)
	if err != nil {
		return err
	}

	defer tar.close()

	sum, err := r.downloadPart(ctx, manifest.write, set.ManifestSize, r.sess.GetFileSetManifest)
	if err != nil {
		return fmt.Errorf("get the manifest: %w", err)
	}

	// Defense in depth: the unpacker compares the manifest with the digest too; this check
	// stays so that a wrong manifest ends the phase before the download of the tar file.
	if digestPrefix+sum != set.Digest {
		return fmt.Errorf("%w: the manifest does not match the digest", errFileSet)
	}

	if _, err = r.downloadPart(ctx, tar.write, set.TarSize, r.sess.GetFileSetTar); err != nil {
		return fmt.Errorf("get the tar file: %w", err)
	}

	times.checkout = r.now()

	err = r.identity.writeFiles(ctx, &stepchild.FilesInput{
		Digest: set.Digest, TarSize: set.TarSize, Limits: fileSetLimits(set), Millis: 0,
		Directory: r.checkout, Outputs: planPaths(&r.sess.Assignment),
	}, r.cfg.FileSets, manifest.read, tar.read)
	if err != nil {
		r.removeStaging(ctx, err)

		return err
	}

	if err = r.checkMoved(); err != nil {
		r.removeCheckout(ctx, err)
	}

	return err
}

// downloadPart writes one part of a file set to w with get and returns its hex SHA-256.
// The part must have exactly size bytes.
func (r *phaseRun) downloadPart(
	ctx context.Context, w *os.File, size int64,
	get func(ctx context.Context, w io.Writer, limit int64) (int64, error),
) (string, error) {
	sum := sha256.New()

	err := r.retry(ctx, func() error {
		// Each call starts at the first byte again.
		sum.Reset()

		if err := rewind(w); err != nil {
			return err
		}

		got, err := get(ctx, io.MultiWriter(w, sum), size)
		if err != nil {
			return err
		}

		if got != size {
			return fmt.Errorf("%w: it has %d bytes, and the assignment says %d", errFileSet, got, size)
		}

		return nil
	})
	if err != nil {
		return "", err
	}

	return hex.EncodeToString(sum.Sum(nil)), nil
}

// fileSetLimits returns the limits of the pool for the step child.
func fileSetLimits(set *protocol.FileSet) stepchild.FileSetLimits {
	return stepchild.FileSetLimits{
		Manifest: set.Limits.Manifest, Tar: set.Limits.Tar, Content: set.Limits.Content, File: set.Limits.File,
		Entries: set.Limits.Entries,
	}
}

// checkFileSet refuses a file set with a digest, a size or a limit that is not valid.
//
// Defense in depth: the server checks the file set when it stores it; this check stays so
// that a server with a fault cannot fill the disk or the memory of the launcher.
func checkFileSet(set *protocol.FileSet) error {
	hexSum, ok := strings.CutPrefix(set.Digest, digestPrefix)
	raw, err := hex.DecodeString(hexSum)

	switch {
	case !ok || err != nil || len(raw) != sha256.Size || strings.ToLower(hexSum) != hexSum:
		return fmt.Errorf("%w: the digest is not valid", errFileSet)
	case !fileSetLimits(set).Valid():
		return fmt.Errorf("%w: a limit of the pool is not in the range of this launcher", errFileSet)
	case set.ManifestSize <= 0 || set.TarSize <= 0:
		return fmt.Errorf("%w: a size is not above 0", errFileSet)
	case set.ManifestSize > set.Limits.Manifest:
		return fmt.Errorf("%w: the manifest has %d bytes, and the limit of the pool is %d", errFileSet,
			set.ManifestSize, set.Limits.Manifest)
	case set.TarSize > set.Limits.Tar:
		return fmt.Errorf("%w: the tar file has %d bytes, and the limit of the pool is %d", errFileSet,
			set.TarSize, set.Limits.Tar)
	default:
		return nil
	}
}

// checkMoved checks that the checkout is still a directory of the user of the steps with
// the mode of the launcher, after the move of the files to it.
//
// Defense in depth: the child makes such a directory and moves it; this check stays so
// that a child that lies cannot put a directory of another user in its place.
func (r *phaseRun) checkMoved() error {
	root, err := os.OpenRoot(r.cfg.WorkDir)
	if err != nil {
		return fmt.Errorf("open the work directory: %w", err)
	}

	return errors.Join(r.identity.checkDir(root, filepath.Base(r.checkout)), root.Close())
}

// removeStaging removes the staging directory of a failed file set, when a child that was
// stopped left it. No step starts after it, so a failure changes only what stays on the
// disk, and the log has it. A child whose end is not proven can still write, so its
// directory stays.
func (r *phaseRun) removeStaging(ctx context.Context, cause error) {
	if errors.Is(cause, errCheckoutStuck) {
		r.log.WarnContext(ctx, "the staging directory stays", slog.Any("error", cause))

		return
	}

	root, err := os.OpenRoot(r.cfg.WorkDir)
	if err == nil {
		if _, err = root.Lstat(stepchild.StagingName); errors.Is(err, fs.ErrNotExist) {
			err = nil
		} else if err == nil {
			err = r.identity.remove(root, stepchild.StagingName)
		}

		err = errors.Join(err, root.Close())
	}

	if err != nil {
		r.log.WarnContext(ctx, "remove the staging directory", slog.Any("error", err))
	}
}
