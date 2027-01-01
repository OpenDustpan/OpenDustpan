package server

// TOTP factor routes of the installation API. A person adds a TOTP factor to
// the own account in two steps. The first gives the secret of a pending factor,
// and needs a fresh step or, for a person with no factor, an enrollment code.
// The second takes the first code of the app and makes the factor active.

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"time"

	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/internal/mfasvc"
	"opendustpan.org/opendustpan/internal/sessionauth"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/localuser"
	"opendustpan.org/opendustpan/pkg/mfa"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/session"
)

// Route paths and the description tag of the TOTP factor.
const (
	totpEnrollPath  = "/api/dustpan/v1/me/factors/totp/enroll"
	totpConfirmPath = "/api/dustpan/v1/me/factors/totp/{id}/confirm"
	totpPath        = "/api/dustpan/v1/me/factors/totp/{id}"
	ownFactorsPath  = "/api/dustpan/v1/me/factors"
	tagFactors      = "factors"
)

// totpIssuer names the server in the app of the person.
const totpIssuer = "OpenDustpan"

// maxFactorBody bounds the body of a factor request: one short code.
const maxFactorBody = 1024

// Answers of the TOTP factor routes.
var (
	errFactorBody = &codedError{
		status: http.StatusBadRequest, code: errcode.MFAFactorInvalid, args: nil,
		message: "the request for a TOTP factor is not valid: to enroll, send an empty object or the field " +
			"enrollmentCode, and to confirm, send the field code with 6 digits",
	}
	errFactorBreakGlass = &codedError{
		status: http.StatusBadRequest, code: errcode.MFAFactorInvalid, args: nil,
		message: "a break-glass account cannot enroll a factor here: it signs in with its passkey only",
	}
	errFactorMFAOff = &codedError{
		status: http.StatusConflict, code: errcode.MFAOff, args: nil,
		message: "built-in MFA is off, so no factor can be added: " +
			"ask an administrator to set mfa.enabled to true, then try again",
	}
	// errFactorCodeRefused is the one answer of a refused code. The audit entry
	// holds the real reason.
	errFactorCodeRefused = &codedError{
		status: http.StatusForbidden, code: errcode.MFASecondFactorFailed, args: nil,
		message: "The code is not valid. To confirm, send the code that your app shows now. " +
			"To enroll with no factor, ask an administrator for a new enrollment code.",
	}
)

// errFactorNotFound is the one answer of an ID that is not the active factor of
// the caller, also when another person holds it.
var errFactorNotFound = &codedError{
	status: http.StatusNotFound, code: errcode.MFAFactorNotFound, args: nil,
	message: "no active factor with this ID. To see your factors, send GET " + ownFactorsPath,
}

// TOTPEnrollmentService adds and removes the TOTP factor of a person, and lists
// the factors of the person.
// *mfasvc.TOTPEnrollment meets it.
type TOTPEnrollmentService interface {
	Enroll(ctx context.Context, a *mfasvc.Actor, code string) (mfasvc.NewTOTP, error)
	Confirm(ctx context.Context, a *mfasvc.Actor, in mfasvc.ConfirmTOTPInput) (uint64, error)
	Factors(ctx context.Context, a *mfasvc.Actor) ([]mfasvc.Factor, error)
	Remove(ctx context.Context, a *mfasvc.Actor, id string, generation uint64) (uint64, error)
}

// factorBody is one second factor of the caller. It holds no secret. The name of
// a TOTP factor is empty.
type factorBody struct {
	ID        string `json:"id"`
	Kind      string `json:"kind"`
	Name      string `json:"name"`
	Suspended bool   `json:"suspended"`
}

// factorsResponse is the second factors of the caller.
type factorsResponse struct {
	Factors []factorBody `json:"factors"`
}

// enrollTOTPRequest is the body of an enroll.
type enrollTOTPRequest struct {
	EnrollmentCode string `json:"enrollmentCode,omitempty"`
}

// enrolledTOTPResponse is a pending factor. Secret and URI are shown one time.
type enrolledTOTPResponse struct {
	ID        string `json:"id"`
	Secret    string `json:"secret"`
	URI       string `json:"uri"`
	ExpiresAt string `json:"expiresAt"`
}

// confirmTOTPRequest is the body of a confirm.
type confirmTOTPRequest struct {
	Code string `json:"code"`
}

