//nolint:exhaustruct_v5 // Optional fields keep their zero values.
package jobs

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"opendustpan.org/opendustpan/internal/api/apidesc"
	"opendustpan.org/opendustpan/internal/api/faultlog"
	"opendustpan.org/opendustpan/internal/api/idempotent"
	"opendustpan.org/opendustpan/internal/api/refusal"
	"opendustpan.org/opendustpan/internal/api/stategate"
	"opendustpan.org/opendustpan/internal/requestfacts"
	"opendustpan.org/opendustpan/internal/sessionauth"
	"opendustpan.org/opendustpan/internal/textbody"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/idempotency"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// UnstoredService reads and opens the recovery files of jobs.
type UnstoredService interface {
	Receipt(ctx context.Context, ns namespace.Name, id job.ID, attempt, invocation string) (job.UnstoredReceipt, error)
	Receipts(ctx context.Context, ns namespace.Name, id job.ID) ([]job.UnstoredReceipt, error)
	Open(ctx context.Context, ns namespace.Name, rec job.UnstoredReceipt) (io.ReadCloser, error)
}

// UnstoredInstaller installs a kept recovery file as the next state version.
type UnstoredInstaller interface {
	InstallUnstoredState(ctx context.Context, in workspace.UnstoredInstall) (workspace.StateVersion, error)
}

// LastDurableReader names the current state version of a workspace.
type LastDurableReader interface {
	Current(ctx context.Context, id workspace.ID) (workspace.StateVersion, error)
}

const (
	unstoredStatePath      = jobPath + "/attempts/{attempt}/invocations/{invocation}/unstored-state"
	unstoredStateStorePath = unstoredStatePath + "/store"
	maxUnstoredStoreBody   = 16 << 10
)

var errUnstoredPerson = fmt.Errorf("%w: the recovery file needs a person", identity.ErrDenied)

type unstoredStateResponse struct {
	Attempt            string                  `json:"attempt"`
	Invocation         string                  `json:"invocation"`
	Step               string                  `json:"step"`
	Result             string                  `json:"result"`
	Reason             string                  `json:"reason,omitempty"`
	Scope              string                  `json:"scope"`
	LastDurableVersion string                  `json:"lastDurableVersion,omitempty"`
	Size               *int64                  `json:"size,omitempty"`
	SHA256             string                  `json:"sha256,omitempty"`
	Limit              int64                   `json:"limit"`
	Late               bool                    `json:"late"`
	ReceivedAt         time.Time               `json:"receivedAt"`
	ExpiresAt          *time.Time              `json:"expiresAt,omitempty"`
	ExpiringSoon       bool                    `json:"expiringSoon,omitempty"`
	ReconciledAt       *time.Time              `json:"reconciledAt,omitempty"`
	Stored             *unstoredStoredResponse `json:"stored,omitempty"`
}

type unstoredStoredResponse struct {
	Version string    `json:"version"`
	By      string    `json:"by"`
	At      time.Time `json:"at"`
}

type unstoredStoreBody struct {
	SHA256  string `json:"sha256"`
	Version string `json:"version"`
}

func (h *Handler) unstoredRoutes() []Route {
	if h.unstored == nil {
		return nil
	}
	routes := []Route{{
		Method: http.MethodGet, Path: unstoredStatePath,
		Scope: ScopeAuthorized, Reads: []identity.Action{identity.ActionJobRead},
		Actions: []identity.Action{identity.ActionUnitRead, identity.ActionUnitReadSecrets},
		Filters: nil, Writes: nil,
		IdempotencyKey: false, ETag: false, ServesDamaged: false,
		Resolve: h.resolveJob, Serve: h.getUnstoredState,
	}}
	if h.installer != nil {
		routes = append(routes, Route{
			Method: http.MethodPost, Path: unstoredStateStorePath,
			Scope: ScopeAuthorized, Reads: []identity.Action{identity.ActionJobRead},
			Actions: []identity.Action{identity.ActionUnitWrite, identity.ActionUnitWriteForced},
			Filters: nil, Writes: nil,
			IdempotencyKey: true, ETag: false, ServesDamaged: false,
			Resolve: h.resolveJob, Serve: h.storeUnstoredState,
		})
	}

	return routes
}

