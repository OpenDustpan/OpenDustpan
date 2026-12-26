package runnerapi

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"opendustpan.org/opendustpan/internal/api/faultlog"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/launcher"
	"opendustpan.org/opendustpan/pkg/runner"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// The values of the change "release" of the entry of a refused claim.
const (
	releaseResultReleased    = "released"
	releaseResultFailed      = "failed"
	releaseResultPhaseFailed = "phase-failed"
)

// changeExitCode and changeRelease are the keys of the changes of the entry of
// a refused claim.
const (
	changeExitCode = "exitCode"
	changeRelease  = "release"
	changeRefusal  = "refusal"
)

// refusalAuditTimeout bounds the append of the entry of a refused claim. The append
// does not stop when the request ends, so a runner that closes its connection
// leaves no claim that was released without a record.
const refusalAuditTimeout = 10 * time.Second

// errNoRefusalAudit is the error of a handler that has no audit store, so it
// cannot record a refused claim.
var errNoRefusalAudit = errors.New("the server has no audit store for the entry of a refused claim")

// releaseKind says what the reason of a release asks for.
type releaseKind struct {
	// reason is the reason for the claimer.
	reason job.ReleaseReason
	// recorded is true for a refusal, which writes the entry claim-refused.
	recorded bool
}

// checkRelease reads the reason and the exit code of a release with an
// allowlist. launcher-exit has an exit code that asks for a release, and
// operation-pod-refused has a refusal code. Any other exit code or refusal code, or
// one with another refusal reason, returns runner.ErrInvalid. Any other reason is a
// plain give-back: runner.CheckReleaseReason checks its text, and the release
// writes the entry claim-released with it.
//
// Defense in depth: job.DurableClaimer.Release checks the value of its reason
// too, and the coordinator checks the exit code before it sends it. This check
// does not rely on either of them.
func checkRelease(req *protocol.ReleaseRequest) (releaseKind, error) {
	switch req.Reason {
	case protocol.ReleaseReasonOperationPodRefused:
		return checkPodRefusal(req)
	case protocol.ReleaseReasonStepUserRefused:
		return checkPlainRefusal(req, job.ReleaseStepUserRefused)
	case protocol.ReleaseReasonImagePullFailed:
		return checkPlainRefusal(req, job.ReleaseImagePullFailed)
	case protocol.ReleaseReasonSandboxStartFailed:
		return checkPlainRefusal(req, job.ReleaseSandboxStartFailed)
	case protocol.ReleaseReasonWorkRefused:
		return checkPlainRefusal(req, job.ReleaseWorkRefused)
	case protocol.ReleaseReasonLauncherExit:
		return checkLauncherExit(req)
	default:
		if err := runner.CheckReleaseReason(req.Reason); err != nil {
			return releaseKind{}, err
		}

		// Defense in depth: the cases above take a refusal code only with its own
		// reason. This check stays so that a refusal code never rides on a plain
		// give-back with no entry. It does not rely on the coordinator.
		if req.Refusal != "" {
			return releaseKind{}, fmt.Errorf("%w: a refusal code needs the reason %s", runner.ErrInvalid,
				protocol.ReleaseReasonOperationPodRefused)
		}

		return releaseKind{reason: job.ReleaseGiveBack, recorded: false}, nil
	}
}

// checkLauncherExit checks a release with the reason launcher-exit: it needs an exit
// code that asks for a release, and has no refusal code.
func checkLauncherExit(req *protocol.ReleaseRequest) (releaseKind, error) {
	if req.ExitCode == nil || !asksForRelease(*req.ExitCode) {
		return releaseKind{}, fmt.Errorf("%w: the reason %s needs an exit code of 64, 65, 66 or 67",
			runner.ErrInvalid, req.Reason)
	}

	if req.Refusal != "" {
		return releaseKind{}, fmt.Errorf("%w: the reason %s has no refusal code", runner.ErrInvalid, req.Reason)
	}

	return releaseKind{reason: job.ReleaseLauncherExit, recorded: true}, nil
}

// checkPlainRefusal checks a release with a refusal reason that takes no exit code
// and no refusal code. reason is its value for the claimer.
func checkPlainRefusal(req *protocol.ReleaseRequest, reason job.ReleaseReason) (releaseKind, error) {
	if req.ExitCode != nil {
		return releaseKind{}, fmt.Errorf("%w: the reason %s has no exit code", runner.ErrInvalid, req.Reason)
	}

	if req.Refusal != "" {
		return releaseKind{}, fmt.Errorf("%w: the reason %s has no refusal code", runner.ErrInvalid, req.Reason)
	}

	return releaseKind{reason: reason, recorded: true}, nil
}

