package server

// Enrollment code routes of the installation API. An enrollment code lets a
// person with no factor enroll the first one, so a stolen session alone never
// can. Each route needs the action principal:issue-enrollment-code on the
// installation. The issue also needs a fresh step of the administrator, a
// reason, and a reach that covers the person.

import (
	"context"
	"errors"
	"net/http"
	"time"

	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/internal/mfasvc"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/mfa"
	"opendustpan.org/opendustpan/pkg/principal"
)

// Route paths and the description tag of the enrollment codes.
const (
	enrollmentCodesPath = "/api/dustpan/v1/principals/{principal}/enrollment-codes"
	enrollmentCodePath  = enrollmentCodesPath + "/{code}"
	tagEnrollmentCodes  = "enrollment-codes"
)

// maxEnrollmentCodeBody bounds the body of an issue: a reason in JSON escapes.
const maxEnrollmentCodeBody = 8 * 1024

// Answers of the enrollment code routes.
var (
	errEnrollmentCodeBody = &codedError{
		status: http.StatusBadRequest, code: errcode.MFAEnrollmentCodeInvalid, args: nil,
		message: `the request for an enrollment code is not valid: send {"reason":"..."} with 1 to 1024 bytes of ` +
			`printable text, for a person that exists`,
	}
	errEnrollmentCodeNotFound = &codedError{
		status: http.StatusNotFound, code: errcode.MFAEnrollmentCodeNotFound, args: nil,
		message: "the person has no open enrollment code with this ID",
	}
	errEnrollmentCodeUnavailable = &codedError{
		status: http.StatusServiceUnavailable, code: errcode.MFAUnavailable, args: nil,
		message: "the server cannot make or read an enrollment code now: try again later",
	}
	errEnrollmentCodeOutsideReach = &codedError{
		status: http.StatusForbidden, code: errcode.LocalUserOutsideReach, args: nil,
		message: "The enrollment code needs a reach that covers each grant of the person. " +
			"List your grants with GET /api/dustpan/v1/me/grants.",
	}
)

// EnrollmentCodeService issues, shows and ends the enrollment codes.
// *mfasvc.EnrollmentCodes meets it.
type EnrollmentCodeService interface {
	Issue(ctx context.Context, a *mfasvc.Actor, in mfasvc.IssueInput) (mfasvc.IssuedCode, error)
	Status(ctx context.Context, a *mfasvc.Actor, personID string) (mfa.EnrollmentCode, error)
	Revoke(ctx context.Context, a *mfasvc.Actor, personID, id string) error
}

// issueEnrollmentCodeRequest is the body of an issue.
type issueEnrollmentCodeRequest struct {
	Reason string `json:"reason"`
}

// enrollmentCodeResponse is one open code with no text.
type enrollmentCodeResponse struct {
	ID        string `json:"id"`
	Principal string `json:"principal"`
	CreatedAt string `json:"createdAt"`
	ExpiresAt string `json:"expiresAt"`
	CreatedBy string `json:"createdBy"`
	Reason    string `json:"reason"`
}

// issuedEnrollmentCodeResponse is a new code. Code is shown one time.
type issuedEnrollmentCodeResponse struct {
	Code string `json:"code"`
	enrollmentCodeResponse
}

// enrollmentCodeRoutes returns the rows of the enrollment codes. A handler
// with no service or no console sign-in mounts none.
func (h *Handler) enrollmentCodeRoutes() []Route {
	if h.enrollmentCodes == nil || h.signIn == nil {
		return nil
	}

	const action = identity.ActionPrincipalIssueEnrollmentCode

	actions := []identity.Action{action}

	return []Route{
		authorizedRoute(http.MethodPost, enrollmentCodesPath, actions, resolveServer,
			h.freshAlways(action, h.issueEnrollmentCode)),
		authorizedRoute(http.MethodGet, enrollmentCodesPath, actions, resolveServer, h.showEnrollmentCode),
		authorizedRoute(http.MethodDelete, enrollmentCodePath, actions, resolveServer, h.revokeEnrollmentCode),
	}
}