// totpFactorRoutes returns the rows of the TOTP factor. A handler with no
// service or no console sign-in mounts none.
//
// The enroll and the confirm do not use freshAlways, because a person with no factor has no
// fresh step and proves the enroll with a code. The service refuses a request
// with neither.
func (h *Handler) totpFactorRoutes() []Route {
	if h.totpEnrollment == nil || h.signIn == nil {
		return nil
	}

	actions := []identity.Action{identity.ActionCallerManageSignIn}

	return []Route{
		authorizedRoute(http.MethodPost, totpEnrollPath, actions, resolveCaller, h.enrollTOTP),
		authorizedRoute(http.MethodPost, totpConfirmPath, actions, resolveCaller, h.confirmTOTP),
		authorizedRoute(http.MethodDelete, totpPath, actions, resolveCaller,
			h.freshAlways(identity.ActionCallerManageSignIn, h.removeTOTP)),
		authorizedRoute(http.MethodGet, ownFactorsPath, []identity.Action{identity.ActionCallerRead}, resolveCaller,
			h.listFactors),
	}
}

// enrollTOTP answers 201 with the secret of a pending factor.
func (h *Handler) enrollTOTP(w http.ResponseWriter, r *http.Request, p identity.Principal, _ identity.Object) {
	ctx := h.withFreshness(r.Context())
	r = r.WithContext(ctx)

	noStore(w)

	caller, person, ok := h.passkeyCaller(w, r, p, unknownFactor())
	if !ok {
		return
	}

	var req enrollTOTPRequest
	if !h.decodeFactorBody(w, r, p, person.ID, &req) {
		return
	}

	actor := h.passkeyActor(r, p, &caller, identity.ActionCallerManageSignIn)

	n, err := h.totpEnrollment.Enroll(ctx, &actor, req.EnrollmentCode)
	if err != nil {
		h.writeError(ctx, w, h.factorError(r, err))

		return
	}

	h.writeJSON(ctx, w, http.StatusCreated, enrolledTOTPResponse{
		ID: n.ID, Secret: n.Secret, URI: totpURI(person.DisplayName, n.Secret),
		ExpiresAt: n.ExpiresAt.UTC().Format(time.RFC3339),
	})
}

// confirmTOTP makes the pending factor active and answers 204. It ends every
// session of the person, and the browser of the confirm gets new cookies.
func (h *Handler) confirmTOTP(w http.ResponseWriter, r *http.Request, p identity.Principal, _ identity.Object) {
	ctx := h.withFreshness(r.Context())
	r = r.WithContext(ctx)

	noStore(w)

	caller, person, ok := h.passkeyCaller(w, r, p, unknownFactor())
	if !ok {
		return
	}

	id := r.PathValue("id")

	// Defense in depth: the service compares the ID with the pending factor.
	// This check stays so that a path with a character that no factor ID has
	// never reaches the service or the audit log.
	if !ident.Valid(id, mfa.MaxIDLength) {
		h.refusePasskey(w, r, p, factorRefusal(person.ID), errFactorCodeRefused)

		return
	}

	var req confirmTOTPRequest
	if !h.decodeFactorBody(w, r, p, person.ID, &req) {
		return
	}

	actor := h.passkeyActor(r, p, &caller, identity.ActionCallerManageSignIn)

	g, err := h.totpEnrollment.Confirm(ctx, &actor, mfasvc.ConfirmTOTPInput{
		ID: id, Code: req.Code, Generation: caller.Match.Session.Generation,
	})
	if err != nil {
		h.writeError(ctx, w, h.factorError(r, err))

		return
	}

	h.renewSession(ctx, w, r, &caller, g)
	w.WriteHeader(http.StatusNoContent)
}

