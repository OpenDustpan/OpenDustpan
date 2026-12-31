package server

// Maintenance routes of the installation API: read the
// installation state, enter maintenance mode, and leave it.
//
// GET /api/dustpan/v1/maintenance answers the state (normal or maintenance).
// POST /api/dustpan/v1/maintenance/enter moves to maintenance mode: while an
// update, a run or a job that changes resources is active it answers 409 naming
// each one, unless the body sets force. Force cancels the updates and the runs
// first and names them in the answer. It stops no job, and names each job that
// can lose its result.
// POST /api/dustpan/v1/maintenance/leave moves back to normal operation.
//
// All three need the action server:maintenance on the installation (@server).
// The restore of a later issue enters and leaves through the same service,
// so operators and the restore share one mechanism.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"opendustpan.org/opendustpan/internal/api/problem"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/internal/textbody"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/maintenance"
)

// Paths of the maintenance routes of the installation API.
const (
	maintenancePath      = "/api/dustpan/v1/maintenance"
	maintenanceEnterPath = "/api/dustpan/v1/maintenance/enter"
	maintenanceLeavePath = "/api/dustpan/v1/maintenance/leave"
)

// errInvalidBody reports a request body that is not valid JSON. classify maps
// it to the 400 response the installation API answers.
var errInvalidBody = errors.New("invalid JSON body")

// maxEnterBodyBytes bounds the enter-maintenance body, which holds only the
// force flag.
const maxEnterBodyBytes = 4 << 10

// Maintenance enters, leaves and reads maintenance mode. The server wires
// the domain service; tests stub the three calls.
type Maintenance interface {
	// Get returns the installation state.
	Get(ctx context.Context) (maintenance.State, error)
	// Enter moves the installation to maintenance mode. While an update, a run
	// or a job that changes resources is active it reports
	// maintenance.ErrActiveWork naming each one. Force cancels the updates and
	// the runs first, and leaves the jobs, which the result names. Work that starts during a forced
	// enter makes it report the same error; a retry cancels that work.
	Enter(ctx context.Context, force bool) (maintenance.EnterResult, error)
	// Leave moves the installation back to normal operation.
	Leave(ctx context.Context) error
}

// maintenanceStateResponse answers the installation state.
type maintenanceStateResponse struct {
	State string `json:"state"`
	// UncheckedRestore is the restore that keeps maintenance mode, because its
	// live data did not pass its checks. It is absent for any other reason.
	UncheckedRestore *uncheckedRestoreJSON `json:"uncheckedRestore,omitempty"`
}

// uncheckedRestoreJSON names a restore whose live data did not pass its
// checks. FailureCode is an error code of the catalog, and Message a fixed text of the
// server. The error text of the restore is only in the restore answer.
type uncheckedRestoreJSON struct {
	ID          string `json:"id"`
	FailureCode string `json:"failureCode"`
	Message     string `json:"message"`
}

// enterMaintenanceRequest asks to enter maintenance mode. Force cancels the
// active updates and runs first and names them in the answer. It stops no job:
// the answer names each job that changes resources and still runs.
type enterMaintenanceRequest struct {
	Force bool `json:"force"`
}

// enterMaintenanceResponse answers an enter: the state, the unit references
// it canceled, empty when it canceled none, and the jobs that still change
// resources, empty when there is none.
// Each of these jobs can lose its result and its state.
type enterMaintenanceResponse struct {
	State    string   `json:"state"`
	Canceled []string `json:"canceled"`
	JobsLeft []string `json:"jobsLeft"`
}

// enterRefusedResponse answers an enter that gave up with work that kept
// starting: the error shape, and the unit references that the forced attempts
// canceled before it gave up.
type enterRefusedResponse struct {
	Code      int            `json:"code"`
	Message   string         `json:"message"`
	Canceled  []string       `json:"canceled"`
	ErrorCode string         `json:"errorCode,omitempty"`
	ErrorArgs map[string]any `json:"errorArgs,omitempty"`
}

// getMaintenance answers the installation state.
func (h *Handler) getMaintenance(
	w http.ResponseWriter, r *http.Request, _ identity.Principal, _ identity.Object,
) {
	ctx := r.Context()

	state, err := h.maintenance.Get(ctx)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	doc := maintenanceStateResponse{State: state.String(), UncheckedRestore: nil}

	if state == maintenance.StateMaintenance {
		restore, found, err := h.uncheckedRestore(ctx)
		if err != nil {
			h.writeError(ctx, w, err)

			return
		}

		if found {
			doc.UncheckedRestore = &uncheckedRestoreJSON{
				ID:          restore.String(),
				FailureCode: errcode.RestoreDataUnchecked,
				Message:     backup.UncheckedRestoreMessage,
			}
		}
	}

	h.writeJSON(ctx, w, http.StatusOK, doc)
}

