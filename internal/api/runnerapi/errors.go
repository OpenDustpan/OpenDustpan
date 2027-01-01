package runnerapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"strconv"
	"time"

	"opendustpan.org/opendustpan/internal/api/faultlog"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/internal/logtext"
	"opendustpan.org/opendustpan/internal/proxysessionsvc"
	"opendustpan.org/opendustpan/internal/store/schema"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/maintenance"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/runner"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// errNotFound is the one answer for an unknown namespace, an unknown pool, an
// unknown runner, and a namespace that the caller cannot read.
var errNotFound = errors.New("not found")

// retryAfterSeconds is the default delay for a 429 or 503.
const retryAfterSeconds = 5

// writeError answers err in the error shape of the protocol.
func (h *Handler) writeError(ctx context.Context, w http.ResponseWriter, err error) {
	status, body := classifyProtocol(err)
	h.logFailure(ctx, status, err)

	h.logFenced(ctx, err)

	wait := gitWait(err)

	switch {
	case body.Code == protocol.ErrorSourceNotReady:
		w.Header().Set("Retry-After", strconv.Itoa(retryAfterSeconds))
	case errors.Is(err, errRequestRate):
		w.Header().Set("Retry-After", "1")
	case wait > 0:
		w.Header().Set("Retry-After", strconv.FormatInt(wholeSeconds(wait), 10))
	case status == http.StatusServiceUnavailable || status == http.StatusTooManyRequests:
		w.Header().Set("Retry-After", strconv.Itoa(retryAfterSeconds))
	default:
	}

	reason := ""
	if lateResult(err) {
		reason = lateReason(err)
	}

	h.writeRefusal(ctx, w, refusedRequest{err: err, status: status, body: body, reason: reason})
}

// writeRefusal logs a refusal and answers it. It is the one place that answers a
// status of 400 or more, and a gate test checks that, so no refusal comes without
// its log line.
func (h *Handler) writeRefusal(ctx context.Context, w http.ResponseWriter, refused refusedRequest) {
	h.logRefused(ctx, refused)
	h.writeJSON(ctx, w, refused.status, refused.body)
}

// gitWaitMessage is the answer to a request for the credentials of a step
// while the Git host takes no more calls.
const gitWaitMessage = "the server must wait before it can ask the Git host for a token"

// gitWait returns the wait of a failed git credential, or 0 when err is none or
// the Git host gave no time.
func gitWait(err error) time.Duration {
	if failure, ok := errors.AsType[*gitFailureError](err); ok {
		return failure.wait
	}

	return 0
}

// wholeSeconds returns d in seconds, rounded up, so that a caller that waits
// for the answer never comes back early.
func wholeSeconds(d time.Duration) int64 {
	return int64((d + time.Second - 1) / time.Second)
}

// logFenced logs a fenced write with its wrap context, which the answer never
// holds.
func (h *Handler) logFenced(ctx context.Context, err error) {
	if errors.Is(err, namespace.ErrFenced) {
		h.logger.WarnContext(ctx, "write fenced",
			withRequestID(ctx, slog.String("error", refusalText(err)))...)
	}
}

// refusedRequest is one refusal: the error, and the status and the body of its
// answer. reason is a fixed audit reason of the code, or "": it is never input data.
type refusedRequest struct {
	err    error
	status int
	body   protocol.Error
	reason string
}

