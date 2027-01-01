package run

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/launcher"
	"opendustpan.org/opendustpan/pkg/launcher/internal/checkout"
	"opendustpan.org/opendustpan/pkg/launcher/internal/gitpack"
	"opendustpan.org/opendustpan/pkg/launcher/session"
	"opendustpan.org/opendustpan/pkg/launcher/stepchild"
	"opendustpan.org/opendustpan/pkg/runner"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// sourceWait is the wait before the launcher asks again for a source that is
// not ready, when the server names no time.
const sourceWait = 5 * time.Second

// maxCodeDirectory is the longest directory of a code location, in bytes.
const maxCodeDirectory = 512

// Errors of the source.
var (
	// errSource reports a source that the launcher refuses.
	errSource = errors.New("the source is not the source of the assignment")
	// errSourceTime reports a source that did not come in time.
	errSourceTime = errors.New("the source did not come in time")
	// errSourceStopped reports a cancel, a lost claim or a stop of the launcher.
	errSourceStopped = errors.New("the work on the source stopped")
	// errCheckoutStuck reports a checkout whose end the launcher cannot prove.
	errCheckoutStuck = errors.New("the checkout did not end")
)

// noCodeNote is the line in the log of a job with no source.
const noCodeNote = "the job has no code: the steps run in an empty directory"

// runWork gets the source or the file set of the job, then its run variables, and runs its
// steps. It returns the outcome of the phase and the exit code after the report.
func (r *phaseRun) runWork(ctx context.Context) (protocol.Finish, launcher.ExitCode) {
	a := &r.sess.Assignment

	switch {
	case a.Source != nil:
		err := r.getCode(ctx, func(limited context.Context, times *sourceTimes) error {
			return r.writeSource(limited, a.Source, times)
		})
		if err != nil {
			return r.codeFailed(ctx, "source", err), launcher.ExitSource
		}
	case a.FileSet != nil:
		err := r.getCode(ctx, func(limited context.Context, times *sourceTimes) error {
			return r.writeFileSet(limited, a.FileSet, times)
		})
		if err != nil {
			return r.codeFailed(ctx, "file set", err), launcher.ExitSource
		}
	default:
		r.log.WarnContext(ctx, "the assignment has no source: the steps run in an empty checkout")
		r.codeNotes = []string{noCodeNote}
	}

	// The variables come last: the launcher holds no value while it reads the code.
	return r.runWithVariables(ctx), launcher.ExitOK
}

// codeFailed returns the outcome of a phase whose code failed with err. What names the
// kind of the code. It keeps the message for the result after a lost claim, when the claim
// was live at the failure.
func (r *phaseRun) codeFailed(ctx context.Context, what string, err error) protocol.Finish {
	r.log.WarnContext(ctx, "get the code", slog.String("kind", what), slog.Any("error", err))

	message := what + ": " + stepchild.OneReason(r.sourceReason(err))
	if !r.isLost() {
		r.inputFailure = message
	}

	return protocol.Finish{Succeeded: false, Message: message, ResourcesLeft: nil, LeaseLost: false, UnstoredState: nil}
}

// sourceReason returns the text of err for the report of the phase. For code that never
// comes, it is the reason of the server: the person who reads the job needs it, for
// example for a repository that does not exist. The log gets the text of err only.
//
// Defense in depth: the server makes the reason with no token; the mask stays so that a
// server that quotes the request puts no token into the job.
func (r *phaseRun) sourceReason(err error) string {
	failed, ok := errors.AsType[*session.SourceFailedError](err)
	if !ok {
		return err.Error()
	}

	return r.mask.text(failed.Reason())
}

// writeCode downloads the code of a job and writes its files to the checkout. It sets the
// start of the checkout in times.
type writeCode func(ctx context.Context, times *sourceTimes) error

// getCode puts the code of the job into the checkout with write. After an error, no step
// may start.
func (r *phaseRun) getCode(ctx context.Context, write writeCode) error {
	work, stop := r.interruptible(ctx)

	err := r.codeInTime(work, write)

	stop()

	if errors.Is(err, session.ErrClaimLost) {
		r.markLost()
	}

	return r.endSource(ctx, err)
}

// endSource returns err, the error of the work on the source, or the reason why the
// launcher starts no more work.
func (r *phaseRun) endSource(ctx context.Context, err error) error {
	// The cause says more than the call that it ended: a cancel, a lost claim or a
	// stop. This check also refuses a stop that came after the last read of the
	// context.
	if why := r.endReason(); why != "" {
		if err == nil {
			// The stop came after the last file of the checkout.
			r.removeCheckout(ctx, errSourceStopped)
		}

		return errors.Join(fmt.Errorf("%w: %s", errSourceStopped, why), stuckOnly(err))
	}

	return err
}

// stuckOnly returns err when it reports a checkout that did not end, and nil for
// any other error.
func stuckOnly(err error) error {
	if errors.Is(err, errCheckoutStuck) {
		return err
	}

	return nil
}