// uncheckedRestore returns the newest restore whose live data did not pass its
// checks. A server with no backup target has no restore service and reports
// none.
func (h *Handler) uncheckedRestore(ctx context.Context) (backup.RestoreID, bool, error) {
	if h.restores == nil {
		return "", false, nil
	}

	restore, found, err := h.restores.Unchecked(ctx)
	if err != nil {
		return "", false, fmt.Errorf("unchecked restore: %w", err)
	}

	return restore, found, nil
}

// enterMaintenance moves the installation to maintenance mode. An empty body
// means no force. While an update, a run or a job that changes resources is
// active it answers 409 naming each one. With force it cancels the updates and
// the runs first, and names them and the jobs that still run in the answer.
// When work keeps starting and a forced enter gives up, the 409 also lists
// the work it canceled.
func (h *Handler) enterMaintenance(
	w http.ResponseWriter, r *http.Request, p identity.Principal, _ identity.Object,
) {
	ctx := r.Context()

	req, err := parseEnterRequest(w, r)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	res, err := h.maintenance.Enter(ctx, req.Force)
	if err != nil {
		h.writeEnterError(ctx, w, err)

		return
	}

	canceled := res.Canceled
	if canceled == nil {
		canceled = []string{}
	}

	left := res.Left
	if left == nil {
		left = []string{}
	}

	// An enter that found maintenance mode on changed nothing, so it has no entry.
	if req.Force && res.Entered {
		h.appendForcedEnter(r, p, left)
	}

	h.writeJSON(ctx, w, http.StatusOK, enterMaintenanceResponse{
		State:    maintenance.StateMaintenance.String(),
		Canceled: canceled,
		JobsLeft: left,
	})
}

// maxJobsInEntry bounds the jobs that the entry of a forced enter names. One
// more line of a longer list holds the count of the others.
const maxJobsInEntry = 100

// appendForcedEnter writes the entry of a forced enter: who asked, from where,
// and each job that can lose its result, as one change with one job on each
// line. A lost entry does not change the answer: the server logs the loss and
// counts it on the failure metric.
func (h *Handler) appendForcedEnter(r *http.Request, p identity.Principal, left []string) {
	entry := callerEntry(r, p, identity.ActionServerMaintenance)
	entry.At = h.now().UTC()
	entry.Namespace = audit.ServerScope
	entry.Kind = audit.KindChange
	entry.Outcome = audit.OutcomeSuccess
	entry.Object = audit.ServerScope.String()
	entry.Reason = "maintenance mode started with force"

	names := left
	if len(left) > maxJobsInEntry {
		names = append(slices.Clone(left[:maxJobsInEntry]), strconv.Itoa(len(left)-maxJobsInEntry)+" more jobs")
	}

	if len(names) > 0 {
		entry.Changes = append(entry.Changes, audit.Change{
			Key: "jobsLeft", Old: nil, New: strings.Join(names, "\n"), Layer: "", TakesEffect: "",
		})
	}

	// The installation is in maintenance mode, also when the caller is gone.
	if _, err := h.audit.AppendServer(context.WithoutCancel(r.Context()), entry); err != nil {
		h.failAudit(r.Context())
	}
}

// writeEnterError answers a failed enter. A forced enter that canceled work
// before it failed names that work in the answer, whether it gave up with
// work that kept starting or failed on another error, so the caller knows
// what stopped; any other error uses the common answer.
func (h *Handler) writeEnterError(ctx context.Context, w http.ResponseWriter, err error) {
	var canceled []string

	if blocked, ok := errors.AsType[*maintenance.ActiveWorkError](err); ok {
		canceled = blocked.Canceled
	} else if failed, ok := errors.AsType[*maintenance.CanceledError](err); ok {
		canceled = failed.Canceled
	}

	// A denial or a refusal of the credential answers first, as in writeError,
	// so the list of canceled work never reaches a caller that has no right.
	if _, denied := deniedFailure(err); denied || len(canceled) == 0 {
		h.writeError(ctx, w, err)

		return
	}

	f := classify(err)

	// Defense in depth: writeError sets the same header for the same errors;
	// this answer uses its own writer, so it sets the header here too.
	if errors.Is(err, maintenance.ErrInMaintenance) || errors.Is(err, maintenance.ErrBusy) {
		w.Header().Set("Retry-After", strconv.FormatInt(problem.RetryAfterSeconds(maintenanceRetryAfter), 10))
	}

	if f.code == "" {
		h.writeJSON(ctx, w, f.status, enterRefusedResponse{
			Code: f.status, Message: f.message, Canceled: canceled, ErrorCode: "", ErrorArgs: nil,
		})

		return
	}

	status, message, answer := h.answer(ctx, f)

	h.writeJSON(ctx, w, status, enterRefused(status, message, canceled, answer))
}

