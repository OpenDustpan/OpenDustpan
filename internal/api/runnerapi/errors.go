package runnerapi

import (
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"opendustpan.org/opendustpan/internal/api/faultlog"
	"opendustpan.org/opendustpan/internal/errcode"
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
	h.logRefused(ctx, err, status, body.Code, body.Message)

	wait := gitWait(err)

	switch {
	case errors.Is(err, errRequestRate):
		w.Header().Set("Retry-After", "1")
	case wait > 0:
		w.Header().Set("Retry-After", strconv.FormatInt(wholeSeconds(wait), 10))
	case status == http.StatusServiceUnavailable || status == http.StatusTooManyRequests:
		w.Header().Set("Retry-After", strconv.Itoa(retryAfterSeconds))
	default:
	}

	h.writeJSON(ctx, w, status, body)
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
		h.logger.WarnContext(ctx, "write fenced", slog.String("error", err.Error()))
	}
}

// logRefused logs a refusal whose answer does not hold its error text. A fence
// has its own line, and an unknown error holds no text for the log: its answer
// is "internal error" and logFailure records the status. A refusal that any
// anonymous caller can cause logs at Debug without the text of its error, so
// that a flood of forged requests does not fill the log and no wrapped secret
// reaches it. Other refusals log the text at Warn.
func (h *Handler) logRefused(ctx context.Context, err error, status int, code, sent string) {
	if sent == err.Error() || sent == internalMessage || errors.Is(err, namespace.ErrFenced) {
		return
	}

	if refusedLevel(err) == slog.LevelDebug {
		// Defense in depth: a caller without credentials causes this line, and the
		// wrap of its error can hold a session or proof detail. The line names the
		// status and the code only, and this check stays so that a new caller
		// cannot add the text of err.
		h.logger.DebugContext(ctx, "runner request refused",
			slog.Int("status", status), slog.String("code", code))

		return
	}

	h.logger.WarnContext(ctx, "runner request refused",
		slog.Int("status", status), slog.String("code", code), slog.String("error", err.Error()))
}

// refusedLevel returns the log level of a refusal. Debug is for the errors
// that a caller without credentials can cause: no sign-in, a proof that does
// not verify, an unknown runner. All other refusals are Warn.
func refusedLevel(err error) slog.Level {
	if errors.Is(err, identity.ErrUnauthenticated) || errors.Is(err, runner.ErrBadProof) ||
		errors.Is(err, runner.ErrNotFound) {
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

	// A plan that read an old state version failed its phase. The runner does
	// not try the plan again.
	if errors.Is(err, job.ErrPlanStale) {
		return mk(http.StatusConflict, protocol.ErrorPlanStale, job.ErrPlanStale)
	}

	// The starter of the job lost its grant or is disabled: the fixed text
	// only, so the answer names no principal and no grant.
	if errors.Is(err, errGrantLost) {
		return http.StatusForbidden, protocol.Error{
			Code: protocol.ErrorGrantLost, Message: grantLostMessage, Supported: "",
		}
	}

	switch {
	case errors.Is(err, runner.ErrBadProof), errors.Is(err, runner.ErrReplay):
		return mk(http.StatusUnauthorized, protocol.ErrorBadProof, runner.ErrBadProof, runner.ErrReplay)
	case errors.Is(err, runner.ErrKeyExpired):
		return mk(http.StatusUnauthorized, protocol.ErrorKeyExpired, runner.ErrKeyExpired)
	case errors.Is(err, runner.ErrRetired):
		return mk(http.StatusForbidden, protocol.ErrorRetired, runner.ErrRetired)
	case errors.Is(err, runner.ErrTokenUsed):
		return mk(http.StatusUnauthorized, protocol.ErrorTokenUsed, runner.ErrTokenUsed)
	case errors.Is(err, runner.ErrTokenExpired):
		return mk(http.StatusUnauthorized, protocol.ErrorTokenExpired, runner.ErrTokenExpired)
	case errors.Is(err, runner.ErrVersionUnsupported):
		return mk(http.StatusUpgradeRequired, protocol.ErrorVersionUnsupported, runner.ErrVersionUnsupported)
	case errors.Is(err, runner.ErrVersionAhead):
		return mk(http.StatusUpgradeRequired, protocol.ErrorVersionAhead, runner.ErrVersionAhead)
	default:
		return classifyProxy(err, mk)
	}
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
			[]error{errClaimJobMismatch, identity.ErrDenied},
		},
		{http.StatusConflict, protocol.ErrorClaimClosureUnproven, []error{workspace.ErrClaimReplace}},
		{http.StatusConflict, protocol.ErrorClaimEnded, []error{workspace.ErrClaimEnded}},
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
			http.StatusConflict, protocol.ErrorClaimLost, runner.ErrClaimLost, durable.ErrClaimLost, job.ErrClaimLost,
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

// decodeBody decodes the JSON object in body into v, strictly. It refuses an
// unknown member, a member name that differs from its json tag only in
// letter case, a member that occurs two times (also when one name uses an
// escape), invalid UTF-8 and data after the object. So a second member can
// never change a value that the first member set, and a misspelled setting
// never passes quietly. The error wraps errBadBody; the answer to the client
// holds only the text of errBadBody, never the text of the body.
func decodeBody(body []byte, v any) error {
	if err := jsonv2.Unmarshal(body, v, jsonv2.RejectUnknownMembers(true)); err != nil {
		return fmt.Errorf("%w: %w", errBadBody, err)
	}

	return nil
}