// logRefused writes one line for each refusal, with the request ID that the
// answer has in its header, so that an operator finds the line of an answer. A
// fence has its own line, and logFailure writes the line of an answer of 500
// or more: such a refusal gets a second line only when its error has a text
// that the answer does not hold.
//
// A refusal before the server verified the caller logs at Debug without the text
// of its error, so that a flood of forged requests does not fill the log and no
// wrapped secret reaches it. Other refusals log at Warn, with the text when the
// answer does not hold it. The message of an answer can name a value of the
// request, so the line of a text that the answer holds has the code only.
func (h *Handler) logRefused(ctx context.Context, refused refusedRequest) {
	if errors.Is(refused.err, namespace.ErrFenced) {
		return
	}

	hasText := refused.body.Message != refused.err.Error() && refused.body.Message != internalMessage
	if refused.status >= http.StatusInternalServerError && !hasText {
		return
	}

	attrs := withRequestID(ctx, slog.Int("status", refused.status), slog.String("code", refused.body.Code))
	if refused.reason != "" {
		attrs = append(attrs, slog.String("reason", refused.reason))
	}

	// Defense in depth: a caller without credentials causes a Debug line, and the
	// wrap of its error can hold a session or proof detail. The line names no
	// text of the error, and this check stays so that a new caller cannot add the
	// text of err.
	if refusedLevel(ctx, refused.err) == slog.LevelDebug {
		h.logger.DebugContext(ctx, "runner request refused", attrs...)

		return
	}

	if hasText {
		attrs = append(attrs, slog.String("error", refusalText(refused.err)))
	}

	h.logger.WarnContext(ctx, "runner request refused", attrs...)
}

// withRequestID returns attrs with the request ID of ctx, when the ID is safe
// for a log line.
func withRequestID(ctx context.Context, attrs ...any) []any {
	if id, ok := faultlog.RequestID(ctx); ok {
		attrs = append(attrs, slog.String("request_id", id))
	}

	return attrs
}

// quotedText matches from the first quote of a text to its last quote, or to
// its end when it has one quote only.
var quotedText = regexp.MustCompile(`(?s)".*"|".*`)

// refusalText returns the text of err for a log line, without a value of the
// request: an error names such a value in quotes, and the address of a claim
// that overlaps is left out. The text has no hidden rune and a limited length.
//
// Defense in depth: decodeBody and clientRelease make errors that hold no value
// of the request. This function does not rely on them, so that an error of
// another layer that quotes its input puts no token into the log.
func refusalText(err error) string {
	if overlap, _ := errors.AsType[*workspace.OverlapError](err); overlap != nil {
		return logtext.Clean(fmt.Sprintf("%s: blocked by %s", workspace.ErrClaimOverlap, overlap.Blocker))
	}

	return logtext.Clean(quotedText.ReplaceAllLiteralString(err.Error(), "[removed]"))
}

// refusedLevel returns the log level of a refusal. It is Debug until a proof or a
// token of the request verified, whatever the error is, so that a new refusal cannot
// let a caller without credentials fill the log. After that, it is Debug for a
// failed sign-in or proof, for an object that does not exist, and for a source that is
// not ready, because a launcher asks for it again until it is. It is Warn for the others.
func refusedLevel(ctx context.Context, err error) slog.Level {
	if !callerVerified(ctx) {
		return slog.LevelDebug
	}

	if errors.Is(err, identity.ErrUnauthenticated) || errors.Is(err, runner.ErrBadProof) ||
		errors.Is(err, runner.ErrNotFound) || errors.Is(err, errSourceNotReady) {
		return slog.LevelDebug
	}

	return slog.LevelWarn
}

// logFailure logs the status of a failed request. It never holds the error
// text, which may hold driver detail, a token or a key. Only logFenced and
// logRefused log the text of an error, and only for an error that a case of a
// switch knows.
func (h *Handler) logFailure(ctx context.Context, status int, err error) {
	if status >= http.StatusInternalServerError {
		faultlog.LogServer(ctx, h.logger, "runner request failed",
			faultlog.Fields{Status: status, Cause: faultlog.Cause(err), Code: "", Op: ""})
	}
}

// internalMessage is the answer to an error that no case of the protocol
// switch knows.
const internalMessage = "internal error"

// protocolMaker returns the function that builds the status and the body of
// the protocol for err: the message is the sentence of the sentinel that
// matched.
func protocolMaker(err error) func(status int, code string, sentinels ...error) (int, protocol.Error) {
	return func(status int, code string, sentinels ...error) (int, protocol.Error) {
		return status, protocol.Error{Code: code, Message: sentenceOf(err, sentinels), Supported: ""}
	}
}