// enrollmentCodeRequest returns the actor and the person of a request. It
// answers 404 and returns false for an ID that no person has.
//
// Defense in depth: the service checks the ID and the store reads it by
// placeholder. This check does not rely on them, so that a hostile ID never
// reaches either layer.
func (h *Handler) enrollmentCodeRequest(
	w http.ResponseWriter, r *http.Request, p identity.Principal,
) (*mfasvc.Actor, string, bool) {
	const action = identity.ActionPrincipalIssueEnrollmentCode

	noStore(w)

	person := r.PathValue("principal")
	if !ident.Valid(person, mfa.MaxIDLength) {
		h.appendServerChangeReason(r, p, serverChange{
			at: h.now(), action: mfasvc.ActionEnrollmentCodeRefused, object: principal.Ref("unknown"),
			outcome: audit.OutcomeDenied,
		}, "the ID has a form that no principal has")
		h.writeError(r.Context(), w, errEnrollmentCodeNotFound)

		return nil, "", false
	}

	a := breakGlassActor(r, callerEntry(r, p, action), p)
	a.Fresh = h.requireAlwaysFresh(r) == nil

	return a, person, true
}

// issueEnrollmentCode answers 201 with a new code. The code is a secret that
// the server shows one time.
func (h *Handler) issueEnrollmentCode(w http.ResponseWriter, r *http.Request, p identity.Principal, _ identity.Object) {
	a, person, ok := h.enrollmentCodeRequest(w, r, p)
	if !ok {
		return
	}

	ctx := r.Context()

	var req issueEnrollmentCodeRequest

	body, err := readBodyUpTo(w, r, maxEnrollmentCodeBody, errEnrollmentCodeBody)
	if err == nil {
		err = decodeBody(body, &req, errEnrollmentCodeBody)
	}

	if err != nil {
		h.appendServerChangeReason(r, p, serverChange{
			at: h.now(), action: mfasvc.ActionEnrollmentCodeRefused, object: principal.Ref(person),
			outcome: audit.OutcomeDenied,
		}, "the body is not valid")
		h.writeError(ctx, w, err)

		return
	}

	issued, err := h.enrollmentCodes.Issue(ctx, a, mfasvc.IssueInput{PersonID: person, Reason: req.Reason})
	if err != nil {
		h.writeError(ctx, w, enrollmentCodeError(err))

		return
	}

	h.writeJSON(ctx, w, http.StatusCreated, issuedEnrollmentCodeResponse{
		Code: issued.Text, enrollmentCodeResponse: enrollmentCodeOf(&issued.EnrollmentCode),
	})
}

// showEnrollmentCode answers 200 with the open code of the person, with no
// text.
func (h *Handler) showEnrollmentCode(w http.ResponseWriter, r *http.Request, p identity.Principal, _ identity.Object) {
	a, person, ok := h.enrollmentCodeRequest(w, r, p)
	if !ok {
		return
	}

	code, err := h.enrollmentCodes.Status(r.Context(), a, person)
	if err != nil {
		h.writeError(r.Context(), w, enrollmentCodeError(err))

		return
	}

	h.writeJSON(r.Context(), w, http.StatusOK, enrollmentCodeOf(&code))
}

// revokeEnrollmentCode ends one code and answers 204.
func (h *Handler) revokeEnrollmentCode(
	w http.ResponseWriter, r *http.Request, p identity.Principal, _ identity.Object,
) {
	a, person, ok := h.enrollmentCodeRequest(w, r, p)
	if !ok {
		return
	}

	if err := h.enrollmentCodes.Revoke(r.Context(), a, person, r.PathValue("code")); err != nil {
		h.writeError(r.Context(), w, enrollmentCodeError(err))

		return
	}

	w.WriteHeader(http.StatusNoContent)
}

// enrollmentCodeError returns the coded answer of an error of the service. An
// error that the table does not name passes as it is.
func enrollmentCodeError(err error) error {
	switch {
	case errors.Is(err, mfa.ErrOutsideReach):
		return errEnrollmentCodeOutsideReach
	case errors.Is(err, mfa.ErrNotFound):
		return errEnrollmentCodeNotFound
	case errors.Is(err, mfa.ErrInvalid):
		return errEnrollmentCodeBody
	case errors.Is(err, mfa.ErrUnavailable):
		return errEnrollmentCodeUnavailable
	case errors.Is(err, mfa.ErrWrongPerson):
		return errPasskeySessionRequired
	default:
		return err
	}
}

func enrollmentCodeOf(c *mfa.EnrollmentCode) enrollmentCodeResponse {
	return enrollmentCodeResponse{
		ID: c.ID, Principal: c.PersonID, CreatedAt: c.CreatedAt.UTC().Format(time.RFC3339),
		ExpiresAt: c.ExpiresAt.UTC().Format(time.RFC3339), CreatedBy: c.CreatedBy, Reason: c.Reason,
	}
}
