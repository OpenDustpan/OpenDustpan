package run

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"path/filepath"

	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/launcher"
	"opendustpan.org/opendustpan/pkg/launcher/session"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// unstoredStateFileName is the recovery file that OpenTofu writes in its
// working directory when it cannot store the final state.
const unstoredStateFileName = "errored.tfstate"

// stateFileFingerprint is the size and SHA-256 of the recovery file before a
// changing step starts.
type stateFileFingerprint struct {
	size int64
	sha  string
}

// recoveryWatch keeps the path and the baseline of the recovery file of one
// changing step. A nil watch means that the step cannot change resources or
// that its directory names no valid path in the checkout.
type recoveryWatch struct {
	path     string
	baseline *stateFileFingerprint
}

// statePath returns the path of errored.tfstate in the directory of step,
// relative to the checkout. It returns false for a path that is not valid.
func (r *phaseRun) statePath(step *protocol.Step) (string, bool) {
	rel := unstoredStateFileName
	if step.Dir != "" {
		rel = filepath.Join(step.Dir, rel)
	}

	if !job.ValidOutputPath(rel) {
		return "", false
	}

	if r.codeDir != "" {
		rel = filepath.Join(r.codeDir, rel)
	}

	if !job.ValidOutputPath(rel) {
		return "", false
	}

	return rel, true
}

// beginRecovery opens and hashes the recovery file of a changing step before
// its processes start. A missing or unreadable file leaves no baseline, so
// the file after the step is new and the launcher reports a loss if it cannot
// read it safely.
func (r *phaseRun) beginRecovery(step *protocol.Step) *recoveryWatch {
	if !step.ChangesResources {
		return nil
	}

	path, ok := r.statePath(step)
	if !ok {
		return nil
	}

	w := &recoveryWatch{path: path, baseline: nil}
	f, size, err := r.identity.openStateFile(r.checkout, path)

	switch {
	case errors.Is(err, errPlanFileMissing), err != nil:
		return w
	default:
	}

	sum, hashErr := hashPlanFile(f, size)
	closeQuietly(f)

	if hashErr == nil {
		w.baseline = &stateFileFingerprint{size: size, sha: sum}
	}

	return w
}

// finishRecovery uploads the recovery file of a changing step after all its
// processes ended and before the step end. It returns nil when the step left
// no new file. Every other result is a kept or lost report for the finish.
func (r *phaseRun) finishRecovery(
	ctx context.Context, step *protocol.Step, log launcher.Masker, w *recoveryWatch,
) *protocol.UnstoredState {
	if w == nil {
		return nil
	}

	f, size, err := r.identity.openStateFile(r.checkout, w.path)

	var report *protocol.UnstoredState

	switch {
	case errors.Is(err, errPlanFileMissing):
		return nil
	case errors.Is(err, errStateTooLarge):
		if large, ok := errors.AsType[*fileTooLargeError](err); ok {
			report = lostReport(step.Name, job.UnstoredTooLarge, &large.size, "")
		} else {
			report = lostReport(step.Name, job.UnstoredTooLarge, nil, "")
		}
	case err != nil:
		report = lostReport(step.Name, job.UnstoredNotReadable, nil, "")
	default:
		report = r.newRecoveryReport(ctx, step, f, size, w.baseline)
		closeQuietly(f)
	}

	if report != nil {
		r.noteRecovery(log, report)
	}

	return report
}

// newRecoveryReport hashes an open recovery file, compares it with the
// baseline, and uploads it when it is new. The caller closes f.
func (r *phaseRun) newRecoveryReport(
	ctx context.Context, step *protocol.Step,
	f io.ReaderAt, size int64, baseline *stateFileFingerprint,
) *protocol.UnstoredState {
	sum, err := hashPlanFile(f, size)
	if err != nil {
		return lostReport(step.Name, job.UnstoredNotReadable, &size, "")
	}

	if baseline != nil && baseline.size == size && baseline.sha == sum {
		return nil
	}

	// A lost claim cancels the work context, but the late window of the server
	// accepts the file of the original session. The upload has its own bound
	// and never extends the lease.
	uploadCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), lateResultCall)
	defer cancel()

	body := io.NewSectionReader(f, 0, size)

	if err := r.sess.PutUnstoredState(uploadCtx, step.Name, size, sum, body); err != nil {
		if errors.Is(err, session.ErrClaimLost) {
			r.markLost()
		}

		r.log.WarnContext(ctx, "upload the recovery file of a step",
			slog.String("step", step.Name), slog.Any("error", err))

		return lostReport(step.Name, job.UnstoredNotAccepted, &size, sum)
	}

	return &protocol.UnstoredState{
		Step: step.Name, Result: job.UnstoredKept, Size: &size, SHA256: sum, Reason: "",
	}
}

// lostReport returns a lost recovery file report. size and sha are nil or
// empty when the launcher did not read that value.
func lostReport(step, reason string, size *int64, sha string) *protocol.UnstoredState {
	var copied *int64
	if size != nil {
		v := *size
		copied = &v
	}

	return &protocol.UnstoredState{
		Step: step, Result: job.UnstoredLost, Size: copied, SHA256: sha, Reason: reason,
	}
}

// noteRecovery writes a fixed line about the recovery file to the step log.
// It holds the reason, size and hash and never the path or the content.
func (r *phaseRun) noteRecovery(log launcher.Masker, report *protocol.UnstoredState) {
	if report == nil || log == nil {
		return
	}

	var text string
	switch report.Result {
	case job.UnstoredKept:
		text = "the launcher uploaded the recovery file of the step"
	case job.UnstoredLost:
		text = "the launcher could not upload the recovery file of the step: " + report.Reason
	default:
		return
	}

	if report.Size != nil {
		text = fmt.Sprintf("%s (%d bytes)", text, *report.Size)
	}

	if report.SHA256 != "" {
		text += ", sha256 " + report.SHA256
	}

	r.note(log, text)
}