// classifyProtocol maps an error to the status and the body of the protocol.
// Each code and status is in protocol.Error. The message is the sentence of
// the sentinel that matched, never err.Error(): a wrap adds the name of the
// operation, which the log holds.
func classifyProtocol(err error) (int, protocol.Error) {
	mk := protocolMaker(err)

	// A database that does not answer comes first: the runner tries again
	// after the Retry-After time, whatever else the error wraps.
	if errors.Is(err, namespace.ErrUnavailable) {
		return mk(http.StatusServiceUnavailable, protocol.ErrorUnavailable, namespace.ErrUnavailable)
	}

	if status, body, refused := classifyJob(err, mk); refused {
		return status, body
	}

	switch {
	case errors.Is(err, runner.ErrBadProof), errors.Is(err, runner.ErrReplay), errors.Is(err, runner.ErrProofStale):
		return mk(http.StatusUnauthorized, protocol.ErrorBadProof,
			runner.ErrBadProof, runner.ErrReplay, runner.ErrProofStale)
	case errors.Is(err, runner.ErrKeyExpired):
		return mk(http.StatusUnauthorized, protocol.ErrorKeyExpired, runner.ErrKeyExpired)
	case errors.Is(err, runner.ErrRetired):
		return mk(http.StatusForbidden, protocol.ErrorRetired, runner.ErrRetired)
	case errors.Is(err, runner.ErrTokenUsed):
		return mk(http.StatusUnauthorized, protocol.ErrorTokenUsed, runner.ErrTokenUsed)
	case errors.Is(err, runner.ErrTokenExpired):
		return mk(http.StatusUnauthorized, protocol.ErrorTokenExpired, runner.ErrTokenExpired)
	case errors.Is(err, runner.ErrVersionUnsupported):
		return versionUnsupported(err, mk)
	case errors.Is(err, runner.ErrVersionAhead):
		return mk(http.StatusUpgradeRequired, protocol.ErrorVersionAhead, runner.ErrVersionAhead)
	default:
		return classifySource(err, mk)
	}
}

// versionUnsupported returns the answer to a sender that is too old, with the
// range of releases that this server accepts.
func versionUnsupported(
	err error, mk func(status int, code string, sentinels ...error) (int, protocol.Error),
) (int, protocol.Error) {
	status, body := mk(http.StatusUpgradeRequired, protocol.ErrorVersionUnsupported, runner.ErrVersionUnsupported)

	if refused, ok := errors.AsType[*runner.VersionUnsupportedError](err); ok {
		body.Supported = refused.Supported()
	}

	return status, body
}

// classifyJob maps the errors of the job itself, and not of its runner. The bool
// is false for any other error.
func classifyJob(
	err error, mk func(status int, code string, sentinels ...error) (int, protocol.Error),
) (int, protocol.Error, bool) {
	// A plan that read an old state version failed its phase. The runner does
	// not try the plan again.
	if errors.Is(err, job.ErrPlanStale) {
		status, body := mk(http.StatusConflict, protocol.ErrorPlanStale, job.ErrPlanStale)

		return status, body, true
	}

	// The starter of the job lost its grant or is disabled: the fixed text
	// only, so the answer names no principal and no grant.
	if errors.Is(err, errGrantLost) {
		return http.StatusForbidden, protocol.Error{
			Code: protocol.ErrorGrantLost, Message: grantLostMessage, Supported: "",
		}, true
	}

	return classifyProfile(err)
}

// classifyProxy maps the errors of the paths of the job proxy, and passes any
// other error to classifyProtocolOther. Each answer holds the sentence of its
// sentinel only, never the upstream URL or the credential.
func classifyProxy(
	err error, mk func(status int, code string, sentinels ...error) (int, protocol.Error),
) (int, protocol.Error) {
	switch {
	case errors.Is(err, errWrongSessionKind), errors.Is(err, proxysessionsvc.ErrWrongSessionKind):
		return mk(http.StatusForbidden, protocol.ErrorWrongSessionKind,
			errWrongSessionKind, proxysessionsvc.ErrWrongSessionKind)
	case errors.Is(err, runner.ErrIsolation):
		return mk(http.StatusForbidden, protocol.ErrorIsolationRefused, runner.ErrIsolation)
	case errors.Is(err, proxysessionsvc.ErrRulesNotRenderable):
		return mk(http.StatusUnprocessableEntity, protocol.ErrorRulesNotRenderable,
			proxysessionsvc.ErrRulesNotRenderable)
	case errors.Is(err, proxysessionsvc.ErrNoUpstream):
		return mk(http.StatusNotFound, protocol.ErrorNoUpstream, proxysessionsvc.ErrNoUpstream)
	default:
		return classifyProtocolOther(err, mk)
	}
}