// enterRefused returns the refusal of an enter that canceled work, with the
// code and the arguments of a.
func enterRefused(status int, message string, canceled []string, a errcode.Answer) enterRefusedResponse {
	return enterRefusedResponse{
		Code: status, Message: message, Canceled: canceled, ErrorCode: a.Code(), ErrorArgs: a.Args(),
	}
}

// parseEnterRequest decodes the enter body: the whole body must be one JSON
// value, or nothing for no force.
func parseEnterRequest(w http.ResponseWriter, r *http.Request) (enterMaintenanceRequest, error) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxEnterBodyBytes))
	if err != nil {
		return enterMaintenanceRequest{Force: false}, errInvalidBody
	}

	if len(body) == 0 {
		return enterMaintenanceRequest{Force: false}, nil
	}

	var req enterMaintenanceRequest
	if err := json.Unmarshal(body, &req); err != nil {
		return enterMaintenanceRequest{Force: false}, errInvalidBody
	}

	return req, nil
}

// leaveMaintenanceRequest asks to leave maintenance mode. UncheckedRestore is
// the restore whose live data did not pass its checks, or nil when the caller
// names none. Naming it is an explicit override that acknowledges the risk; it
// does not validate the data.
type leaveMaintenanceRequest struct {
	UncheckedRestore *string `json:"uncheckedRestore,omitempty"`
}

// parseLeaveRequest decodes the leave body and returns the restore that it
// names. An empty body and an empty object name none. An ID with another format
// than the one of a restore is refused, so it reaches no store and no log.
func parseLeaveRequest(w http.ResponseWriter, r *http.Request) (backup.RestoreID, error) {
	var req leaveMaintenanceRequest

	err := textbody.Decode(w, r, maxEnterBodyBytes, &req, textbody.Object(), textbody.AllowEmpty())
	if err != nil {
		return "", errInvalidBody
	}

	if req.UncheckedRestore == nil {
		return "", nil
	}

	id, err := backup.ParseRestoreID(*req.UncheckedRestore)
	if err != nil {
		return "", errInvalidBody
	}

	return id, nil
}

// leaveMaintenance moves the installation back to normal operation. When a
// restore keeps maintenance mode because its live data did not pass its
// checks, the body must name this restore. The leave then writes an audit entry
// that names the restore and its code. A refused leave writes a denied entry.
func (h *Handler) leaveMaintenance(
	w http.ResponseWriter, r *http.Request, p identity.Principal, _ identity.Object,
) {
	ctx := r.Context()

	restore, err := parseLeaveRequest(w, r)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	if err := h.leaveOf(ctx, restore, callerEntry(r, p, identity.ActionServerMaintenance)); err != nil {
		h.auditRefusedLeave(r, p, err)
		h.writeError(ctx, w, err)

		return
	}

	h.writeJSON(ctx, w, http.StatusOK, maintenanceStateResponse{
		State: maintenance.StateNormal.String(), UncheckedRestore: nil,
	})
}

// leaveOf leaves maintenance mode for the caller of entry, who explicitly
// acknowledges the risk of the unchecked data of restore, or who names no
// restore. The leave with a restore is an override, not validation. The store
// compares the restore in the transaction that ends the mode.
func (h *Handler) leaveOf(ctx context.Context, restore backup.RestoreID, entry audit.Entry) error {
	if restore == "" {
		if err := h.maintenance.Leave(ctx); err != nil {
			return fmt.Errorf("leave maintenance mode: %w", err)
		}

		return nil
	}

	if h.restores == nil {
		return errNoBackupTarget
	}

	if err := h.restores.LeaveUnchecked(ctx, restore, entry); err != nil {
		return fmt.Errorf("leave maintenance mode: %w", err)
	}

	return nil
}

// auditRefusedLeave writes the denied entry of a leave that names no restore
// or the wrong one. Each other error writes none, as before.
func (h *Handler) auditRefusedLeave(r *http.Request, p identity.Principal, err error) {
	object := "leave maintenance mode"

	var reason string

	switch unchecked, ok := errors.AsType[*maintenance.UncheckedRestoreError](err); {
	case ok:
		object += "; restore " + unchecked.Restore + ": " + errcode.RestoreDataUnchecked
		reason = errcode.MaintenanceRestoreUnchecked
	case errors.Is(err, maintenance.ErrNoUncheckedRestore):
		reason = errcode.MaintenanceNoUncheckedRestore
	default:
		return
	}

	h.appendServerChangeReason(r, p, serverChange{
		at: h.now().UTC(), action: identity.ActionServerMaintenance, object: object, outcome: audit.OutcomeDenied,
	}, reason)
}
