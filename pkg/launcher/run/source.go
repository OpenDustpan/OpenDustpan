package run

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"time"

	"opendustpan.org/opendustpan/pkg/launcher"
	"opendustpan.org/opendustpan/pkg/launcher/checkout"
	"opendustpan.org/opendustpan/pkg/launcher/session"
	"opendustpan.org/opendustpan/pkg/launcher/stepchild"
	"opendustpan.org/opendustpan/pkg/runner"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
	"opendustpan.org/opendustpan/pkg/source/gitpack"
)

// sourceWait is the wait before the launcher asks again for a source that is
// not ready, when the server names no time.
const sourceWait = 5 * time.Second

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

// runWork gets the source of the job and runs its steps. It returns the outcome of
// the phase and the exit code after the report.
func (r *phaseRun) runWork(ctx context.Context) (protocol.Finish, launcher.ExitCode) {
	if src := r.sess.Assignment.Source; src != nil {
		if err := r.getSource(ctx, src); err != nil {
			r.log.WarnContext(ctx, "get the source", slog.Any("error", err))

			return protocol.Finish{
				Succeeded: false, Message: "source: " + stepchild.OneReason(err.Error()),
			}, launcher.ExitSource
		}
	}

	return r.runSteps(ctx), launcher.ExitOK
}

// getSource downloads the pack of src and writes the files of its commit to the
// checkout. After an error, no step may start.
func (r *phaseRun) getSource(ctx context.Context, src *protocol.Source) error {
	work, stop := r.untilStopped(ctx)

	err := r.sourceFiles(work, src)

	stop()

	return r.endSource(ctx, err)
}

// endSource returns err, the error of the work on the source, or the reason why the
// launcher starts no more work.
func (r *phaseRun) endSource(ctx context.Context, err error) error {
	// The cause says more than the call that it ended: a cancel, a lost claim or a
	// stop. This check also refuses a stop that came after the last read of the
	// context.
	if why := r.stopReason(); why != "" {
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

// stopReason returns why the launcher starts no more work, or "".
func (r *phaseRun) stopReason() string {
	switch {
	case r.isLost():
		return claimLostReason
	case r.isCanceled():
		return canceledReason
	}

	select {
	case <-r.cfg.Stop:
		return stopSignalReason
	default:
		return ""
	}
}

// untilStopped returns a context that ends when the claim is lost, when the job is
// canceled or when the platform stops the launcher. The caller calls the function
// that it returns when the work ended. After it, the changes of the state go to the
// steps again.
func (r *phaseRun) untilStopped(ctx context.Context) (context.Context, func()) {
	work, cancel := context.WithCancel(ctx)
	done := make(chan struct{})

	go func() {
		defer close(done)
		defer cancel()

		for r.stopReason() == "" {
			select {
			case <-work.Done():
				return
			case <-r.cfg.Stop:
			case <-r.events:
			}
		}
	}()

	return work, func() {
		cancel()
		<-done
	}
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

// sourceFiles downloads the pack of src to a file with no name, and writes the
// files of the commit.
func (r *phaseRun) sourceFiles(ctx context.Context, src *protocol.Source) error {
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

	limited, cancel := context.WithTimeout(ctx, stepchild.MaxCheckout)
	defer cancel()

	err = r.identity.writeCheckout(limited, &stepchild.CheckoutInput{
		Commit: src.Commit, Format: src.ObjectFormat, PackSHA256: got.PackSHA256, PackSize: got.Size,
		Limits: checkout.DefaultLimits(), Millis: 0, Directory: r.checkout,
	}, pack.read, spool.write)
	if err != nil {
		r.removeCheckout(ctx, err)
	}

	return err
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
// commit. It waits at most runner.SourceWait for a source that is not ready and for
// the bytes together.
func (r *phaseRun) download(ctx context.Context, src *protocol.Source, w *os.File) (session.Source, error) {
	limit := r.cfg.sourceLimit
	if limit <= 0 {
		limit = runner.SourceWait
	}

	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()

	var (
		got session.Source
		sum hash.Hash
	)

	size, err := packLimit(src)
	if err != nil {
		return got, err
	}

	err = r.whenReady(ctx, func() error {
		// Each call starts at the first byte again.
		sum = sha256.New()

		if truncErr := rewind(w); truncErr != nil {
			return truncErr
		}

		var getErr error

		got, getErr = r.sess.GetSource(ctx, io.MultiWriter(w, sum), size)

		return getErr
	})
	if err != nil {
		if ctx.Err() != nil {
			err = fmt.Errorf("%w: %w", errSourceTime, err)
		}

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