// sentenceOf returns the sentence of the first sentinel that err wraps. The
// switch that calls it matched one of them already; the fallback keeps the
// answer closed if a caller breaks that rule.
func sentenceOf(err error, sentinels []error) string {
	for _, s := range sentinels {
		if errors.Is(err, s) {
			return s.Error()
		}
	}

	return internalMessage
}

// claimRefused maps the errors of the apply claim routes: each answer
// names the missing action, the blocker or the touching version, so the
// caller knows the one command that helps. A denial names the action and
// the unit, never the subject. It reports false when err is no claim
// error.
func claimRefused(err error) (int, protocol.Error, bool) {
	if overlap, _ := errors.AsType[*workspace.OverlapError](err); overlap != nil {
		return http.StatusConflict, protocol.Error{
			Code: protocol.ErrorClaimOverlap, Message: overlap.Error(), Supported: "",
		}, true
	}

	if errors.Is(err, workspace.ErrClaimRequired) {
		return http.StatusConflict, protocol.Error{
			Code: protocol.ErrorClaimRequired, Message: err.Error(), Supported: "",
		}, true
	}

	if touched, _ := errors.AsType[*workspace.TouchedBaseError](err); touched != nil {
		return http.StatusUnprocessableEntity, protocol.Error{
			Code: protocol.ErrorClaimStaleBase, Message: touched.Error(), Supported: "",
		}, true
	}

	if errors.Is(err, errClaimTooLarge) || errors.Is(err, workspace.ErrClaimTooLarge) ||
		errors.Is(err, workspace.ErrClaimInvalid) {
		return http.StatusUnprocessableEntity, protocol.Error{
			Code: protocol.ErrorUnprocessable, Message: err.Error(), Supported: "",
		}, true
	}

	for _, row := range []struct {
		status    int
		code      string
		sentinels []error
	}{
		{
			http.StatusForbidden, protocol.ErrorForbidden,
			[]error{errClaimJobMismatch, workspace.ErrClaimNoApply, identity.ErrDenied},
		},
		{http.StatusConflict, protocol.ErrorClaimClosureUnproven, []error{workspace.ErrClaimReplace}},
		{http.StatusConflict, protocol.ErrorClaimEnded, []error{workspace.ErrClaimEnded}},
		// The runner sends the registration again, and the server reads the
		// newest plan.
		{http.StatusServiceUnavailable, protocol.ErrorUnavailable, []error{workspace.ErrClaimPlanChanged}},
		{http.StatusUnprocessableEntity, protocol.ErrorClaimEmptySet, []error{workspace.ErrClaimEmptySet}},
		{http.StatusUnprocessableEntity, protocol.ErrorClaimBadBase, []error{workspace.ErrClaimBadBase}},
		{http.StatusUnprocessableEntity, protocol.ErrorClaimLocked, []error{workspace.ErrClaimLocked}},
		{http.StatusGone, protocol.ErrorGone, []error{workspace.ErrClaimDeleted}},
		{
			http.StatusNotFound, protocol.ErrorNotFound,
			[]error{workspace.ErrClaimNotFound, workspace.ErrNotFound},
		},
		{http.StatusUnauthorized, protocol.ErrorTokenExpired, []error{identity.ErrJobTokenEnded}},
		{http.StatusUnauthorized, protocol.ErrorBadProof, []error{identity.ErrUnauthenticated}},
	} {
		for _, sentinel := range row.sentinels {
			if errors.Is(err, sentinel) {
				return row.status, protocol.Error{
					Code: row.code, Message: sentinel.Error(), Supported: "",
				}, true
			}
		}
	}

	return 0, protocol.Error{Code: "", Message: "", Supported: ""}, false
}

