package tfe

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strconv"

	"opendustpan.org/opendustpan/internal/api/faultlog"
	"opendustpan.org/opendustpan/internal/api/holdername"
	"opendustpan.org/opendustpan/internal/api/problem"
	"opendustpan.org/opendustpan/internal/api/refusal"
	"opendustpan.org/opendustpan/internal/api/tofuunit"
	"opendustpan.org/opendustpan/internal/bodygate"
	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/internal/outputsharesvc"
	"opendustpan.org/opendustpan/internal/sessionauth"
	"opendustpan.org/opendustpan/internal/store/schema"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/collection"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/maintenance"
	"opendustpan.org/opendustpan/pkg/manuallock"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/outputshare"
	"opendustpan.org/opendustpan/pkg/session"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// titleForbidden is the JSON:API title of a 403 answer.
const titleForbidden = "forbidden"

// titleConflict is the JSON:API title of a 409 answer.
const titleConflict = "conflict"

// titleServiceUnavailable is the JSON:API title of a 503 answer.
const titleServiceUnavailable = "service unavailable"

// titleUnauthorized is the JSON:API title of a 401 answer.
const titleUnauthorized = "unauthorized"

// titleBadRequest is the JSON:API title of a 400 answer.
const titleBadRequest = "bad request"

// titleTooLarge is the JSON:API title of a 413 answer.
const titleTooLarge = "too large"

// titleUnprocessable is the JSON:API title of a 422 answer.
const titleUnprocessable = "unprocessable"

// titleInternal is the JSON:API title and detail of a 500 answer.
const titleInternal = "internal error"

// jsonAPIMediaType is the media type of every response, including errors.
const jsonAPIMediaType = "application/vnd.api+json"

// notFoundTitle is the title of every 404 error document.
const notFoundTitle = "not found"

// errInvalidBody reports a request body that is not valid. classify maps it
// to 422.
var errInvalidBody = errors.New("invalid request body")

// errInvalidQuery reports a query parameter that is not valid. classify maps
// it to 422, as errInvalidBody.
var errInvalidQuery = errors.New("invalid query parameter")

// errMissingFilter reports a state version list without its organization or
// workspace filter. classify maps it to 400.
var errMissingFilter = errors.New("state version list needs filter[organization][name] and filter[workspace][name]")

// jsonAPIError is one entry of a JSON:API error document.
type jsonAPIError struct {
	Status string `json:"status"`
	// Code is the code of the catalog of the error.
	Code   string `json:"code"`
	Title  string `json:"title"`
	Detail string `json:"detail"`
	// Meta holds the arguments of the code, the visible lock ID and the path that starts a new
	// sign-in for the refusal of an old sign-in. It is omitted when it holds
	// none of these.
	Meta *jsonAPIErrorMeta `json:"meta,omitempty"`
}

// jsonAPIErrorMeta is the meta member of an error.
type jsonAPIErrorMeta struct {
	LockID string `json:"lockID,omitempty"`
	// Args are the arguments of the code: the values that the detail names.
	Args map[string]any `json:"args,omitempty"`
	// Reauthenticate is the path that starts a new sign-in.
	Reauthenticate string `json:"reauthenticate,omitempty"`
}

// jsonAPIDocument is the error shape the TFE client reads: an errors array
// of status, title and detail.
type jsonAPIDocument struct {
	Errors []jsonAPIError `json:"errors"`
}

// errorClass is a classified error: the status, title and detail safe to
// show callers, the code of the catalog, and the values of the arguments of
// the code.
type errorClass struct {
	status int
	title  string
	detail string
	code   string
	args   []errcode.Value
}

// belowMinimumText returns the detail of the answer to a write that this
// binary is too old to make, and the versions as the arguments of the code.
// The detail names both versions.
func belowMinimumText(err error) (string, []errcode.Value) {
	below, ok := errors.AsType[*schema.MinimumError](err)
	if !ok {
		return schema.ErrBinaryBelowMinimum.Error(), nil
	}

	return below.WriteText(), []errcode.Value{
		errcode.Identifier("binaryVersion", below.BinaryVersion),
		errcode.Identifier("minimumVersion", below.SchemaMinimum),
	}
}