// validUnstoredID reports whether id has the form of a server-derived attempt
// or invocation ID.
func validUnstoredID(id, prefix string) bool {
	rest, ok := strings.CutPrefix(id, prefix)
	if !ok || len(rest) != 32 {
		return false
	}

	for i := range len(rest) {
		c := rest[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}

	return true
}

//nolint:cyclop // The route checks the guard, the receipt and the file before the bytes leave.
func (h *Handler) getUnstoredState(w http.ResponseWriter, r *http.Request, p identity.Principal, t *target) {
	ctx := r.Context()
	w.Header().Set("Cache-Control", noStore)

	if h.refuseDamaged(ctx, w, t) {
		return
	}
	if !unstoredPerson(p) {
		h.recordUnstoredDenial(r, p, t, identity.ActionUnitReadSecrets, "unstored-state-person")
		h.writeError(ctx, w, errUnstoredPerson)

		return
	}

	attempt, invocation := r.PathValue("attempt"), r.PathValue("invocation")
	if !validUnstoredID(attempt, "att-") || !validUnstoredID(invocation, "inv-") {
		h.writeError(ctx, w, fmt.Errorf("%w: recovery file identity", errNotFound))

		return
	}
	if h.unstored == nil {
		h.writeError(ctx, w, fmt.Errorf("%w: this server keeps no recovery file", errNotFound))

		return
	}

	rec, err := h.unstored.Receipt(ctx, t.ns.Name, t.job.ID, attempt, invocation)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}
	if rec.Job != t.job.ID || rec.WorkspaceID != t.obj.UnitID() || rec.Result != job.UnstoredKept {
		h.writeError(ctx, w, job.ErrUnstoredNone)

		return
	}
	if err = h.recordUnstoredReveal(r, p, t, rec); err != nil {
		h.writeError(ctx, w, err)

		return
	}

	reader, err := h.unstored.Open(ctx, t.ns.Name, rec)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}
	defer func() {
		if closeErr := reader.Close(); closeErr != nil {
			h.logger.WarnContext(ctx, "close recovery file failed", slog.String("error", closeErr.Error()))
		}
	}()

	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if rec.Size != nil {
		w.Header().Set("Content-Length", strconv.FormatInt(*rec.Size, 10))
	}
	w.WriteHeader(http.StatusOK)
	if _, err = io.Copy(w, reader); err != nil {
		h.logger.WarnContext(ctx, "stream recovery file failed", slog.String("error", err.Error()))
	}
}

// unstoredAnswerState holds the response data of a recovery store and makes
// the answer after the store returns the version that it wrote or matched.
type unstoredAnswerState struct {
	out         jobResponse
	rec         job.UnstoredReceipt
	actor       string
	lastDurable bool
}

// build makes the answer to a recovery store from the state version that the
// installer wrote or matched.
func (a *unstoredAnswerState) build(result any) (idempotency.Answer, error) {
	version, ok := result.(workspace.StateVersion)
	if !ok {
		return idempotency.Answer{}, errUnstoredResult
	}

	if id := version.ID.String(); id != "" {
		a.markStored(id)
	}

	var buf bytes.Buffer
	if err := json.NewEncoder(&buf).Encode(a.out); err != nil {
		return idempotency.Answer{}, fmt.Errorf("encode recovery store answer: %w", err)
	}

	return idempotency.Answer{
		Status: http.StatusOK,
		Headers: map[string]string{
			"Content-Type": "application/json", "Cache-Control": noStore,
		},
		Body: buf.Bytes(),
	}, nil
}

// markStored records that the store wrote or matched version id.
func (a *unstoredAnswerState) markStored(id string) {
	for i := range a.out.UnstoredState {
		item := &a.out.UnstoredState[i]
		if a.lastDurable {
			item.LastDurableVersion = id
		}
		if item.Attempt != a.rec.Attempt || item.Invocation != a.rec.Invocation {
			continue
		}
		item.Stored = &unstoredStoredResponse{Version: id, By: a.actor, At: a.rec.StoredAt}
		if item.LastDurableVersion == "" {
			item.LastDurableVersion = id
		}
	}
}