// sweepFinishRefused maps the refusal of a finish for a sweep session: 400
// with the catalog code runner.sweep-no-finish and the message that a sweep has
// no finish. The audit entry of the refusal names the same code (see
// catalogCodeOf).
func sweepFinishRefused(
	err error, mk func(status int, code string, sentinels ...error) (int, protocol.Error),
) (sweepRefusal, bool) {
	if errors.Is(err, errSweepNoFinish) {
		status, body := mk(http.StatusBadRequest, errcode.RunnerSweepNoFinish, errSweepNoFinish)

		return sweepRefusal{status: status, body: body, code: errcode.RunnerSweepNoFinish}, true
	}

	return sweepRefusal{status: 0, body: protocol.Error{Code: "", Message: "", Supported: ""}, code: ""}, false
}

// sweepRefusal is the answer to a refused request of a sweep session: the
// status, the protocol error body and the code of the catalog.
type sweepRefusal struct {
	status int
	body   protocol.Error
	code   string
}

// catalogCodeOf returns the code that the audit entry of a refused request
// names for err: the code of the catalog when the refusal has one, else the
// wire code of the protocol body.
func catalogCodeOf(err error, body protocol.Error) string {
	if refusal, ok := sweepFinishRefused(err, protocolMaker(err)); ok {
		return refusal.code
	}

	return body.Code
}

// classifyProtocolOther maps the errors of claims and requests.
func classifyProtocolOther(
	err error, mk func(status int, code string, sentinels ...error) (int, protocol.Error),
) (int, protocol.Error) {
	// A report above its bound wraps ErrInvalid, so
	// this check stays before the claim checks and the ErrInvalid case of
	// classifyProtocolRest: the answer is 413 with the protocol error
	// shape, not 400.
	if errors.Is(err, runner.ErrReportTooLarge) {
		return mk(http.StatusRequestEntityTooLarge, protocol.ErrorInvalid, runner.ErrReportTooLarge)
	}

	// The text of the sentinel names the flag that fixes it, so this check stays
	// before the generic not-found case of classifyProtocolRest.
	if errors.Is(err, errSweepStoreOff) {
		return mk(http.StatusNotFound, protocol.ErrorNotFound, errSweepStoreOff)
	}

	if errors.Is(err, job.ErrUnstoredTooLarge) {
		return mk(http.StatusRequestEntityTooLarge, protocol.ErrorTooLarge, job.ErrUnstoredTooLarge)
	}

	if errors.Is(err, job.ErrUnstoredConflict) {
		return mk(http.StatusConflict, protocol.ErrorConflict, job.ErrUnstoredConflict)
	}

	if errors.Is(err, job.ErrUnstoredClosed) {
		return mk(http.StatusConflict, protocol.ErrorClaimLost, job.ErrUnstoredClosed)
	}

	if errors.Is(err, job.ErrUnstoredNone) {
		return mk(http.StatusBadRequest, protocol.ErrorInvalid, job.ErrUnstoredNone)
	}

	if refusal, ok := sweepFinishRefused(err, mk); ok {
		return refusal.status, refusal.body
	}

	if status, body, ok := claimRefused(err); ok {
		return status, body
	}

	// The Git host or the budget of its app named a time to wait. The answer
	// holds a fixed text and the time only.
	if gitWait(err) > 0 {
		return http.StatusServiceUnavailable, protocol.Error{
			Code: protocol.ErrorUnavailable, Message: gitWaitMessage, Supported: "",
		}
	}

	return classifyProtocolRest(err, mk)
}