// unclassified returns what a classify function returns, with false, for an
// error that it does not map. It is no answer.
func unclassified() errorClass {
	var none errorClass

	return none
}

// writeError answers err as a JSON:API error document. A 500 never returns
// an internal error text: it logs the status and answers "internal error".
func (h *Handler) writeError(ctx context.Context, w http.ResponseWriter, err error) {
	if errors.Is(err, namespace.ErrFenced) {
		h.logger.WarnContext(ctx, "write fenced", slog.String("error", err.Error()))
	}

	if manual, ok := errors.AsType[*manuallock.LockedError](err); ok {
		h.writeManualLock(ctx, w, manual)

		return
	}

	class := classify(err)
	if text, ok := hiddenHolderText(ctx, err); ok {
		class.detail = text
	}

	if class.status == http.StatusInternalServerError {
		// The log names the status, a cause from the closed list and the
		// request ID, never the error text: the text may hold driver detail,
		// a token, or state.
		faultlog.LogInternal(ctx, h.logger, "request failed", faultlog.Cause(err), "")
		h.writeInternal(ctx, w)

		return
	}

	switch {
	case class.status == http.StatusServiceUnavailable && errors.Is(err, namespace.ErrUnavailable):
		problem.SetStoreRetryAfter(w)
	case class.status == http.StatusServiceUnavailable:
		bodygate.SetRetryAfterJitter(w)
	default:
	}

	h.writeClassError(ctx, w, class)
}

// The details of the refusals of a workspace delete. They are constants: the
// detail names no workspace, because OpenTofu looks for words in it.
const (
	deleteOverrideDetail = "The workspace was not deleted. Its state still lists resources, or the server cannot " +
		"read the state. If the state lists resources, run tofu destroy first. If not, ask an administrator " +
		"with the action unit:delete-forced to delete the workspace."
	stateChangedDetail = "The state changed during the delete. Run the command again."
)

// hiddenHolderText returns the text of a refusal by a lock for a caller that may not
// see its holder: the refusal with the job of the lock, or with another-principal.
// The text of the domain names the holder. It returns false for a caller that may see
// the holder, and for an error that names no holder.
func hiddenHolderText(ctx context.Context, err error) (string, bool) {
	lock, ok := workspace.RefusingLock(err)
	if !ok || lock.Holder == "" || holdername.Shown(ctx) {
		return "", false
	}

	text := "the lock of the workspace refuses the request"

	// ErrLockTokenMismatch wraps ErrLockedByOther, so it comes first.
	for _, sentinel := range []error{
		workspace.ErrLockTokenMismatch, workspace.ErrLockedByOther, workspace.ErrLocked, workspace.ErrLockMismatch,
	} {
		if errors.Is(err, sentinel) {
			text = sentinel.Error()

			break
		}
	}

	return text + ": held by " + lockHolderName(ctx, lock), true
}

// writeManualLock answers 409 for a request that a manual lock refuses, with
// the code lock.locked and its arguments. The text and the arguments name the
// holder only to a caller that may see it.
func (h *Handler) writeManualLock(ctx context.Context, w http.ResponseWriter, manual *manuallock.LockedError) {
	manual = holdername.Manual(ctx, manual)
	detail := refusal.LockedText(manual)

	answer, err := refusal.Locked(manual)
	if err != nil {
		faultlog.LogInternal(ctx, h.logger, "error code failed", faultlog.Cause(err), errcode.LockLocked)
		h.writeInternal(ctx, w)

		return
	}

	h.writeAnswer(ctx, w, errorClass{
		status: http.StatusConflict, title: titleConflict, detail: detail, code: errcode.LockLocked, args: nil,
	}, answer, "")
}

// writeInternal answers 500 without an internal error text.
func (h *Handler) writeInternal(ctx context.Context, w http.ResponseWriter) {
	h.writeAnswer(ctx, w, errorClass{
		status: http.StatusInternalServerError, title: titleInternal, detail: titleInternal,
		code: errcode.ServerInternal, args: nil,
	}, errcode.Internal(), "")
}

