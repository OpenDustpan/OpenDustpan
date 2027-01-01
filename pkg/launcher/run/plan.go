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
	"strings"
	"sync/atomic"

	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/launcher"
	"opendustpan.org/opendustpan/pkg/launcher/session"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// errPlanRefused reports a plan that the launcher does not store or apply. Its
// text is a reason for people, and holds no content of the plan.
var errPlanRefused = errors.New("the launcher refused the plan")

// The reasons of a step that a cancel or a stop signal ended.
const (
	canceledReason = "the job was canceled"
	stopReason     = "the launcher got a stop signal"
)

// The work of the launcher with a plan, for the reason "the launcher could not".
const (
	storeWork = "store the plan of the phase"
	readWork  = "read the plan to apply"
)

// planRefusalError is an error with the text reason alone, that wraps errPlanRefused.
type planRefusalError struct{ reason string }

func (e *planRefusalError) Error() string { return e.reason }

func (*planRefusalError) Unwrap() error { return errPlanRefused }

// refusePlanf returns a planRefusalError with the formatted reason.
func refusePlanf(format string, args ...any) error {
	return &planRefusalError{reason: fmt.Sprintf(format, args...)}
}

// checkOutputs refuses a step that declares an output that the launcher cannot
// store: an output of a phase that is not a plan phase, an output that is not a
// part of a plan, a path out of the checkout, and a kind that the phase declares
// twice.
//
// Defense in depth: the server checks the outputs at the start of a job; this
// check stays so that a hostile output in an assignment never reaches a path.
func (r *phaseRun) checkOutputs(step *protocol.Step) error {
	// Defense in depth: the step can change after the assignment check.
	if err := r.sess.Assignment.CheckStepDisplay(step); err != nil {
		return refusePlanf("%s", err)
	}

	return r.checkOutputSources(step)
}

func (r *phaseRun) checkOutputSources(step *protocol.Step) error {
	for _, o := range step.Outputs {
		// The kind comes from the assignment, so it may hold CR or LF: remove
		// both before the kind goes into the reason and the log.
		kind := strings.NewReplacer("\r", "", "\n", "").Replace(o.Kind)

		switch {
		case r.sess.Assignment.Phase != string(job.PhasePlan):
			return refusePlanf("the step declares output %q, and only a plan phase stores an output", kind)
		case o.Kind != string(job.OutputPlanDisplay) && o.Kind != string(job.OutputPlanApply):
			return refusePlanf("this launcher release cannot upload output %q", kind)
		case o.StandardOutput:
			// Never send a structured preview to the log while capture is unavailable.
			return refusePlanf("this launcher release cannot capture the Pulumi preview")
		case len(o.Args) != 0 && !validOutputProgram(o):
			return refusePlanf("the program of output %q is not valid", kind)
		case len(o.Args) == 0 && !job.ValidOutputPath(o.Path):
			return refusePlanf("the path of output %q is not inside the directory of the code location", kind)
		case r.countOutputs(o.Kind) != 1:
			return refusePlanf("the phase declares output %q more than once", kind)
		default:
		}
	}

	return nil
}

// countOutputs returns the number of outputs of the kind in the phase.
func (r *phaseRun) countOutputs(kind string) int {
	n := 0

	for i := range r.sess.Assignment.Steps {
		for _, o := range r.sess.Assignment.Steps[i].Outputs {
			if o.Kind == kind {
				n++
			}
		}
	}

	return n
}

// lastOutputStep reports whether step is the last step of the phase that
// declares an output.
func (r *phaseRun) lastOutputStep(step *protocol.Step) bool {
	last := ""

	for i := range r.sess.Assignment.Steps {
		if s := &r.sess.Assignment.Steps[i]; len(s.Outputs) != 0 {
			last = s.Name
		}
	}

	return last != "" && last == step.Name
}

// storePlan uploads the outputs of the phase and commits them as its plan,
// after the last step that declares an output ended with success. A plan that
// the server did not store fails the step, and so the phase: no later phase can
// apply it. The log of the step says what the server stored.
func (r *phaseRun) storePlan(
	ctx context.Context, step *protocol.Step, log launcher.Masker, res stepResult,
) stepResult {
	if !r.lastOutputStep(step) || res.reason != "" || (res.exitCode != 0 && !step.AllowFailure) || r.isLost() {
		return res
	}

	// The wait for a program takes the events of the state itself, so the
	// programs run before the context of the uploads exists.
	kept, err := r.keepOutputs(ctx, step, log)
	defer kept.close()

	work, end := r.interruptible(ctx)
	defer end()

	if err == nil {
		err = r.markDisplay(work, kept)
	}

	var parts []protocol.PlanPart

	if err == nil {
		parts, err = r.uploadOutputs(work, log, kept)
	}

	if err == nil {
		err = r.retry(work, func() error { return r.sess.CommitPlan(work, parts) })
	}

	if err != nil {
		res.reason = r.planFailed(ctx, storeWork, step.Name, err)
		r.note(log, res.reason)

		return res
	}

	r.note(log, "the server stored the plan of the phase")

	return res
}