// classifyProtocolRest maps the errors of claims and requests that are no
// apply claim refusal.
func classifyProtocolRest(
	err error, mk func(status int, code string, sentinels ...error) (int, protocol.Error),
) (int, protocol.Error) {
	switch {
	case errors.Is(err, runner.ErrClaimLost), errors.Is(err, durable.ErrClaimLost), errors.Is(err, job.ErrClaimLost):
		return mk(
			http.StatusConflict, protocol.ErrorClaimLost,
			job.ErrRestored, errJobGone, runner.ErrClaimLost, durable.ErrClaimLost, job.ErrClaimLost,
		)
	case errors.Is(err, job.ErrCanceled), errors.Is(err, durable.ErrCanceled):
		return mk(http.StatusConflict, protocol.ErrorCanceled, job.ErrCanceled, durable.ErrCanceled)
	case errors.Is(err, runner.ErrConflict), errors.Is(err, runner.ErrRunnerOnline), errors.Is(err, job.ErrConflict),
		errors.Is(err, durable.ErrStepDone):
		return mk(
			http.StatusConflict, protocol.ErrorConflict,
			job.ErrLogDiffers, runner.ErrConflict, runner.ErrRunnerOnline, job.ErrConflict, durable.ErrStepDone,
		)
	case errors.Is(err, runner.ErrNotFound), errors.Is(err, durable.ErrNotFound), errors.Is(err, namespace.ErrNotFound),
		errors.Is(err, job.ErrNotFound):
		return mk(
			http.StatusNotFound, protocol.ErrorNotFound,
			runner.ErrNotFound, durable.ErrNotFound, namespace.ErrNotFound, job.ErrNotFound,
		)
	case errors.Is(err, runner.ErrInvalid), errors.Is(err, job.ErrInvalid), errors.Is(err, errBadBody):
		return mk(http.StatusBadRequest, protocol.ErrorInvalid, runner.ErrInvalid, job.ErrInvalid, errBadBody)
	case errors.Is(err, runner.ErrLimit):
		return mk(http.StatusTooManyRequests, protocol.ErrorRateLimited, runner.ErrLimit)
	case errors.Is(err, namespace.ErrFenced):
		// The copy of the sentinel only: a wrap adds the name of the
		// operation, which the log holds.
		return http.StatusServiceUnavailable, protocol.Error{
			Code: protocol.ErrorUnavailable, Message: namespace.ErrFenced.Error(), Supported: "",
		}
	case errors.Is(err, namespace.ErrNotHome),
		errors.Is(err, maintenance.ErrInMaintenance):
		return mk(
			http.StatusServiceUnavailable, protocol.ErrorUnavailable,
			namespace.ErrNotHome, maintenance.ErrInMaintenance,
		)
	case errors.Is(err, schema.ErrBinaryBelowMinimum):
		// The text names both versions and nothing else, so a runner can show it.
		message := schema.ErrBinaryBelowMinimum.Error()
		if below, ok := errors.AsType[*schema.MinimumError](err); ok {
			message = below.WriteText()
		}

		return http.StatusServiceUnavailable, protocol.Error{
			Code: protocol.ErrorUnavailable, Message: message, Supported: "",
		}
	default:
		return http.StatusInternalServerError, protocol.Error{
			Code: protocol.ErrorUnavailable, Message: internalMessage, Supported: "",
		}
	}
}

// errJobGone reports a claim whose job does not exist. A job stays while it
// runs, so only a restore of a backup from before the job can remove it. It is
// always wrapped together with runner.ErrClaimLost.
var errJobGone = errors.New("a restore removed this job: stop the work and examine the resources of the unit")

// errSweepNoFinish reports a finish request for a sweep session. A sweep has
// no finish: the upload of its report ends it.
var errSweepNoFinish = errors.New("a sweep has no finish")

// errSweepStoreOff reports a sweep report sent to a server that has no scan
// store. The route answers 404 with this text.
var errSweepStoreOff = errors.New(
	"the server has no scan store; start it with --database set to a SQLite or PostgreSQL database",
)

// errBadBody reports a body that is not the JSON object of its path.
var errBadBody = errors.New("the body is not the JSON object of this path")

func (h *Handler) writeJSON(ctx context.Context, w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)

	if err := json.NewEncoder(w).Encode(body); err != nil {
		h.logger.WarnContext(ctx, "write response failed", slog.String("error", err.Error()))
	}
}

// errWrongRecoverySessionKind reports an ended session that is not a launcher
// session for a recovery file.
var errWrongRecoverySessionKind = errors.New("the session of a recovery file has the wrong kind")
