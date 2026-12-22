package decisionrecord

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"time"

	"opendustpan.org/opendustpan/internal/api/problem"
	"opendustpan.org/opendustpan/internal/api/refusal"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/internal/gatepasssvc"
	"opendustpan.org/opendustpan/internal/requestfacts"
	"opendustpan.org/opendustpan/internal/sessionauth"
	"opendustpan.org/opendustpan/internal/textbody"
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

// errNoReason means that the body holds no reason.
var errNoReason = errors.New("the body must hold reason")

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
	FinalGates bool `json:"finalGates"`
	// UnansweredGates is true for a pass that also passes a gate that nobody
	// evaluated, because the policy engine did not answer.
	UnansweredGates bool      `json:"unansweredGates"`
	IssuedAt        time.Time `json:"issuedAt"`
	ExpiresAt       time.Time `json:"expiresAt"`
}

// issueBreakGlass serves POST on the break-glass path of a record. It answers
// 201 with the pass. The pass and its audit entry are one transaction in the
// store.
func (h *Handler) issueBreakGlass(w http.ResponseWriter, r *http.Request, p identity.Principal, t target) {
	ctx := r.Context()

	var in breakGlassRequest

	err := textbody.Decode(w, r, maxBreakGlassBody, &in, textbody.Object())
	if err == nil && in.Reason == nil {
		err = errNoReason
	}

	if err != nil {
		h.recordPassRefusal(r, p, t, err)
		h.writePassError(ctx, w, err)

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
		UnansweredGates: pass.UnansweredGates(),
		IssuedAt:        pass.IssuedAt(), ExpiresAt: pass.ExpiresAt(),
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

	// The route checked the namespace action, so the action that is missing
	// here is the one for a final gate of the installation.
	if errors.Is(err, gatepasssvc.ErrFinalGate) {
		action = identity.ActionInstallationBreakGateError
	}

	cause := passCauseOf(err)

	// The code of the cause is part of the key of the limiter. So many refusals
	// of one cause, for example an old sign-in, never hide another cause.
	h.guard.RecordKeyed(r.Context(), r, p, refusal.Denial{
		Action: action, Object: t.obj, Reason: cause.reason, ReasonWithin: nil, Window: 0,
	}, refusal.KeyHint{Code: cause.code, ByClient: false})
}

// passCause is the cause of a refused request for a pass: a fixed code for the
// limiter and a fixed reason for the audit entry.
type passCause struct{ code, reason string }

// passCauseOf returns the cause of err. An error that no case knows is a
// failure of the server.
func passCauseOf(err error) passCause {
	switch {
	case errors.Is(err, gatepasssvc.ErrSignInRequired):
		return passCause{"sign-in-required", gatepasssvc.ErrSignInRequired.Error()}
	case errors.Is(err, gatepasssvc.ErrStaleSignIn):
		return passCause{"stale-sign-in", gatepasssvc.ErrStaleSignIn.Error()}
	case errors.Is(err, gatepasssvc.ErrNotInError):
		return passCause{"not-in-error", gatepasssvc.ErrNotInError.Error()}
	case errors.Is(err, gatepasssvc.ErrFinalGate):
		return passCause{"final-gate", gatepasssvc.ErrFinalGate.Error()}
	case errors.Is(err, gate.ErrNotFound):
		return passCause{"no-record", "no state write of the caller has the decision record"}
	case errors.Is(err, gate.ErrInvalid), badPassBody(err):
		return passCause{"invalid", "the request for a break-glass pass is not valid"}
	case errors.Is(err, identity.ErrDenied):
		return passCause{"denied", "the caller may not get a break-glass pass"}
	}

	return passCause{"server", "the server could not issue the break-glass pass"}
}

// badPassBody reports whether err is an error of the body of the request.
func badPassBody(err error) bool {
	for _, bad := range []error{
		errNoReason, textbody.ErrEmpty, textbody.ErrText, textbody.ErrJSON, textbody.ErrUnreadable, textbody.ErrTooLarge,
	} {
		if errors.Is(err, bad) {
			return true
		}
	}

	return false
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
	if tooLarge, ok := errors.AsType[*textbody.TooLargeError](err); ok {
		return problem.New(http.StatusRequestEntityTooLarge, errcode.RequestBodyTooLarge, tooLarge.Error(),
			errcode.Quantity("maxBytes", tooLarge.Limit)), true
	}

	switch {
	case badPassBody(err):
		return problem.New(http.StatusBadRequest, errcode.RequestBodyInvalid,
			"send one JSON object that holds reason, as UTF-8 text"), true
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