// writeClassError writes one JSON:API error document for a classified error,
// with the code of the catalog and its arguments.
func (h *Handler) writeClassError(ctx context.Context, w http.ResponseWriter, class errorClass) {
	h.writeCoded(ctx, w, class, "")
}

// writeCoded writes one JSON:API error document for class. A non-empty
// reauthenticate goes in meta.reauthenticate. A code or an argument that the
// catalog refuses is a bug in this adapter: the answer is then 500 with
// server.internal, and the log names the code.
func (h *Handler) writeCoded(ctx context.Context, w http.ResponseWriter, class errorClass, reauthenticate string) {
	var meta jsonAPIErrorMeta
	meta.Reauthenticate = reauthenticate
	h.writeCodedMeta(ctx, w, class, meta)
}

func (h *Handler) writeCodedMeta(
	ctx context.Context,
	w http.ResponseWriter,
	class errorClass,
	fields jsonAPIErrorMeta,
) {
	answer, err := errcode.New(class.code, class.args...)
	if err != nil {
		faultlog.LogInternal(ctx, h.logger, "error code failed", faultlog.Cause(err), class.code)
		h.writeInternal(ctx, w)

		return
	}

	h.writeAnswerMeta(ctx, w, class, answer, fields)
}

// writeAnswer writes one JSON:API error document with the status, the title
// and the detail of class, and the code and the arguments of answer. A
// non-empty reauthenticate goes in meta.reauthenticate.
func (h *Handler) writeAnswer(
	ctx context.Context, w http.ResponseWriter, class errorClass, answer errcode.Answer, reauthenticate string,
) {
	var fields jsonAPIErrorMeta
	fields.Reauthenticate = reauthenticate
	h.writeAnswerMeta(ctx, w, class, answer, fields)
}

func (h *Handler) writeAnswerMeta(
	ctx context.Context, w http.ResponseWriter, class errorClass, answer errcode.Answer, fields jsonAPIErrorMeta,
) {
	var meta *jsonAPIErrorMeta
	fields.Args = answer.Args()
	if fields.Args != nil || fields.Reauthenticate != "" || fields.LockID != "" {
		meta = &fields
	}

	h.writeJSONAPIDocument(ctx, w, class.status, jsonAPIError{
		Status: strconv.Itoa(class.status), Code: answer.Code(), Title: class.title, Detail: class.detail, Meta: meta,
	})
}

// writeJSONAPIDocument writes a JSON:API error document with the one error e.
func (h *Handler) writeJSONAPIDocument(ctx context.Context, w http.ResponseWriter, status int, e jsonAPIError) {
	w.Header().Set("Content-Type", jsonAPIMediaType)
	w.WriteHeader(status)

	if err := json.NewEncoder(w).Encode(jsonAPIDocument{Errors: []jsonAPIError{e}}); err != nil {
		h.logger.WarnContext(ctx, "write response failed", slog.String("error", err.Error()))
	}
}

// classifyTooLarge maps the errors of a limit: an oversized body, a budget
// that can never fit or a state that is too deep or too large for a masked
// read to 413, a full body budget to 503, and a source over its
// failure budget to 429. ok is false for any other error.
func classifyTooLarge(err error) (errorClass, bool) {
	switch {
	case errors.Is(err, workspace.ErrBusy):
		return errorClass{
			status: http.StatusServiceUnavailable,
			title:  titleServiceUnavailable,
			detail: "server is busy: try again after the Retry-After time",
			code:   errcode.StateVersionBusy,
			args:   nil,
		}, true
	case errors.Is(err, workspace.ErrTooLarge):
		return errorClass{
			status: http.StatusRequestEntityTooLarge, title: titleTooLarge, detail: err.Error(),
			code: errcode.StateVersionTooLarge, args: nil,
		}, true
	case errors.Is(err, workspace.ErrStateBound):
		return errorClass{
			status: http.StatusRequestEntityTooLarge, title: titleTooLarge, detail: err.Error(),
			code: errcode.StateVersionTooComplex, args: nil,
		}, true
	case errors.Is(err, workspace.ErrBudgetTooSmall):
		return errorClass{
			status: http.StatusRequestEntityTooLarge, title: titleTooLarge, detail: err.Error(),
			code: errcode.StateVersionBudgetTooSmall, args: nil,
		}, true
	case errors.Is(err, outputsharesvc.ErrJobReadLimited):
		return errorClass{
			status: http.StatusTooManyRequests,
			title:  "too many requests",
			detail: outputsharesvc.ErrJobReadLimited.Error(),
			code:   errcode.OutputSharingRateLimited,
			args:   nil,
		}, true
	case errors.Is(err, identity.ErrRateLimited):
		// A source over its failure budget.
		return errorClass{
			status: http.StatusTooManyRequests,
			title:  "too many requests",
			detail: "too many failed sign-ins from this address: try again later",
			code:   errcode.AuthRateLimited,
			args:   nil,
		}, true
	}

	return unclassified(), false
}

