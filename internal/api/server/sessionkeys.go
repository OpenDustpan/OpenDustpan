package server

// Session key routes of the installation API. The ring belongs to the
// installation, so each route acts on the object @server with the action
// server:manage-sign-in:
//
//   - GET  /api/dustpan/v1/session-keys reads the versions of the ring and
//     the effective rotation values,
//   - POST /api/dustpan/v1/session-keys/rotate adds a version, and with
//     retireAll retires each earlier version.
//
// No answer holds a key, a wrapped key or the ID of a key-encryption key.

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"time"

	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/internal/sessionkeysvc"
	"opendustpan.org/opendustpan/internal/textbody"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/session"
)

// Paths of the session key routes.
const (
	sessionKeysPath      = "/api/dustpan/v1/session-keys"
	sessionKeyRotatePath = "/api/dustpan/v1/session-keys/rotate"
)

// sessionKeyObject is the audit object of a refused rotation.
const sessionKeyObject = "session-keys"

// errSessionKeyBody is the answer of a body that is not the JSON object of
// the rotation.
var errSessionKeyBody = &codedError{
	status: http.StatusBadRequest, code: errcode.RequestBodyInvalid, args: nil,
	message: `the request body is not a valid rotation: send {"reason":"<text>","retireAll":false}`,
}

// errSessionKeyReason is the answer of a rotation with no reason or a reason
// over 500 characters.
var errSessionKeyReason = &codedError{
	status: http.StatusBadRequest, code: errcode.SessionReasonRequired, args: nil,
	message: "the rotation needs a reason of 1 to 500 characters",
}

// sessionKeyRotateRequest is the body of a rotation.
type sessionKeyRotateRequest struct {
	Reason    string `json:"reason"`
	RetireAll bool   `json:"retireAll"`
}

// sessionKeyBody is one version of the ring on the wire. A time with no
// value is absent.
//
// Contract: never remove or rename these fields.
type sessionKeyBody struct {
	KeyID      string  `json:"id"`
	State      string  `json:"state"`
	CreatedAt  string  `json:"createdAt"`
	SealsFrom  string  `json:"sealsFrom"`
	SealsUntil *string `json:"sealsUntil,omitempty"`
	RetiresAt  *string `json:"retiresAt,omitempty"`
}

// sessionKeyRotationBody holds the effective rotation values of the ring on
// this replica. Each duration is whole seconds.
//
// Contract: never remove or rename these fields.
type sessionKeyRotationBody struct {
	PeriodDays               int     `json:"periodDays"`
	PeriodLayer              string  `json:"periodLayer"`
	NextRotationAt           *string `json:"nextRotationAt,omitempty"`
	SealCountLimit           int64   `json:"sealCountLimit"`
	SealCountInstance        int64   `json:"sealCountInstance"`
	SealDelaySeconds         int64   `json:"sealDelaySeconds"`
	ReloadIntervalSeconds    int64   `json:"reloadIntervalSeconds"`
	OnDemandReloadMinSeconds int64   `json:"onDemandReloadMinSeconds"`
	RetireAfterSeconds       int64   `json:"retireAfterSeconds"`
	SealToRetireSeconds      int64   `json:"sealToRetireSeconds"`
	StaleAfterSeconds        int64   `json:"staleAfterSeconds"`
	LastReloadAt             *string `json:"lastReloadAt,omitempty"`
}

// sessionKeysResponse is the ring on the wire.
//
// Contract: never remove or rename these fields.
type sessionKeysResponse struct {
	Keys     []sessionKeyBody       `json:"keys"`
	Rotation sessionKeyRotationBody `json:"rotation"`
	Purposes []string               `json:"purposes"`
}

// countOf returns n as an int64 for the wire, or the largest int64 for a
// larger n. A seal count stays far below it.
func countOf(n uint64) int64 {
	if n > math.MaxInt64 {
		return math.MaxInt64
	}

	return int64(n)
}

// seconds returns d in whole seconds.
func seconds(d time.Duration) int64 {
	return int64(d / time.Second)
}

// sessionKeysOf maps the status of the ring to the wire. It copies the IDs,
// the states and the times only: the status holds no key material.
func sessionKeysOf(st sessionkeysvc.RingStatus) sessionKeysResponse {
	out := sessionKeysResponse{
		Keys: make([]sessionKeyBody, 0, len(st.Keys)),
		Rotation: sessionKeyRotationBody{
			PeriodDays:  st.Rotation.PeriodDays,
			PeriodLayer: st.Rotation.PeriodLayer,
			NextRotationAt: optionalWireTime(
				st.Rotation.NextRotationAt,
			),
			SealCountLimit:           countOf(st.Rotation.SealCountLimit),
			SealCountInstance:        countOf(st.Rotation.SealCountInstance),
			SealDelaySeconds:         seconds(st.Rotation.SealDelay),
			ReloadIntervalSeconds:    seconds(st.Rotation.ReloadInterval),
			OnDemandReloadMinSeconds: seconds(st.Rotation.OnDemandReloadMin),
			RetireAfterSeconds:       seconds(st.Rotation.RetireAfter),
			SealToRetireSeconds:      seconds(st.Rotation.SealToRetire),
			StaleAfterSeconds:        seconds(st.Rotation.StaleAfter),
			LastReloadAt:             optionalWireTime(st.Rotation.LastReloadAt),
		},
		Purposes: make([]string, 0, len(st.Purposes)),
	}

	for i := range st.Keys {
		k := &st.Keys[i]
		out.Keys = append(out.Keys, sessionKeyBody{
			KeyID: k.ID, State: string(k.State), CreatedAt: wireTime(k.CreatedAt), SealsFrom: wireTime(k.SealsFrom),
			SealsUntil: optionalWireTime(k.SealsUntil), RetiresAt: optionalWireTime(k.RetiresAt),
		})
	}

	for _, p := range st.Purposes {
		out.Purposes = append(out.Purposes, p.String())
	}

	return out
}

