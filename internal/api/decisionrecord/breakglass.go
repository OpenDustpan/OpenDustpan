package decisionrecord

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"time"

	"opendustpan.org/opendustpan/internal/api/problem"
	"opendustpan.org/opendustpan/internal/api/refusal"
	"opendustpan.org/opendustpan/internal/api/route"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/internal/gatepasssvc"
	"opendustpan.org/opendustpan/internal/requestfacts"
	"opendustpan.org/opendustpan/internal/sessionauth"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// maxBreakGlassBody bounds the body of a request for a pass. A reason holds at
// most 500 characters, so a valid body is below it.
const maxBreakGlassBody = 8 << 10

// channelHeader names the request header that says where a request came from,
// for the audit entry.
const channelHeader = "Dustpan-Channel"

// Passes issues break-glass passes. *gatepasssvc.Service implements it.
type Passes interface {
	// Issue gives the caller a pass for the refused write of a record. See
	// gatepasssvc.Service.Issue for its errors.
	Issue(ctx context.Context, req *gatepasssvc.Request) (gatepasssvc.Issued, error)
}

// breakGlassRequest is the body of a request for a pass. A pointer makes a
// missing value differ from an empty one.
//
// Contract: never remove or rename these fields.
type breakGlassRequest struct {
	Reason *string `dustpan:"required" json:"reason"`
}

// breakGlassPass is one pass on the wire. The next write of the unit with the
// operation kind sends ID in the header X-Dustpan-Break-Glass-Pass.
//
// Contract: never remove or rename these fields.
type breakGlassPass struct {
	ID            string        `json:"id"`
	Record        gate.RecordID `json:"record"`
	Unit          string        `json:"unit"`
	UnitID        string        `json:"unitID"`
	OperationKind string        `json:"operationKind"`
	Reason        string        `json:"reason"`
	// FinalGates is true for a pass that also passes a final gate of the
	// installation in error.
	FinalGates bool      `json:"finalGates"`
	IssuedAt   time.Time `json:"issuedAt"`
	ExpiresAt  time.Time `json:"expiresAt"`
}

// issueBreakGlass serves POST on the break-glass path of a record. It answers
// 201 with the pass. The pass and its audit entry are one transaction in the
// store.
func (h *Handler) issueBreakGlass(w http.ResponseWriter, r *http.Request, p identity.Principal, t target) {
	ctx := r.Context()

	var in breakGlassRequest

	if err := route.DecodeBody(w, r, maxBreakGlassBody, &in); err != nil {
		h.writePassError(ctx, w, err)

		return
	}

	if in.Reason == nil {
		h.writePassError(ctx, w, problem.BadRequest(errcode.RequestBodyInvalid, "the body must hold reason"))

		return
	}

	issued, err := h.passes.Issue(ctx, &gatepasssvc.Request{
		Principal: p, Namespace: t.ns, Record: t.id, Reason: *in.Reason, Entry: h.passEntry(r, p),
	})
	if err != nil {
		h.recordPassRefusal(r, p, t, err)
		h.writePassError(ctx, w, err)

		return
	}

	pass := issued.Pass
	key := pass.Key()

	w.Header().Set("Cache-Control", "no-store")
	h.writeJSON(ctx, w, http.StatusCreated, breakGlassPass{
		ID: pass.ID(), Record: pass.Record(), Unit: issued.Unit.String(), UnitID: key.UnitID,
		OperationKind: string(key.Kind), Reason: pass.Reason(), FinalGates: pass.FinalGates(),
		IssuedAt: pass.IssuedAt(), ExpiresAt: pass.ExpiresAt(),
	})
}

// passEntry returns the audit entry of the issue with the facts of the
// request. The service sets the facts of the pass.
func (h *Handler) passEntry(r *http.Request, p identity.Principal) audit.Entry {
	facts := requestfacts.Read(r, sessionauth.AuditChannel(r, channelHeader))

	return audit.Entry{
		At: time.Time{}, Namespace: "", Subject: p.Subject, IDPSubject: "", TokenID: p.TokenID,
		Action: "", Object: "", Version: "", ValuePath: "", ValueCount: nil, Changes: nil,
		SourceIP: facts.SourceIP(), UserAgent: facts.UserAgent(),
		Channel: facts.Channel(), Kind: audit.KindOverride, Outcome: audit.OutcomeSuccess,
		RequestID: facts.RequestID(), ObjectID: "", PrevHash: "", Hash: "", Sequence: 0,
		FenceVersion: 0, PrincipalKind: string(p.Kind), JobID: "", Reason: "", Origin: nil,
	}
}