// classifyNamespace maps the namespace errors of a write: a fenced write to
// 409, a namespace whose primary installation is another installation to 421, and a database that does
// not answer to 503. ok is false for any other error.
func classifyNamespace(err error) (errorClass, bool) {
	switch {
	case errors.Is(err, outputshare.ErrUnknownProducer):
		// The body is the body of a workspace that does not exist. The error
		// text names the check and the producer, so it never reaches the
		// caller.
		return errorClass{
			status: http.StatusNotFound, title: notFoundTitle, detail: notFoundTitle,
			code: errcode.WorkspaceNotFound, args: nil,
		}, true
	case errors.Is(err, namespace.ErrFenced):
		// The copy of the sentinel only: a wrap adds the name of the
		// operation, which the log holds.
		return errorClass{
			status: http.StatusConflict, title: titleConflict, detail: namespace.ErrFenced.Error(),
			code: errcode.NamespaceFenced, args: nil,
		}, true
	case errors.Is(err, namespace.ErrNotHome):
		return errorClass{
			status: http.StatusMisdirectedRequest,
			title:  "misdirected request",
			detail: err.Error(),
			code:   errcode.NamespaceNotHome,
			args:   nil,
		}, true
	case errors.Is(err, maintenance.ErrInMaintenance):
		return errorClass{
			status: http.StatusServiceUnavailable,
			title:  titleServiceUnavailable,
			detail: maintenance.ErrInMaintenance.Error() + ": try again after the Retry-After time",
			code:   errcode.MaintenanceInMaintenance,
			args:   nil,
		}, true
	case errors.Is(err, schema.ErrBinaryBelowMinimum):
		detail, args := belowMinimumText(err)

		return errorClass{
			status: http.StatusServiceUnavailable,
			title:  titleServiceUnavailable,
			detail: detail,
			code:   errcode.SchemaBinaryBelowMinimum,
			args:   args,
		}, true
	case errors.Is(err, session.ErrRequestUnrecorded):
		return errorClass{
			status: http.StatusServiceUnavailable,
			title:  titleServiceUnavailable,
			detail: problem.RequestUnrecordedMessage,
			code:   errcode.BreakGlassRequestUnrecorded,
			args:   nil,
		}, true
	case errors.Is(err, namespace.ErrUnavailable):
		return errorClass{
			status: http.StatusServiceUnavailable,
			title:  titleServiceUnavailable,
			detail: "database unavailable: try again after the Retry-After time",
			code:   errcode.NamespaceUnavailable,
			args:   nil,
		}, true
	}

	return unclassified(), false
}