// sessionKeyRoutes returns the session key rows of the route table. A
// handler with no ring mounts none.
func (h *Handler) sessionKeyRoutes() []Route {
	if h.sessionKeys == nil {
		return nil
	}

	manage := []identity.Action{identity.ActionServerManageSignIn}

	return []Route{
		authorizedRoute(http.MethodGet, sessionKeysPath, manage, resolveServer, h.getSessionKeys),
		authorizedRoute(http.MethodPost, sessionKeyRotatePath, manage, resolveServer, h.rotateSessionKeys),
	}
}

// authorizeSessionKeys checks server:manage-sign-in on @server at the point
// of use. It fails closed with no authorizer.
func (h *Handler) authorizeSessionKeys(ctx context.Context, p identity.Principal) error {
	// Defense in depth: the route table authorizes server:manage-sign-in on
	// @server before each handler of the ring runs. This check stays, so that
	// a new row that mounts a handler cannot skip it, and it does not rely
	// on the route table.
	if h.authz == nil {
		return identity.ErrDenied
	}

	if err := h.authz.Authorize(ctx, p, identity.ActionServerManageSignIn, identity.ServerObject()); err != nil {
		return fmt.Errorf("manage the session keys: %w", err)
	}

	return nil
}

// getSessionKeys serves GET /api/dustpan/v1/session-keys.
func (h *Handler) getSessionKeys(w http.ResponseWriter, r *http.Request, p identity.Principal, _ identity.Object) {
	ctx := r.Context()

	if err := h.authorizeSessionKeys(ctx, p); err != nil {
		h.appendServerChange(r, p, serverChange{
			at: h.now(), action: identity.ActionServerManageSignIn, object: sessionKeyObject,
			outcome: audit.OutcomeFailure,
		})
		h.writeError(ctx, w, err)

		return
	}

	st, err := h.sessionKeys.Status(ctx)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	w.Header().Set("Cache-Control", "no-store")
	h.writeJSON(ctx, w, http.StatusOK, sessionKeysOf(st))
}

// rotateSessionKeys serves POST /api/dustpan/v1/session-keys/rotate: it adds
// a version and answers 200 with the ring. A rotation with retireAll ends
// each session and each signed URL, so it asks the fresh step that the
// policy of the installation requires, through the freshstep.Guard of the
// handler. Each refusal writes a failure entry.
func (h *Handler) rotateSessionKeys(w http.ResponseWriter, r *http.Request, p identity.Principal, _ identity.Object) {
	ctx := h.withFreshness(r.Context())
	r = r.WithContext(ctx)

	st, err := h.rotate(w, r, p)
	if err != nil {
		h.appendServerChange(r, p, serverChange{
			at: h.now(), action: identity.ActionServerManageSignIn, object: sessionKeyObject,
			outcome: audit.OutcomeFailure,
		})
		h.writeError(ctx, w, err)

		return
	}

	w.Header().Set("Cache-Control", "no-store")
	h.writeJSON(ctx, w, http.StatusOK, sessionKeysOf(st))
}

// rotate decodes the body of r, checks it, and rotates the ring.
func (h *Handler) rotate(
	w http.ResponseWriter,
	r *http.Request,
	p identity.Principal,
) (sessionkeysvc.RingStatus, error) {
	var none sessionkeysvc.RingStatus

	if err := h.authorizeSessionKeys(r.Context(), p); err != nil {
		return none, err
	}

	body, readErr := readBody(w, r, errSessionKeyBody)
	if readErr != nil {
		return none, readErr
	}

	// The strict decoder refuses an unknown field, a repeated key, a body
	// that is not one object and text that a decode would change.
	var req sessionKeyRotateRequest
	if textbody.Unmarshal(body, &req, textbody.Object()) != nil {
		return none, errSessionKeyBody
	}

	// Defense in depth: Ring.Rotate refuses the same reason. This check
	// stays, so that the answer has its own code, and it does not rely on
	// the ring.
	if sessionkeysvc.ValidRotationReason(req.Reason) != nil {
		return none, errSessionKeyReason
	}

	if req.RetireAll {
		if err := h.checkTokenFreshness(r); err != nil {
			return none, err
		}
	}

	st, err := h.sessionKeys.Rotate(
		r.Context(),
		sessionkeysvc.RotateRequest{Reason: req.Reason, RetireAll: req.RetireAll},
		callerEntry(r, p, identity.ActionServerManageSignIn),
	)
	if errors.Is(err, session.ErrInvalid) {
		return none, errSessionKeyReason
	}

	if err != nil {
		return none, err
	}

	return st, nil
}