// uploadOutputs uploads each output of the phase and returns the parts.
func (r *phaseRun) uploadOutputs(
	ctx context.Context, log launcher.Masker, kept keptOutputs,
) ([]protocol.PlanPart, error) {
	var parts []protocol.PlanPart

	for i := range r.sess.Assignment.Steps {
		for _, o := range r.sess.Assignment.Steps[i].Outputs {
			part, err := r.uploadOutput(ctx, o, kept)
			if err != nil {
				return nil, err
			}

			r.note(log, fmt.Sprintf("uploaded %s: %d bytes, sha256 %s", part.Kind, part.Size, part.SHA256))

			parts = append(parts, part)
		}
	}

	return parts, nil
}

// uploadOutput uploads the output o. It reads the file two times: for the hash
// that the proof signs, and for the upload. The server refuses the upload when
// the file changed between the two.
func (r *phaseRun) uploadOutput(
	ctx context.Context, o protocol.Output, kept keptOutputs,
) (protocol.PlanPart, error) {
	if k := kept[o.Kind]; k != nil {
		return r.uploadFile(ctx, o.Kind, k.file, k.size)
	}

	var part protocol.PlanPart

	f, size, err := r.identity.openPlanFile(r.checkout, r.codePath(o.Path))

	switch {
	case errors.Is(err, errPlanFileMissing):
		return part, refusePlanf("the phase left no output %q at %q", o.Kind, o.Path)
	case errors.Is(err, errPlanTooLarge):
		return part, refusePlanf("output %q at %q has more than %d bytes", o.Kind, o.Path, int64(job.MaxPlanPart))
	case err != nil:
		return part, fmt.Errorf("open output %s: %w", o.Kind, err)
	default:
	}

	defer closeQuietly(f)

	return r.uploadFile(ctx, o.Kind, f, size)
}

// uploadFile uploads the first size bytes of f as the part kind.
func (r *phaseRun) uploadFile(ctx context.Context, kind string, f *os.File, size int64) (protocol.PlanPart, error) {
	var part protocol.PlanPart

	sum, err := hashPlanFile(f, size)
	if err != nil {
		return part, err
	}

	part = protocol.PlanPart{Kind: kind, Size: size, SHA256: sum}

	err = r.retry(ctx, func() error {
		return readFrom(io.NewSectionReader(f, 0, size), size, func(body io.Reader) error {
			return r.sess.PutPlanPart(ctx, part, body)
		})
	})
	if err != nil {
		return part, fmt.Errorf("upload output %s: %w", kind, err)
	}

	return part, nil
}

// refusePlan puts the plan of an apply phase in the checkout before a step
// starts, and refuses the step when the checkout does not hold exactly that
// plan. A refusal has an audit record.
func (r *phaseRun) refusePlan(ctx context.Context, step *protocol.Step, log launcher.Masker) (stepResult, bool) {
	if r.sess.Assignment.Plan == nil {
		return stepResult{exitCode: 0, reason: "", unstored: nil}, false
	}

	work, end := r.interruptible(ctx)
	defer end()

	err := r.ensurePlan(work, log)
	if err == nil {
		// Defense in depth: execStarted checks the claim before the start, and
		// the wait loop ends a step that runs; this check stays so that a claim
		// that ended during the read of the plan gets no credentials of a step.
		reason := r.endReason()

		return stepResult{exitCode: -1, reason: reason, unstored: nil}, reason != ""
	}

	reason := r.planFailed(ctx, readWork, step.Name, err)
	r.logRefusal(ctx, r.refuse(ctx, step.Name, reason))
	r.note(log, reason)

	return stepResult{exitCode: -1, reason: reason, unstored: nil}, true
}

// ensurePlan checks that the checkout holds the plan of the assignment at its
// path. It reads the plan from the server when the file does not exist. It
// checks the file by its name before each step, so a step that changed the file
// stops the phase before the next step.
func (r *phaseRun) ensurePlan(ctx context.Context, log launcher.Masker) error {
	part, path, err := planToApply(&r.sess.Assignment)
	if err != nil {
		return err
	}

	err = r.checkPlanAt(path, part)
	if !errors.Is(err, errPlanFileMissing) {
		return err
	}

	if err := r.downloadPlan(ctx, path, part); err != nil {
		return err
	}

	if err := r.checkPlanAt(path, part); err != nil {
		return err
	}

	r.note(log, fmt.Sprintf("wrote the plan %s to %q: %d bytes, sha256 %s", r.sess.Assignment.Plan.ID, path,
		part.Size, part.SHA256))

	return nil
}