// classifyConflict maps the errors of a request that conflicts with the state
// of the workspace to 409: a lock, a pending state version, a client-encrypted
// state, a concurrent change. ok is false for any other error. The order of
// the cases decides the code of an error that matches more than one case.
func classifyConflict(err error) (errorClass, bool) {
	switch {
	case errors.Is(err, changehold.ErrHeld):
		// An upload capability proves no right to read the job or the workspace.
		return errorClass{
			status: http.StatusConflict, title: titleConflict, detail: "A change hold stopped this write.",
			code: errcode.WorkspaceLocked, args: nil,
		}, true
	case errors.Is(err, outputshare.ErrClientEncrypted):
		// The detail names the reason and no object: the error of the
		// checker holds the check and the unit for the audit log.
		return errorClass{
			status: http.StatusConflict, title: titleConflict, detail: clientEncryptedDetail,
			code: errcode.WorkspaceClientEncrypted, args: nil,
		}, true
	case errors.Is(err, workspace.ErrNotLocked):
		return errorClass{
			status: http.StatusConflict, title: titleConflict, detail: err.Error(),
			code: errcode.WorkspaceNotLocked, args: nil,
		}, true
	case errors.Is(err, workspace.ErrLockMismatch):
		return errorClass{
			status: http.StatusConflict, title: titleConflict, detail: err.Error(),
			code: errcode.WorkspaceLockMismatch, args: nil,
		}, true
	case errors.Is(err, workspace.ErrClientEncrypted):
		return errorClass{
			status: http.StatusConflict, title: titleConflict, detail: err.Error(),
			code: errcode.WorkspaceClientEncrypted, args: nil,
		}, true
	case errors.Is(err, workspace.ErrAlreadyExists):
		return errorClass{
			status: http.StatusConflict, title: titleConflict, detail: err.Error(),
			code: errcode.WorkspaceAlreadyExists, args: nil,
		}, true
	case errors.Is(err, workspace.ErrLocked), errors.Is(err, workspace.ErrLockedByOther):
		return errorClass{
			status: http.StatusConflict, title: titleConflict, detail: err.Error(),
			code: errcode.WorkspaceLocked, args: nil,
		}, true
	case errors.Is(err, workspace.ErrPendingState):
		return errorClass{
			status: http.StatusConflict, title: titleConflict, detail: err.Error(),
			code: errcode.WorkspacePendingStateVersion, args: nil,
		}, true
	case errors.Is(err, workspace.ErrStateChanged):
		return errorClass{
			status: http.StatusConflict, title: titleConflict, detail: stateChangedDetail,
			code: errcode.WorkspaceStateChanged, args: nil,
		}, true
	case errors.Is(err, workspace.ErrConcurrentModification):
		return errorClass{
			status: http.StatusConflict, title: titleConflict, detail: err.Error(),
			code: errcode.WorkspaceChangedConcurrently, args: nil,
		}, true
	case errors.Is(err, workspace.ErrTooManyPending):
		return errorClass{
			status: http.StatusConflict, title: titleConflict, detail: err.Error(),
			code: errcode.WorkspaceTooManyPending, args: nil,
		}, true
	}

	return unclassified(), false
}

// classifyNotFound maps the errors of an object that does not exist to 404. A
// time before the first finalized state version names the time of the first
// one. ok is false for any other error.
func classifyNotFound(err error) (errorClass, bool) {
	if before, ok := errors.AsType[*workspace.NoStateAtError](err); ok && !before.First.IsZero() {
		return errorClass{
			status: http.StatusNotFound, title: notFoundTitle, detail: err.Error(),
			code: errcode.WorkspaceNoStateAt, args: []errcode.Value{errcode.Time("firstAt", before.First)},
		}, true
	}

	switch {
	case errors.Is(err, workspace.ErrNotFound):
		return errorClass{
			status: http.StatusNotFound, title: notFoundTitle, detail: err.Error(),
			code: errcode.WorkspaceNotFound, args: nil,
		}, true
	case errors.Is(err, namespace.ErrNotFound):
		return errorClass{
			status: http.StatusNotFound, title: notFoundTitle, detail: err.Error(),
			code: errcode.NamespaceNotFound, args: nil,
		}, true
	case errors.Is(err, workspace.ErrNoState), errors.Is(err, workspace.ErrNoStateAt):
		// A time before the first state version of a workspace that has no
		// finalized state version yet: the workspace has no state.
		return errorClass{
			status: http.StatusNotFound, title: notFoundTitle, detail: err.Error(),
			code: errcode.WorkspaceNoState, args: nil,
		}, true
	case errors.Is(err, workspace.ErrStateVersionNotFound):
		return errorClass{
			status: http.StatusNotFound, title: notFoundTitle, detail: err.Error(),
			code: errcode.StateVersionNotFound, args: nil,
		}, true
	case errors.Is(err, workspace.ErrResourceNotFound):
		return errorClass{
			status: http.StatusNotFound, title: notFoundTitle, detail: err.Error(),
			code: errcode.StateVersionResourceNotFound, args: nil,
		}, true
	}

	return unclassified(), false
}