func (h *Handler) storeUnstoredState(w http.ResponseWriter, r *http.Request, p identity.Principal, t *target) {
	ctx := r.Context()
	w.Header().Set("Cache-Control", noStore)

	if h.refuseDamaged(ctx, w, t) {
		return
	}
	if !unstoredPerson(p) {
		h.recordUnstoredDenial(r, p, t, identity.ActionUnitWrite, "unstored-state-person")
		h.writeError(ctx, w, errUnstoredPerson)

		return
	}
	if t.obj.Tool() != workspace.InventoryTool || t.obj.UnitID() == "" {
		h.writeError(ctx, w, workspace.ErrUnstoredNotHeld)

		return
	}

	state := &unstoredAnswerState{
		out: jobResponse{}, rec: job.UnstoredReceipt{}, actor: p.Subject, lastDurable: h.lastDurable != nil,
	}
	call := idempotent.Call{
		Principal: p.Subject, Build: state.build, SecretAnswer: nil, Required: false,
		Serve: func(w http.ResponseWriter, r *http.Request) {
			h.serveStoreUnstoredState(w, r, p, t, state)
		},
	}

	if !idempotent.Present(r) {
		call.Serve(w, r)

		return
	}
	if h.idem == nil {
		h.writeError(ctx, w, errNoKeyRecords)

		return
	}
	if err := h.idem.Handle(w, r, call); err != nil {
		h.writeError(ctx, w, err)
	}
}

//nolint:cyclop,funlen,gocognit // The route checks body, gate, receipt and file before one install.
func (h *Handler) serveStoreUnstoredState(
	w http.ResponseWriter, r *http.Request, p identity.Principal, t *target, state *unstoredAnswerState,
) {
	ctx := r.Context()

	attempt, invocation := r.PathValue("attempt"), r.PathValue("invocation")
	if !validUnstoredID(attempt, "att-") || !validUnstoredID(invocation, "inv-") {
		h.writeError(ctx, w, fmt.Errorf("%w: recovery file identity", errBody))

		return
	}

	var body unstoredStoreBody
	if err := textbody.Decode(w, r, maxUnstoredStoreBody, &body); err != nil {
		h.writeError(ctx, w, err)

		return
	}
	if !job.ValidUnstoredSHA256(body.SHA256) {
		h.writeError(ctx, w, fmt.Errorf("%w: sha256 is not a lowercase SHA-256", errUnstoredBody))

		return
	}
	if body.Version != "" && !validStateVersionID(body.Version) {
		h.writeError(ctx, w, fmt.Errorf("%w: version is not a state version ID or empty", errUnstoredBody))

		return
	}

	if h.stateAdmit == nil {
		h.writeError(ctx, w, fmt.Errorf("%w: the server has no state.write guard", errUnstoredGuard))

		return
	}

	out := h.stateAdmit.Admit(ctx, stategate.Write{
		Principal: p, Unit: t.obj, Operation: gate.OperationUnlockedWrite, Action: identity.ActionUnitWrite,
		Source: gate.SourceAPI, State: nil, StateErr: nil,
		BreakGlass: stategate.PassOf(apidesc.HeaderValues(r, stategate.BreakGlassHeader)),
	}, func(ctx context.Context, reason, cause string) {
		h.guard.RecordKeyed(ctx, r, p, refusal.Denial{
			Action: identity.ActionUnitWrite, Object: t.obj, Reason: reason, ReasonWithin: nil, Window: 0,
		}, refusal.KeyHint{Code: cause, ByClient: false})
	})
	if !out.Allowed {
		if out.Unavailable != nil {
			h.writeError(ctx, w, out.Unavailable)

			return
		}
		text := out.Detail
		if text == "" {
			text = "a state.write gate refused the recovery write"
		}
		h.writeError(ctx, w, fmt.Errorf("%w: %s", identity.ErrDenied, text))

		return
	}

	rec, err := h.unstored.Receipt(ctx, t.ns.Name, t.job.ID, attempt, invocation)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}
	if rec.Job != t.job.ID || rec.WorkspaceID != t.obj.UnitID() || rec.Result != job.UnstoredKept {
		h.writeError(ctx, w, workspace.ErrUnstoredNotHeld)

		return
	}
	if rec.SHA256 != body.SHA256 {
		h.writeError(ctx, w, workspace.ErrUnstoredNotNext)

		return
	}
	phase, ok := unstoredPhase(&t.job, rec)
	if !ok {
		h.writeError(ctx, w, workspace.ErrUnstoredNotHeld)

		return
	}

	reader, err := h.unstored.Open(ctx, t.ns.Name, rec)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}
	data, readErr := io.ReadAll(io.LimitReader(reader, job.MaxUnstoredStateBytes+1))
	closeErr := reader.Close()
	if readErr != nil || closeErr != nil {
		h.writeError(ctx, w, fmt.Errorf("read recovery file: %w", errors.Join(readErr, closeErr)))

		return
	}
	if len(data) > job.MaxUnstoredStateBytes {
		h.writeError(ctx, w, job.ErrUnstoredTooLarge)

		return
	}

	facts := requestfacts.Read(r, sessionauth.AuditChannel(r, channelHeader))
	entry := audit.Entry{
		At: time.Now().UTC(), Namespace: t.ns.Name, Subject: p.Subject, IDPSubject: "", TokenID: p.TokenID,
		Action: string(identity.ActionUnitWrite), Object: t.obj.String(), Version: "", ValuePath: "", ValueCount: nil,
		Changes: nil, SourceIP: facts.SourceIP(), UserAgent: facts.UserAgent(), Channel: facts.Channel(),
		Kind: audit.KindChange, Outcome: audit.OutcomeSuccess, RequestID: facts.RequestID(),
		ObjectID: t.obj.UnitID(), PrevHash: "", Hash: "", Sequence: 0, FenceVersion: 0,
		Reason: "unstored-state store", PrincipalKind: string(p.Kind), JobID: string(t.job.ID), Origin: nil,
	}

	answerOut, err := h.document(ctx, &t.job)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}
	h.fillDecisions(ctx, p, &t.job, &answerOut)
	state.out, state.rec = answerOut, rec

	version, err := h.installer.InstallUnstoredState(ctx, workspace.UnstoredInstall{
		Fence: t.ns.Fence(), Workspace: workspace.ID(t.obj.UnitID()),
		Expected: workspace.StateVersionID(body.Version), SHA256: body.SHA256, Body: data,
		Job: string(t.job.ID), Phase: phase, Attempt: attempt, Invocation: invocation, Actor: p.Subject,
		Audit: entry,
	})
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	answer, err := state.build(version)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}
	idempotent.Write(w, answer)
}