// checkPodRefusal checks a release with the reason operation-pod-refused: it
// needs a refusal code from launcher.PodRefusalCodes and no exit code.
func checkPodRefusal(req *protocol.ReleaseRequest) (releaseKind, error) {
	if req.ExitCode != nil || !launcher.PodRefusalCode(req.Refusal).Valid() {
		return releaseKind{}, fmt.Errorf("%w: the reason %s needs a known refusal code and no exit code",
			runner.ErrInvalid, req.Reason)
	}

	return releaseKind{reason: job.ReleaseOperationPodRefused, recorded: true}, nil
}

// asksForRelease reports whether the exit code of the launcher has the
// disposition release.
func asksForRelease(code int) bool {
	const maxExit = 255
	if code < 0 || code > maxExit {
		return false
	}

	return launcher.DispositionFor(launcher.ExitCode(code)) == launcher.DispositionRelease
}

// refusalOutcome is what a release with a refusal reason did: the request, the
// job of the phase, and the error of the release.
type refusalOutcome struct {
	req    *protocol.ReleaseRequest
	jobID  job.ID
	relErr error
}

// finishRefusal writes the entry of a refused claim after its release, and
// answers. A failed release writes an entry with the result failed, and
// answers with the error of the release. A failed append answers with an
// error, and the release stays.
func (h *Handler) finishRefusal(w http.ResponseWriter, r *http.Request, c *call, out *refusalOutcome) {
	ctx := r.Context()

	result := releaseResultFailed
	if out.relErr == nil {
		result = h.releaseResultOf(ctx, out.jobID)
	}

	appendErr := h.recordClaimRefusal(r, &c.runner, out.req, result)

	switch {
	case out.relErr != nil:
		h.writeError(ctx, w, out.relErr)
	case appendErr != nil:
		h.writeError(ctx, w, appendErr)
	default:
		h.logger.InfoContext(ctx, "runner released a refused claim", slog.String("runner", c.runner.ID),
			slog.String("reason", out.req.Reason), slog.String("release", result))
		w.WriteHeader(http.StatusNoContent)
	}
}

// recordClaimRefusal writes the entry of a refused claim after the release.
// The release result is released, failed, or phase-failed when the release
// ended the job. An append error is logged and returned, and the release
// stays. The append uses a context that the end of the request does not stop.
func (h *Handler) recordClaimRefusal(
	r *http.Request, rn *runner.Runner, req *protocol.ReleaseRequest, result string,
) error {
	if h.audit == nil {
		return errNoRefusalAudit
	}

	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), refusalAuditTimeout)
	defer cancel()

	fence, err := h.fenceOf(r, rn.Namespace)
	if err != nil {
		faultlog.LogFault(ctx, h.logger, "no entry for a refused claim: the fence failed", faultlog.Cause(err),
			"runnerapi.claim-refused")

		return err
	}

	e := h.entry(r, rn.Namespace, rn.ID, runner.AuditRules()[runner.EventClaimRefused], h.now())
	e.Outcome = audit.OutcomeDenied
	e.Reason = req.Reason
	e.Changes = []audit.Change{
		auditChange(changeEvent, string(runner.EventClaimRefused)),
		auditChange(changeReason, req.Reason),
	}

	if req.ExitCode != nil {
		e.Changes = append(e.Changes, auditChange(changeExitCode, strconv.Itoa(*req.ExitCode)))
	}

	if req.Refusal != "" {
		e.Changes = append(e.Changes, auditChange(changeRefusal, req.Refusal))
	}

	e.Changes = append(e.Changes, auditChange(changeRelease, result))

	if _, err = h.audit.Append(ctx, fence, e); err != nil {
		faultlog.LogFault(ctx, h.logger, "audit append failed for a refused claim, and the release stays",
			faultlog.Cause(err), "runnerapi.claim-refused")

		if h.onAuditErr != nil {
			h.onAuditErr()
		}

		return fmt.Errorf("append entry of a refused claim: %w", err)
	}

	return nil
}

// releaseResultOf returns the release result for the job after its release:
// phase-failed when the job ended failed, else released.
func (h *Handler) releaseResultOf(ctx context.Context, id job.ID) string {
	if h.jobs == nil || id == "" {
		return releaseResultReleased
	}

	j, err := h.jobs.Get(ctx, id)
	if err == nil && j.State == job.StateFailed {
		return releaseResultPhaseFailed
	}

	return releaseResultReleased
}