// classifyAccess maps a missing credential to 401 and a refusal to 403. ok is
// false for any other error.
func classifyAccess(err error) (errorClass, bool) {
	if ended, ok := errors.AsType[*sessionauth.EndedError](err); ok && ended != nil {
		return errorClass{
			status: http.StatusUnauthorized, title: titleUnauthorized, detail: "the session ended: sign in again",
			code: errcode.SessionEnded, args: nil,
		}, true
	}

	switch {
	case errors.Is(err, identity.ErrUnauthenticated):
		return errorClass{
			status: http.StatusUnauthorized, title: titleUnauthorized, detail: "unauthenticated",
			code: errcode.Unauthenticated(err), args: nil,
		}, true
	case errors.Is(err, workspace.ErrDeleteOverride):
		return errorClass{
			status: http.StatusForbidden, title: titleForbidden, detail: deleteOverrideDetail,
			code: errcode.WorkspaceDeleteOverride, args: nil,
		}, true
	case errors.Is(err, workspace.ErrOverrideRefused):
		// The detail names the switch and the action that allow the override.
		return errorClass{
			status: http.StatusForbidden, title: titleForbidden, detail: err.Error(),
			code: errcode.WorkspaceOverrideRefused, args: nil,
		}, true
	case errors.Is(err, sessionauth.ErrCSRF), errors.Is(err, sessionauth.ErrOtherSite):
		// The detail names the CSRF header that a console session request
		// lacks, or the other site.
		return errorClass{
			status: http.StatusForbidden, title: titleForbidden, detail: err.Error(),
			code: errcode.Forbidden(err), args: nil,
		}, true
	case identity.JobTokenRefusalText(err) != "":
		return errorClass{
			status: http.StatusForbidden, title: titleForbidden,
			detail: titleForbidden + ": " + identity.JobTokenRefusalText(err),
			code:   errcode.Forbidden(err), args: nil,
		}, true
	case errors.Is(err, identity.ErrDenied):
		return errorClass{
			status: http.StatusForbidden, title: titleForbidden, detail: errcode.ForbiddenText(err, titleForbidden),
			code: errcode.Forbidden(err), args: nil,
		}, true
	case errors.Is(err, workspace.ErrUploadDenied):
		return errorClass{
			status: http.StatusForbidden, title: titleForbidden, detail: titleForbidden,
			code: errcode.StateVersionUploadDenied, args: nil,
		}, true
	}

	return unclassified(), false
}

// classifyInvalid maps a request that is not valid to 400 or 422: a missing
// filter, a time in the path, a body, a query, a reason, a reveal path or a
// reference that is not valid. ok is false for any other error.
func classifyInvalid(err error) (errorClass, bool) {
	if timeErr, ok := errors.AsType[*stateAtTimeError](err); ok && timeErr != nil {
		return errorClass{
			status: http.StatusUnprocessableEntity, title: titleUnprocessable, detail: err.Error(),
			code: errcode.RequestInvalidPath, args: nil,
		}, true
	}

	switch {
	case errors.Is(err, errMissingFilter):
		return errorClass{
			status: http.StatusBadRequest, title: titleBadRequest, detail: err.Error(),
			code: errcode.RequestInvalidQuery, args: nil,
		}, true
	case errors.Is(err, errInvalidBody):
		return errorClass{
			status: http.StatusUnprocessableEntity, title: titleUnprocessable, detail: err.Error(),
			code: errcode.RequestBodyInvalid, args: nil,
		}, true
	case errors.Is(err, errInvalidQuery):
		return errorClass{
			status: http.StatusUnprocessableEntity, title: titleUnprocessable, detail: err.Error(),
			code: errcode.RequestInvalidQuery, args: nil,
		}, true
	case errors.Is(err, audit.ErrInvalidReason):
		return errorClass{
			status: http.StatusUnprocessableEntity, title: titleUnprocessable, detail: err.Error(),
			code: errcode.AuditReasonInvalid, args: nil,
		}, true
	case errors.Is(err, errRevealPathTooLong):
		return errorClass{
			status: http.StatusUnprocessableEntity, title: titleUnprocessable, detail: err.Error(),
			code: errcode.StateVersionRevealPathTooLong,
			args: []errcode.Value{errcode.Quantity("maxBytes", maxRevealPathLen)},
		}, true
	case errors.Is(err, identity.ErrInvalidObject):
		return errorClass{
			status: http.StatusUnprocessableEntity, title: titleUnprocessable, detail: err.Error(),
			code: errcode.RequestInvalidObject, args: nil,
		}, true
	}

	return unclassified(), false
}