// unstoredPhase returns the phase of j that recorded the step of rec.
func unstoredPhase(j *job.Job, rec job.UnstoredReceipt) (int, bool) {
	for i := range j.Phases {
		p := &j.Phases[i]
		for k := range p.Steps {
			r := &p.Steps[k]
			if r.Name != rec.Step || r.Token < 1 || p.Operation == "" {
				continue
			}
			if p.Operation+"/"+strconv.FormatInt(r.Token, 10) == rec.ClaimID {
				return i, true
			}
		}
	}

	return 0, false
}

func validStateVersionID(id string) bool {
	if !strings.HasPrefix(id, "sv-") || len(id) > 100 || len(id) < 4 {
		return false
	}

	for _, r := range id {
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '-' {
			return false
		}
	}

	return true
}

//nolint:cyclop,gocognit // The document maps every stored receipt field.
func (h *Handler) fillUnstoredState(ctx context.Context, j *job.Job, out *jobResponse) error {
	if h.unstored == nil {
		return nil
	}
	recs, err := h.unstored.Receipts(ctx, j.Spec.Unit.Namespace(), j.ID)
	if err != nil {
		return fmt.Errorf("read recovery files of job %s: %w", j.ID, err)
	}
	if len(recs) == 0 {
		return nil
	}

	last := ""
	if h.lastDurable != nil && j.Spec.Unit.Tool() == workspace.InventoryTool {
		cur, curErr := h.lastDurable.Current(ctx, workspace.ID(j.Spec.Unit.UnitID()))
		if curErr == nil {
			last = cur.ID.String()
		} else if !errors.Is(curErr, workspace.ErrNoState) && !errors.Is(curErr, workspace.ErrNotFound) {
			return curErr
		}
	}

	now := h.clock().UTC()
	out.UnstoredState = make([]unstoredStateResponse, 0, len(recs))
	for i := range recs {
		rec := recs[i]
		item := unstoredStateResponse{
			Attempt: rec.Attempt, Invocation: rec.Invocation, Step: rec.Step, Result: rec.Result,
			Reason: rec.Reason, Scope: "whole-workspace", LastDurableVersion: last, Size: rec.Size,
			SHA256: rec.SHA256, Limit: job.MaxUnstoredStateBytes, Late: rec.Timing == job.UnstoredLate,
			ReceivedAt: rec.ReceivedAt, ExpiringSoon: false, ReconciledAt: nil, Stored: nil,
		}
		if !rec.ExpiresAt.IsZero() {
			t := rec.ExpiresAt
			item.ExpiresAt = &t
			if !rec.Reconciled.IsZero() && t.Sub(now) <= job.UnstoredExpiryWarning {
				item.ExpiringSoon = true
			}
		}
		if !rec.Reconciled.IsZero() {
			t := rec.Reconciled
			item.ReconciledAt = &t
		}
		if rec.StoredVersionID != "" {
			item.Stored = &unstoredStoredResponse{Version: rec.StoredVersionID, By: rec.StoredBy, At: rec.StoredAt}
		}
		if item.LastDurableVersion == "" && rec.StoredVersionID != "" {
			item.LastDurableVersion = rec.StoredVersionID
		}
		out.UnstoredState = append(out.UnstoredState, item)
	}

	return nil
}

