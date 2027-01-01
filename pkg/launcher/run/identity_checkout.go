package run

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"opendustpan.org/opendustpan/pkg/launcher/internal/checkout"
	"opendustpan.org/opendustpan/pkg/launcher/stepchild"
)

// Errors of the checkout.
var (
	// errCheckout reports a checkout that wrote no complete source.
	errCheckout = errors.New("the checkout failed")
	// errAnswerSize ends a child that writes too much.
	errAnswerSize = errors.New("the answer of the checkout is too large")
	// errNoDeadline reports a caller that gives no time limit.
	errNoDeadline = errors.New("the checkout has no time limit")
	// errPackWritable reports a caller that gives the child a file that it can change.
	errPackWritable = errors.New("the file for the child is open for writing")
)

// answer keeps the standard output of the operation checkout, up to
// stepchild.MaxCheckoutAnswer bytes. A longer output ends the copy, so the child
// gets an error.
type answer struct {
	buf bytes.Buffer
}

func (a *answer) Write(p []byte) (int, error) {
	if a.buf.Len()+len(p) > stepchild.MaxCheckoutAnswer {
		return 0, errAnswerSize
	}

	n, err := a.buf.Write(p)
	if err != nil {
		return n, fmt.Errorf("keep the answer: %w", err)
	}

	return n, nil
}

// writeCheckout writes the files of the commit of in to its directory, as the user
// of the steps. The deadline of ctx is its time limit, and it needs one. The end of
// ctx stops the work. The lines are for the log of the job.
func (s stepIdentity) writeCheckout(
	ctx context.Context, in *stepchild.CheckoutInput, pack, spool *os.File,
) ([]string, error) {
	millis, timeErr := checkoutTime(ctx)
	if err := errors.Join(timeErr, checkReadOnly(pack)); err != nil {
		return nil, err
	}

	if s.user == nil {
		notes, writeErr := stepchild.WriteCheckout(ctx, in, pack, spool)
		if writeErr != nil {
			return nil, fmt.Errorf("%w: %w", errCheckout, writeErr)
		}

		return notes, nil
	}

	in.Millis = millis

	raw, err := stepchild.EncodeCheckout(in)
	if err != nil {
		return nil, fmt.Errorf("encode the input of the checkout: %w", err)
	}

	return s.checkoutByChild(ctx, "checkout", raw, []*os.File{pack, spool})
}

// writeFiles is writeCheckout for the file set of in, with unpacker for a launcher with no
// step user. The step child has an unpacker of its own.
func (s stepIdentity) writeFiles(
	ctx context.Context, in *stepchild.FilesInput, unpacker stepchild.FileSetUnpacker, manifest, tar *os.File,
) error {
	millis, timeErr := checkoutTime(ctx)
	if err := errors.Join(timeErr, checkReadOnly(manifest), checkReadOnly(tar)); err != nil {
		return err
	}

	if s.user == nil {
		if err := stepchild.WriteFiles(ctx, in, unpacker, manifest, tar); err != nil {
			if refusal, ok := errors.AsType[*stepchild.FileSetError](err); ok && refusal.TooLarge {
				return fmt.Errorf("%w: too-large: %w", errCheckout, err)
			}

			return fmt.Errorf("%w: %w", errCheckout, err)
		}

		return nil
	}

	in.Millis = millis

	raw, err := stepchild.EncodeFiles(in)
	if err != nil {
		return fmt.Errorf("encode the input of the checkout: %w", err)
	}

	_, err = s.checkoutByChild(ctx, "files", raw, []*os.File{manifest, tar})

	return err
}

// checkoutTime returns the time until the deadline of ctx, in milliseconds.
func checkoutTime(ctx context.Context) (int64, error) {
	end, ok := ctx.Deadline()
	if !ok {
		return 0, errNoDeadline
	}

	return max(1, min(time.Until(end), stepchild.MaxCheckout).Milliseconds()), nil
}

// checkoutByChild runs the operation of the step child with the input raw and the
// descriptors of files. The end of ctx stops the child.
func (s stepIdentity) checkoutByChild(
	ctx context.Context, operation string, raw []byte, files []*os.File,
) ([]string, error) {
	var (
		out    answer
		errOut capped
	)

	cmd := s.childCmd([]string{operation}, bytes.NewReader(raw), &out, &errOut, files)
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("%w: start: %w", ErrStepChild, err)
	}

	done := make(chan error, 1)

	go func() { done <- cmd.Wait() }()

	select {
	case err := <-done:
		return checkoutResult(out.buf.Bytes(), &errOut, err)
	case <-ctx.Done():
		return nil, errors.Join(fmt.Errorf("%w: %w", errCheckout, ctx.Err()), s.endCheckout(cmd.Process.Pid, done))
	}
}

// checkReadOnly refuses a file that is open for writing. The child runs as the user of the
// steps, and a child that lies could change the file of the launcher.
func checkReadOnly(f *os.File) error {
	flags, err := unix.FcntlInt(f.Fd(), unix.F_GETFL, 0)
	if err != nil {
		return fmt.Errorf("%w: read the mode of the file: %w", errCheckout, err)
	}

	if flags&unix.O_ACCMODE != unix.O_RDONLY {
		return fmt.Errorf("%w: %w", errCheckout, errPackWritable)
	}

	return nil
}

// endCheckout stops the child with the process ID pid and waits for its end. The
// child leads its own process group. The launcher has no right to signal it, so
// another child of the same user does.
func (s stepIdentity) endCheckout(pid int, done <-chan error) error {
	killErr := s.signalGroup(pid, syscall.SIGKILL)

	timer := time.NewTimer(childWait)
	defer timer.Stop()

	select {
	case err := <-done:
		// The end is what counts. The error is that of a killed process.
		_ = err

		return nil
	case <-timer.C:
		return errors.Join(fmt.Errorf("%w in %s after the signal", errCheckoutStuck, childWait), killErr)
	}
}

// checkoutResult returns nil only when the child ended with the code 0 and gave the
// result ok.
func checkoutResult(raw []byte, errOut *capped, waitErr error) ([]string, error) {
	a, err := stepchild.ReadCheckoutAnswer(raw)

	switch {
	case err != nil && waitErr != nil:
		return nil, fmt.Errorf("%w: %s", errCheckout, childMessage(errOut, waitErr))
	case err != nil:
		return nil, fmt.Errorf("%w: %w", errCheckout, err)
	case a.Result == stepchild.CheckoutNotEmpty:
		return nil, fmt.Errorf("%w: %w", errCheckout, checkout.ErrNotEmpty)
	case a.Result != stepchild.CheckoutOK:
		return nil, fmt.Errorf("%w: %s: %s", errCheckout, a.Result, a.Reason)
	case waitErr != nil:
		return nil, fmt.Errorf("%w: the child gave the result ok and ended with an error: %w", errCheckout, waitErr)
	default:
		return a.Notes, nil
	}
}