// classifyInvalidState maps a name or a state that is not valid, and a state
// that does not follow the current state, to 422. ok is false for any other
// error.
func classifyInvalidState(err error) (errorClass, bool) {
	switch {
	case errors.Is(err, workspace.ErrInvalidName):
		return errorClass{
			status: http.StatusUnprocessableEntity, title: titleUnprocessable, detail: err.Error(),
			code: errcode.WorkspaceInvalidName, args: nil,
		}, true
	case errors.Is(err, namespace.ErrInvalidName):
		return errorClass{
			status: http.StatusUnprocessableEntity, title: titleUnprocessable, detail: err.Error(),
			code: errcode.NamespaceInvalidName, args: nil,
		}, true
	case errors.Is(err, workspace.ErrInvalidState):
		return errorClass{
			status: http.StatusUnprocessableEntity, title: titleUnprocessable, detail: err.Error(),
			code: errcode.StateVersionInvalid, args: nil,
		}, true
	case errors.Is(err, workspace.ErrStaleSerial):
		return errorClass{
			status: http.StatusUnprocessableEntity, title: titleUnprocessable, detail: err.Error(),
			code: errcode.StateVersionStaleSerial, args: nil,
		}, true
	case errors.Is(err, workspace.ErrLineageMismatch):
		return errorClass{
			status: http.StatusUnprocessableEntity, title: titleUnprocessable, detail: err.Error(),
			code: errcode.StateVersionLineageMismatch, args: nil,
		}, true
	case errors.Is(err, workspace.ErrChecksumMismatch):
		return errorClass{
			status: http.StatusUnprocessableEntity, title: titleUnprocessable, detail: err.Error(),
			code: errcode.StateVersionChecksumMismatch, args: nil,
		}, true
	}

	return unclassified(), false
}

// classifyPlacement maps the errors of the placement of a unit: a new
// workspace that no rule places, a server with no placement rules, a rule that
// names a collection that does not exist, and a unit that is in no collection.
// ok is false for any other error.
func classifyPlacement(err error) (errorClass, bool) {
	switch {
	case errors.Is(err, collection.ErrNoPlacement):
		return errorClass{
			status: http.StatusUnprocessableEntity, title: titleUnprocessable, detail: err.Error(),
			code: errcode.PlacementNoMatch, args: nil,
		}, true
	case errors.Is(err, tofuunit.ErrPlacementOff):
		return errorClass{
			status: http.StatusNotImplemented, title: "not implemented", detail: err.Error(),
			code: errcode.PlacementUnavailable, args: nil,
		}, true
	case errors.Is(err, collection.ErrNotFound):
		return errorClass{
			status: http.StatusConflict, title: titleConflict, detail: err.Error(),
			code: errcode.CollectionNotFound, args: nil,
		}, true
	case errors.Is(err, collection.ErrNoCollection):
		return errorClass{
			status: http.StatusConflict, title: titleConflict, detail: err.Error(),
			code: errcode.UnitNoCollection, args: nil,
		}, true
	}

	return unclassified(), false
}