// recordUnstoredReveal writes the reveal entry before the bytes leave.
func (h *Handler) recordUnstoredReveal(
	r *http.Request,
	p identity.Principal,
	t *target,
	rec job.UnstoredReceipt,
) error {
	ctx := r.Context()
	facts := requestfacts.Read(r, sessionauth.AuditChannel(r, channelHeader))
	size := "unknown"
	if rec.Size != nil {
		size = strconv.FormatInt(*rec.Size, 10)
	}

	_, err := h.audit.Append(ctx, t.ns.Fence(), audit.Entry{
		At: time.Now().UTC(), Namespace: t.ns.Name, Subject: p.Subject, IDPSubject: "", TokenID: p.TokenID,
		Action: string(identity.ActionUnitReadSecrets), Object: t.obj.String(), Version: rec.Invocation, ValuePath: "",
		ValueCount: nil, Changes: nil, SourceIP: facts.SourceIP(), UserAgent: facts.UserAgent(),
		Channel: facts.Channel(), Kind: audit.KindReveal, Outcome: audit.OutcomeSuccess,
		RequestID: facts.RequestID(), ObjectID: t.obj.UnitID(), PrevHash: "", Hash: "", Sequence: 0,
		FenceVersion: 0, Reason: "recovery file of job " + string(t.job.ID) + " attempt " + rec.Attempt +
			" invocation " + rec.Invocation + " sha256 " + rec.SHA256 + " size " + size,
		PrincipalKind: string(p.Kind), JobID: p.JobID, Origin: nil,
	})
	if err != nil {
		faultlog.LogFault(
			ctx,
			h.logger,
			"recovery file reveal audit append failed",
			faultlog.Cause(err),
			"reveal.audit",
		)

		if h.onAuditFailure != nil {
			h.onAuditFailure()
		}

		return errRevealAudit
	}

	return nil
}

// unstoredPerson reports whether p is a person with its own credential, not a
// job token or a machine principal. An unknown kind counts as a person, as the
// identity package documents for an authenticator that fills no kind.
func unstoredPerson(p identity.Principal) bool {
	return (p.Kind == "" || p.Kind == identity.KindPerson) && p.Subject != "" &&
		!p.ClaimsJob() && p.JobTokenID() == ""
}

func (h *Handler) recordUnstoredDenial(
	r *http.Request, p identity.Principal, t *target, action identity.Action, code string,
) {
	h.guard.RecordKeyed(r.Context(), r, p, refusal.Denial{
		Action: action, Object: t.obj, Reason: "the recovery file needs a person", ReasonWithin: nil, Window: 0,
	}, refusal.KeyHint{Code: code, ByClient: false})
}

var (
	errUnstoredBody   = errors.New("recovery file store request is not valid")
	errUnstoredGuard  = errors.New("recovery file store is unavailable")
	errUnstoredResult = errors.New("the recovery installer returned no state version")
)