// recordPassRefusal writes the audit entry of a refused request for a pass.
// The entry names the caller, the action and a fixed reason, never a text of
// the request.
func (h *Handler) recordPassRefusal(r *http.Request, p identity.Principal, t target, err error) {
	action := identity.ActionNamespaceBreakGateError

	var reason string

	switch {
	case errors.Is(err, gatepasssvc.ErrSignInRequired):
		reason = gatepasssvc.ErrSignInRequired.Error()
	case errors.Is(err, gatepasssvc.ErrStaleSignIn):
		reason = gatepasssvc.ErrStaleSignIn.Error()
	case errors.Is(err, gatepasssvc.ErrNotInError):
		reason = gatepasssvc.ErrNotInError.Error()
	case errors.Is(err, gate.ErrNotFound):
		reason = "no state write of the caller has the decision record"
	case errors.Is(err, gate.ErrInvalid):
		reason = "the request for a break-glass pass is not valid"
	case errors.Is(err, identity.ErrDenied):
		reason = "the caller may not get a break-glass pass"

		// The route checked the namespace action, so the action that is
		// missing here is the one for a final gate of the installation.
		if errors.Is(err, gatepasssvc.ErrFinalGate) {
			action = identity.ActionInstallationBreakGateError
			reason = gatepasssvc.ErrFinalGate.Error()
		}
	default:
		reason = "the server could not issue the break-glass pass"
	}

	h.guard.Record(r.Context(), r, p, refusal.Denial{
		Action: action, Object: t.obj, Reason: reason, ReasonWithin: nil, Window: 0,
	})
}

// writePassError answers err on the route that issues a pass. An old sign-in
// answers 401 with the path that starts a new one.
func (h *Handler) writePassError(ctx context.Context, w http.ResponseWriter, err error) {
	wr := problem.Writer{Logger: h.logger, KeepDenied: keepFinalGate, Classify: classifyPass}

	if errors.Is(err, gatepasssvc.ErrStaleSignIn) {
		p := problem.New(http.StatusUnauthorized, errcode.MFAFreshStepRequired, gatepasssvc.ErrStaleSignIn.Error())

		if in, ok := sessionauth.SignInFrom(ctx); ok {
			p.Reauthenticate = sessionauth.SignInStartPrefix + url.PathEscape(in.Provider) + "?fresh=1"
		}

		wr.WriteProblem(ctx, w, p)

		return
	}

	wr.Write(ctx, w, err)
}

// keepFinalGate answers the denial of a pass for a final gate of the
// installation. Its message names the action that the caller lacks.
func keepFinalGate(err error) (problem.Problem, bool) {
	if errors.Is(err, gatepasssvc.ErrFinalGate) {
		return problem.New(http.StatusForbidden, errcode.AccessDenied, gatepasssvc.ErrFinalGate.Error()), true
	}

	return problem.Pass()
}

// classifyPass answers the errors of the pass service and of the gate domain.
// A record of another person answers as a record that does not exist.
func classifyPass(err error) (problem.Problem, bool) {
	switch {
	case errors.Is(err, gatepasssvc.ErrSignInRequired):
		return problem.New(
			http.StatusForbidden, errcode.MFAFreshStepRequired, gatepasssvc.ErrSignInRequired.Error(),
		), true
	case errors.Is(err, gatepasssvc.ErrNotInError):
		return problem.New(http.StatusConflict, errcode.GateNotInError, gatepasssvc.ErrNotInError.Error()), true
	case errors.Is(err, errNotFound), errors.Is(err, gate.ErrNotFound), errors.Is(err, namespace.ErrNotFound):
		return problem.New(http.StatusNotFound, errcode.GateNotFound,
			"no decision record of a state write that you made has this ID in the namespace"), true
	case errors.Is(err, gate.ErrInvalid):
		return problem.New(http.StatusUnprocessableEntity, errcode.GateInvalid,
			"the record ID is not valid, or the reason is not 1 to 500 characters with no control character"), true
	case errors.Is(err, gate.ErrUnavailable), errors.Is(err, namespace.ErrUnavailable):
		return problem.New(http.StatusServiceUnavailable, errcode.GateUnavailable,
			"the store of the break-glass passes is not available"), true
	}

	// Not an error of a pass: package problem answers it.
	return problem.Pass()
}