// classify maps domain errors to a status, title, detail and code safe to
// show callers. Unknown errors map to 500 with a generic detail and the code
// server.internal.
func classify(err error) errorClass {
	// A lost merge can also match a concurrent write or a stale serial.
	if class, ok := classifyMerge(err); ok {
		return class
	}
	if class, ok := classifyTooLarge(err); ok {
		return class
	}

	if class, ok := classifyPlacement(err); ok {
		return class
	}

	if class, ok := classifyNamespace(err); ok {
		return class
	}

	if class, ok := classifyConflict(err); ok {
		return class
	}

	if class, ok := classifyNotFound(err); ok {
		return class
	}

	if class, ok := classifyAccess(err); ok {
		return class
	}

	if class, ok := classifyInvalid(err); ok {
		return class
	}

	if class, ok := classifyInvalidState(err); ok {
		return class
	}

	return errorClass{
		status: http.StatusInternalServerError, title: titleInternal, detail: titleInternal,
		code: errcode.ServerInternal, args: nil,
	}
}

// writeJSON writes body as JSON with the JSON:API media type. Both success
// bodies and errors use application/vnd.api+json.
func (h *Handler) writeJSON(ctx context.Context, w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", jsonAPIMediaType)
	w.WriteHeader(status)

	if err := json.NewEncoder(w).Encode(body); err != nil {
		h.logger.WarnContext(ctx, "write response failed", slog.String("error", err.Error()))
	}
}

// unsavedStateText is the advice for a state that the server refused. The apply that
// sent it changed resources that no stored state holds, and a second apply would make
// them again.
const unsavedStateText = "If an apply ran, do not apply again: keep errored.tfstate and compare it with " +
	"the output of tofu state pull. Then run tofu force-unlock <namespace>/<workspace>, and run tofu import " +
	"for each missing resource. If no apply ran, run tofu plan."

func classifyMerge(err error) (errorClass, bool) {
	switch {
	case errors.Is(err, workspace.ErrClaimEnded):
		return errorClass{
			status: http.StatusConflict,
			title:  titleConflict,
			detail: "The claim already ended. " + unsavedStateText,
			code:   errcode.ClaimEnded,
			args:   nil,
		}, true
	case errors.Is(err, workspace.ErrBaseSuperseded):
		return errorClass{
			status: http.StatusConflict,
			title:  titleConflict,
			detail: "The base state version is superseded. " + unsavedStateText,
			code:   errcode.StateVersionBaseSuperseded,
			args:   nil,
		}, true
	case errors.Is(err, workspace.ErrInstanceConflict):
		return errorClass{
			status: http.StatusConflict,
			title:  titleConflict,
			detail: "Another run changed an instance after the base. " + unsavedStateText,
			code:   errcode.StateVersionInstanceConflict,
			args:   nil,
		}, true
	case errors.Is(err, workspace.ErrWholeUnitLocked):
		return errorClass{
			status: http.StatusLocked,
			title:  "locked",
			detail: wholeUnitLockedText(err),
			code:   errcode.StateVersionWholeUnitLocked,
			args:   nil,
		}, true
	}
	return unclassified(), false
}

// wholeUnitLockedText returns the detail of the answer to a write that the
// whole-unit lock refuses. It names the claim that takes turns, its job and
// its case, when a strict claim holds the workspace.
func wholeUnitLockedText(err error) string {
	const wait = "Wait for the other apply to finish."

	held, ok := errors.AsType[*workspace.WholeUnitHeldError](err)
	if !ok || held.Case == workspace.StrictNone {
		return "The workspace needs the whole-unit lock. " + wait
	}

	return "The claim " + held.Claim + " of job " + held.Job + " holds the workspace, case " +
		string(held.Case) + ". " + wait
}

func (h *Handler) writeChangeHold(
	ctx context.Context,
	w http.ResponseWriter,
	p identity.Principal,
	unit identity.Object,
	err error,
) bool {
	detail, held := h.rules().HoldRefusal(ctx, p, unit, err)
	if held {
		h.writeClassError(ctx, w, errorClass{
			status: http.StatusConflict, title: titleConflict, detail: detail,
			code: errcode.WorkspaceLocked, args: nil,
		})
	}
	return held
}