// removeCheckout removes the files that a failed checkout left. No step starts after
// it, so a failure changes only what stays on the disk, and the log has it. Files that
// were there before the checkout are not its own, so they stay. A checkout whose end
// is not proven can still write, so its directory stays too.
func (r *phaseRun) removeCheckout(ctx context.Context, cause error) {
	if errors.Is(cause, errCheckoutStuck) || errors.Is(cause, checkout.ErrNotEmpty) {
		r.log.WarnContext(ctx, "the checkout directory stays", slog.Any("error", cause))

		return
	}

	root, err := os.OpenRoot(r.cfg.WorkDir)
	if err == nil {
		err = errors.Join(r.identity.remove(root, filepath.Base(r.checkout)), root.Close())
	}

	if err != nil {
		r.log.WarnContext(ctx, "remove the checkout", slog.Any("error", err))
	}
}

// sourceTimes is the start of each part of the work on a source.
type sourceTimes struct {
	// download and checkout are zero for a part that did not start.
	download, checkout time.Time
}

// late returns the error of a source that needed more than limit at the time now. It
// names the time of each part, so that a reader can see which part needs more.
func (t *sourceTimes) late(now time.Time, limit time.Duration, err error) error {
	end, checkoutTime := now, time.Duration(0)
	if !t.checkout.IsZero() {
		end, checkoutTime = t.checkout, now.Sub(t.checkout)
	}

	return fmt.Errorf("%w: the download used %s and the checkout used %s of %s: %w", errSourceTime,
		end.Sub(t.download).Round(time.Microsecond), checkoutTime.Round(time.Microsecond), limit, err)
}

// codeInTime runs write. The download and the checkout share one time limit: the platform
// gives the launcher no more time for the code.
func (r *phaseRun) codeInTime(ctx context.Context, write writeCode) error {
	limit := r.cfg.sourceLimit
	if limit <= 0 {
		limit = runner.SourceWait
	}

	limited, cancel := context.WithTimeout(ctx, limit)
	defer cancel()

	times := sourceTimes{download: r.now(), checkout: time.Time{}}

	err := write(limited, &times)
	if err != nil && errors.Is(limited.Err(), context.DeadlineExceeded) {
		return times.late(r.now(), limit, err)
	}

	return err
}

// writeSource downloads the pack of src to a file with no name, writes the files of
// the commit and finds the directory of the code location.
func (r *phaseRun) writeSource(ctx context.Context, src *protocol.Source, times *sourceTimes) error {
	if err := checkCodeDirectory(src.Directory); err != nil {
		return err
	}

	pack, err := newWorkFile(r.cfg.WorkDir)
	if err != nil {
		return err
	}

	defer pack.close()

	spool, err := newWorkFile(r.cfg.WorkDir)
	if err != nil {
		return err
	}

	defer spool.close()

	got, err := r.download(ctx, src, pack.write)
	if err != nil {
		return err
	}

	times.checkout = r.now()

	r.codeNotes, err = r.identity.writeCheckout(ctx, &stepchild.CheckoutInput{
		Commit: src.Commit, Format: src.ObjectFormat, PackSHA256: got.PackSHA256, PackSize: got.Size,
		Limits: stepchild.DefaultCheckoutLimits(), Millis: 0, Directory: r.checkout,
		Code: src.Directory, Outputs: planPaths(&r.sess.Assignment),
	}, pack.read, spool.write)
	if err == nil {
		err = r.enterCode(src.Directory)
	}

	if err != nil {
		r.removeCheckout(ctx, err)
	}

	return err
}

// checkCodeDirectory refuses a directory of a code location that is not a clean
// relative path in the repository.
//
// Defense in depth: the server checks the directory when it stores the job, and
// stepDir contains the path when it opens it; this check stays so that a server with a
// fault cannot name another place.
func checkCodeDirectory(dir string) error {
	if dir == "" {
		return nil
	}

	if len(dir) > maxCodeDirectory || dir == "." || strings.ContainsAny(dir, "\\\x00") ||
		filepath.Clean(dir) != dir || !filepath.IsLocal(dir) {
		return fmt.Errorf("%w: the directory is not a clean relative path in the repository", errSource)
	}

	return nil
}

// enterCode makes dir the directory in which the steps start. The checkout must have
// it: a tool that runs in another directory finds no code, and its plan can propose to
// delete everything.
//
// Defense in depth: the checkout refuses such a directory too; this check stays so that a
// step child that lies cannot let a step start in a directory that does not exist.
func (r *phaseRun) enterCode(dir string) error {
	r.codeDir = dir

	if _, err := r.stepDir(""); err != nil {
		return fmt.Errorf("%w: %q: %w", stepchild.ErrNoCode, dir, err)
	}

	return nil
}

// planPaths returns the paths of the outputs of a plan phase. The checkout refuses code
// that has an entry there: the launcher stores the file at such a path as the plan of the
// phase, so the commit could choose a plan that no step made. A path that is not valid
// stays for checkOutputs, which refuses its step.
func planPaths(a *protocol.Assignment) []string {
	if a.Phase != string(job.PhasePlan) {
		return nil
	}

	var paths []string

	for i := range a.Steps {
		for _, o := range a.Steps[i].Outputs {
			if job.ValidOutputPath(o.Path) && !slices.Contains(paths, o.Path) {
				paths = append(paths, o.Path)
			}
		}
	}

	return paths
}