// validPlanID reports whether id has only the characters of the ID of a plan.
func validPlanID(id string) bool {
	return id != "" && !strings.ContainsFunc(id, func(c rune) bool {
		return !strings.ContainsRune("abcdefghijklmnopqrstuvwxyz0123456789-", c)
	})
}

// validPart reports whether the size and the hash of p are valid.
func validPart(p protocol.PlanPart) bool {
	return p.Size >= 0 && p.Size <= job.MaxPlanPart && job.ValidHash(p.SHA256)
}

// planToApply checks the plan of the assignment a with an allowlist, and returns
// its part plan-apply and the path of that part.
//
// Defense in depth: the server checks the stored plan before it sends it; this
// check stays so that a hostile assignment never reaches a path, a limit or a
// comparison.
func planToApply(a *protocol.Assignment) (protocol.PlanPart, string, error) {
	var part protocol.PlanPart

	if a.Phase != string(job.PhaseApply) {
		return part, "", refusePlanf("the assignment gives a plan to a phase that is not an apply phase")
	}

	found := 0

	for _, p := range a.Plan.Parts {
		if p.Kind == string(job.OutputPlanApply) {
			part = p
			found++
		}
	}

	switch {
	case found != 1:
		return part, "", refusePlanf("the plan to apply has %d parts plan-apply, want 1", found)
	case !validPart(part):
		return part, "", refusePlanf("the size or the SHA-256 of the plan to apply is not valid")
	case !job.ValidOutputPath(a.Plan.ApplyPath):
		return part, "", refusePlanf("the assignment gives no valid path for the plan to apply")
	case !validPlanID(a.Plan.ID):
		return part, "", refusePlanf("the ID of the plan to apply is not valid")
	default:
		return part, a.Plan.ApplyPath, nil
	}
}

// codePath returns the path of an output from the checkout. path is relative to the
// directory of the code location, where the steps start. A path that is not valid
// stays as it is, so that the join cannot make it valid: planFile refuses it.
func (r *phaseRun) codePath(path string) string {
	if !job.ValidOutputPath(path) {
		return path
	}

	return filepath.Join(r.codeDir, path)
}

// checkPlanAt compares the file at path in the directory of the code location with
// part.
func (r *phaseRun) checkPlanAt(path string, part protocol.PlanPart) error {
	f, size, err := r.identity.openPlanFile(r.checkout, r.codePath(path))
	if errors.Is(err, errPlanTooLarge) {
		return errOtherPlan(path)
	}

	if err != nil {
		return fmt.Errorf("open the plan to apply: %w", err)
	}

	defer closeQuietly(f)

	sum, err := hashPlanFile(f, size)
	if err != nil {
		return err
	}

	if size != part.Size || sum != part.SHA256 {
		return errOtherPlan(path)
	}

	return nil
}

// errOtherPlan is the refusal of a file that is not the plan to apply.
func errOtherPlan(path string) error {
	return refusePlanf("the file %q is not the plan of the plan phase", path)
}

// downloadPlan writes the part of the plan from the server to a new file at
// path. It compares the size and the hash of the bytes that it received, and
// empties the file when they differ, so that no step finds another plan.
func (r *phaseRun) downloadPlan(ctx context.Context, path string, part protocol.PlanPart) error {
	f, err := r.identity.createPlanFile(r.checkout, r.codePath(path))
	if err != nil {
		return fmt.Errorf("create the file of the plan in %q: %w", filepath.Dir(path), err)
	}

	defer closeQuietly(f)

	h := sha256.New()

	err = r.retry(ctx, func() error {
		// An earlier try can leave a part of the content.
		if terr := emptyFile(f); terr != nil {
			return terr
		}

		h.Reset()

		return writeTo(io.MultiWriter(f, h), func(w io.Writer) error {
			return r.sess.GetPlanPart(ctx, part.Kind, part.Size, w)
		})
	})

	// The bytes of a short answer have another hash, so this check covers the
	// size too.
	if err == nil && hex.EncodeToString(h.Sum(nil)) != part.SHA256 {
		err = refusePlanf("the server sent a plan with another SHA-256 than the plan of the plan phase")
	}

	if err != nil {
		return errors.Join(err, emptyFile(f))
	}

	return nil
}

// sinkError is a writer that keeps the error of w.
type sinkError struct {
	w   io.Writer
	err error
}

// Write writes p to the writer.
func (s *sinkError) Write(p []byte) (int, error) {
	n, err := s.w.Write(p)
	if err != nil {
		s.err = err

		return n, fmt.Errorf("write: %w", err)
	}

	return n, nil
}