// removeTOTP removes the active TOTP factor of the caller and answers 204. It
// ends every session of the person, and the browser of the remove gets new
// cookies. A factor of another person answers like one that does not exist.
func (h *Handler) removeTOTP(w http.ResponseWriter, r *http.Request, p identity.Principal, _ identity.Object) {
	ctx := h.withFreshness(r.Context())
	r = r.WithContext(ctx)

	noStore(w)

	caller, person, ok := h.passkeyCaller(w, r, p, unknownFactor())
	if !ok {
		return
	}

	id := r.PathValue("id")

	// Defense in depth: the service and the store check the ID again. This check
	// stays so that a path with a character that no factor ID has never reaches
	// them.
	if !ident.Valid(id, mfa.MaxIDLength) {
		h.refusePasskey(w, r, p, factorRefusal(person.ID), errFactorNotFound)

		return
	}

	actor := h.passkeyActor(r, p, &caller, identity.ActionCallerManageSignIn)

	g, err := h.totpEnrollment.Remove(ctx, &actor, id, caller.Match.Session.Generation)
	if err != nil {
		h.writeError(ctx, w, h.factorError(r, err))

		return
	}

	h.renewSession(ctx, w, r, &caller, g)
	w.WriteHeader(http.StatusNoContent)
}

// listFactors answers the second factors of the caller.
func (h *Handler) listFactors(w http.ResponseWriter, r *http.Request, p identity.Principal, _ identity.Object) {
	ctx := r.Context()

	noStore(w)

	caller, _, ok := h.passkeyCaller(w, r, p, unknownFactor())
	if !ok {
		return
	}

	actor := h.passkeyActor(r, p, &caller, identity.ActionCallerRead)

	factors, err := h.totpEnrollment.Factors(ctx, &actor)
	if err != nil {
		h.writeError(ctx, w, h.factorError(r, err))

		return
	}

	out := factorsResponse{Factors: make([]factorBody, 0, len(factors))}
	for _, f := range factors {
		out.Factors = append(out.Factors, factorBody(f))
	}

	h.writeJSON(ctx, w, http.StatusOK, out)
}

// decodeFactorBody reads the body of a request about the factor of the person
// id into v. It answers 400 after a denial entry, and returns false, for a body
// that is not valid. The entry holds no part of the body.
func (h *Handler) decodeFactorBody(
	w http.ResponseWriter, r *http.Request, p identity.Principal, id string, v any,
) bool {
	body, err := readBodyUpTo(w, r, maxFactorBody, errFactorBody)
	if err == nil {
		err = decodeBody(body, v, errFactorBody)
	}

	if err != nil {
		h.refusePasskey(w, r, p, factorRefusal(id), err)

		return false
	}

	return true
}

// factorError returns the coded answer of an error of the service. A refusal
// for no fresh step names the step of the caller.
func (h *Handler) factorError(r *http.Request, err error) error {
	switch {
	case errors.Is(err, mfa.ErrFreshStep):
		if fresh := h.requireAlwaysFresh(r); fresh != nil {
			return fresh
		}

		return errFreshStepRequired
	case errors.Is(err, session.ErrGenerationChanged):
		return errFreshStepRequired
	default:
		return factorOtherError(err)
	}
}

// factorOtherError returns the coded answer of the other errors of the factor
// service.
func factorOtherError(err error) error {
	switch {
	case errors.Is(err, mfa.ErrUnavailable):
		return errSecondFactorUnavailable
	case errors.Is(err, mfasvc.ErrSecondFactorFailed):
		return errFactorCodeRefused
	case errors.Is(err, sessionauth.ErrMFAOff):
		return errFactorMFAOff
	case errors.Is(err, mfasvc.ErrBreakGlassFactor):
		return errFactorBreakGlass
	case errors.Is(err, localuser.ErrDemoFixed):
		return localUserError(err)
	case errors.Is(err, mfa.ErrWrongPerson):
		return errPasskeySessionRequired
	case errors.Is(err, mfa.ErrNotFound):
		return errFactorNotFound
	case errors.Is(err, mfa.ErrInvalid):
		return errFactorBody
	default:
		return err
	}
}

func factorRefusal(id string) passkeyRefusal {
	return passkeyRefusal{action: mfasvc.ActionTOTPRefused, object: principal.Ref(id)}
}

// unknownFactor returns the refusal of a request that names no person yet.
func unknownFactor() passkeyRefusal { return factorRefusal("unknown") }

// totpURI returns the key URI that an app reads from a QR code. The name of
// the person is escaped, because it can hold any character.
func totpURI(name, secret string) string {
	q := url.Values{}
	q.Set("secret", secret)
	q.Set("issuer", totpIssuer)

	return "otpauth://totp/" + url.PathEscape(totpIssuer+":"+name) + "?" + q.Encode()
}