// workFile is a file of the launcher that has no name: no step and no other process
// can open it by a path, and nothing stays after the end of the launcher.
type workFile struct {
	// write reads and writes the file, and read only reads it.
	write, read *os.File
}

// newWorkFile makes a file with the mode 0600 in dir and removes its name.
func newWorkFile(dir string) (*workFile, error) {
	write, err := os.CreateTemp(dir, "source-*")
	if err != nil {
		return nil, fmt.Errorf("make a file for the source: %w", err)
	}

	read, err := os.Open(write.Name())
	if err = errors.Join(err, os.Remove(write.Name())); err != nil {
		err = errors.Join(err, write.Close())
		if read != nil {
			err = errors.Join(err, read.Close())
		}

		return nil, fmt.Errorf("make a file for the source: %w", err)
	}

	return &workFile{write: write, read: read}, nil
}

// close closes both descriptors. The content of the file is of no more use, so an
// error changes nothing.
func (f *workFile) close() {
	closeQuietly(f.write)
	closeQuietly(f.read)
}

// download writes the pack of src to w and checks its hash, its size and its
// commit. The end of ctx ends the wait for a source that is not ready.
func (r *phaseRun) download(ctx context.Context, src *protocol.Source, w *os.File) (session.Source, error) {
	var got session.Source

	sum := sha256.New()

	size, err := packLimit(src)
	if err != nil {
		return got, err
	}

	err = r.whenReady(ctx, func() error {
		// Each call starts at the first byte again.
		sum.Reset()

		if truncErr := rewind(w); truncErr != nil {
			return truncErr
		}

		var getErr error

		got, getErr = r.sess.GetSource(ctx, io.MultiWriter(w, sum), size)

		return getErr
	})
	if err != nil {
		return got, err
	}

	err = checkSource(src, &got, hex.EncodeToString(sum.Sum(nil)))

	return got, err
}

// rewind empties the file w.
func rewind(w *os.File) error {
	if err := w.Truncate(0); err != nil {
		return fmt.Errorf("empty the file of the source: %w", err)
	}

	if _, err := w.Seek(0, io.SeekStart); err != nil {
		return fmt.Errorf("empty the file of the source: %w", err)
	}

	return nil
}

// whenReady calls get until the source is ready. A call with no answer has the
// retries of the other calls of the session.
func (r *phaseRun) whenReady(ctx context.Context, get func() error) error {
	for {
		err := r.retry(ctx, get)
		if !errors.Is(err, session.ErrSourceNotReady) {
			return err
		}

		wait := sourceWait

		// Defense in depth: the transport caps the header too; this cap stays so that
		// another transport cannot stall the wait.
		if answer, ok := errors.AsType[*session.Error](err); ok && answer.RetryAfter > 0 {
			wait = min(answer.RetryAfter, runner.MinLease)
		}

		if !r.sleep(ctx, wait) {
			return err
		}
	}
}

// packLimit returns the largest size of the pack of src, after the check of the
// assignment.
func packLimit(src *protocol.Source) (int64, error) {
	top := checkout.DefaultLimits().Pack

	if src.ObjectFormat != string(gitpack.SHA1) && src.ObjectFormat != string(gitpack.SHA256) {
		return 0, fmt.Errorf("%w: the object format is not sha1 or sha256", errSource)
	}

	switch {
	case src.PackSHA256 == "" && src.PackSize == 0:
		// The server did not have the pack at the exchange.
		return top, nil
	case src.PackSHA256 == "" || src.PackSize <= 0:
		return 0, fmt.Errorf("%w: the assignment has only a part of the hash and the size", errSource)
	case src.PackSize > top:
		return 0, fmt.Errorf("%w: the pack has %d bytes, and the limit is %d", checkout.ErrTooLarge, src.PackSize, top)
	default:
		return src.PackSize, nil
	}
}

// checkSource compares what came with the assignment and with the headers.
//
// Defense in depth: the checkout computes the hash of the pack and the ID of each
// object again; this check stays so that a wrong pack never reaches the reader.
func checkSource(src *protocol.Source, got *session.Source, sum string) error {
	switch {
	case got.Commit != src.Commit:
		return fmt.Errorf("%w: the server sent another commit", errSource)
	case got.PackSHA256 != sum:
		return fmt.Errorf("%w: the hash of the pack is not the hash that the server sent", errSource)
	case src.PackSHA256 != "" && src.PackSHA256 != sum:
		return fmt.Errorf("%w: the hash of the pack is not the hash of the assignment", errSource)
	case src.PackSize != 0 && src.PackSize != got.Size:
		return fmt.Errorf("%w: the pack has %d bytes, and the assignment says %d", errSource, got.Size, src.PackSize)
	default:
		return nil
	}
}