// writeTo calls read with w. An error of w is ErrPlanFile and not an error of
// the server, so the caller does not try the download again.
func writeTo(w io.Writer, read func(io.Writer) error) error {
	sink := &sinkError{w: w, err: nil}

	err := read(sink)
	if sink.err != nil {
		return fmt.Errorf("%w: write the plan: %w", ErrPlanFile, sink.err)
	}

	return err
}

// sourceError is a reader of a file that keeps the error of r.
type sourceError struct {
	r io.Reader
	// left is the number of bytes that r still has to give.
	left int64
	// err is the error of r. An HTTP client can read a body on another goroutine,
	// also after the answer came.
	err atomic.Pointer[error]
}

// Read reads from the reader. A file that ends before its size is an error too.
func (s *sourceError) Read(p []byte) (int, error) {
	n, err := s.r.Read(p)
	s.left -= int64(n)

	switch err {
	case nil:
		return n, nil
	case io.EOF:
		if s.left <= 0 {
			return n, io.EOF
		}

		return n, s.keep(io.ErrUnexpectedEOF)
	default:
		return n, s.keep(err)
	}
}

// keep returns err as an errPlanRead, and keeps it.
func (s *sourceError) keep(err error) error {
	err = fmt.Errorf("%w: %w", errPlanRead, err)
	s.err.Store(&err)

	return err
}

// readFrom calls send with the size bytes of r. An error of r is errPlanRead and
// not an error of the server, so the caller does not try the upload again. An
// answer that ends the phase, and a canceled call, stay the error.
func readFrom(r io.Reader, size int64, send func(io.Reader) error) error {
	source := &sourceError{r: r, left: size, err: atomic.Pointer[error]{}}

	err := send(source)

	failure := source.err.Load()
	if failure == nil || errors.Is(err, session.ErrClaimLost) || errors.Is(err, session.ErrPlanStale) ||
		errors.Is(err, context.Canceled) {
		return err
	}

	return *failure
}

// planCause returns the cause of a failed call of a plan, for the reason of a step: a
// fault of the plan file on this machine, a refusal by the server, or a failed call.
func planCause(err error) string {
	for _, fault := range []error{ErrPlanFile, errPlanRead, errPlanFileMissing} {
		if errors.Is(err, fault) {
			return fault.Error()
		}
	}

	// An answer 429 or 5xx can come from a proxy, so it is no refusal by the server.
	if _, ok := errors.AsType[*session.Error](err); ok && !errors.Is(err, session.ErrUnavailable) {
		return "the server did not accept the call"
	}

	return "the call to the server failed"
}

// emptyFile removes the content of f.
func emptyFile(f *os.File) error {
	if err := f.Truncate(0); err != nil {
		return fmt.Errorf("%w: empty the file: %w", ErrPlanFile, err)
	}

	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return fmt.Errorf("%w: empty the file: %w", ErrPlanFile, err)
	}

	return nil
}

// planFailed records a lost claim and returns the reason of a failed call of a
// plan. what completes "the launcher could not". A refusal gives its own text,
// and any other error goes to the log of the launcher only.
func (r *phaseRun) planFailed(ctx context.Context, what, step string, err error) string {
	if errors.Is(err, session.ErrClaimLost) {
		r.markLost()

		return claimLostReason
	}

	// The server ended the phase with this answer, so nothing is left to report.
	if errors.Is(err, session.ErrPlanStale) {
		r.taken = true
		r.markLost()
	}

	r.log.WarnContext(ctx, "the launcher failed at a plan", slog.String("work", what), slog.String("step", step),
		slog.Any("error", err))

	var refusal *planRefusalError

	switch {
	case errors.As(err, &refusal):
		return refusal.reason
	case errors.Is(err, session.ErrPlanStale):
		return "the state changed after the plan read it, so the server stored no plan: start the job again"
	case r.isLost():
		return claimLostReason
	case r.isCanceled():
		return canceledReason
	// A stop signal during the wait for the next try gives the error of the last
	// try and not a canceled context.
	case errors.Is(err, context.Canceled), r.isStopped() && errors.Is(err, session.ErrUnavailable):
		return stopReason
	default:
		return "the launcher could not " + what + ": " + planCause(err)
	}
}

// interruptible returns a context that ends when the claim is lost, when a
// cancel stops the job, or at a stop signal. The caller calls the function when
// the work ended. The work takes the events of the state, so the function
// signals the state again: the wait for the next step reads it.
func (r *phaseRun) interruptible(ctx context.Context) (context.Context, func()) {
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})

	go func() {
		defer close(done)

		for {
			if r.isLost() || r.isCanceled() {
				cancel()

				return
			}

			select {
			case <-r.events:
			case <-r.cfg.Stop:
				cancel()

				return
			case <-ctx.Done():
				return
			}
		}
	}()

	return ctx, func() {
		cancel()
		<-done
		r.set(func() {})
	}
}
