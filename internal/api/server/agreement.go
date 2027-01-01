package server

// Routes of the record that each start of a server compares itself with. The
// record belongs to the installation, so each route acts on the object
// @server:
//
//   - GET /api/dustpan/v1/audit-signing-keys lists the public keys that sign
//     the audit checkpoints (server:read-audit),
//   - DELETE /api/dustpan/v1/audit-signing-keys/{id} deletes one of them
//     (server:manage-audit),
//   - GET /api/dustpan/v1/bootstrap-tokens lists the recorded bootstrap admin
//     tokens with the subject of each (server:read-settings),
//   - DELETE /api/dustpan/v1/bootstrap-tokens/{id} deletes one of them
//     (server:manage-settings).
//
// No answer holds a private key, a token or a verifier of a token. A delete
// does not change a server that runs: only the next start reads the record.
//
// A delete removes a comparison, so it reduces security: both DELETE routes
// need a fresh authentication while the setting freshAuthEnabled is on. The
// server refuses the delete of the signing key that it signs with itself.

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"opendustpan.org/opendustpan/internal/api/apidesc"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/installation"
)

// Paths of the routes of the record.
const (
	signingKeysPath  = "/api/dustpan/v1/audit-signing-keys"
	signingKeyPath   = "/api/dustpan/v1/audit-signing-keys/{id}"
	adminRecordsPath = "/api/dustpan/v1/bootstrap-tokens"
	adminRecordPath  = "/api/dustpan/v1/bootstrap-tokens/{id}"
)

// Agreement is the record of the installation with what this server knows about
// it.
type Agreement struct {
	// Store keeps the record.
	Store installation.AgreementStore
	// SigningKeyID is the ID of the key that this server signs its audit
	// checkpoints with. It is empty when signed checkpoints are off. The server
	// knows no key of another instance.
	SigningKeyID string
}

// errSigningKeyInUse reports a delete of the key that this server signs with.
// Without the row, a start that does not know the key passes and then reports a
// changed audit log.
var errSigningKeyInUse = errors.New("this server signs its audit checkpoints with the key")

// tagAgreement is the tag of the routes of the record.
const tagAgreement = "agreement"

// signingKeyBody is one recorded signing key on the wire. The public key has
// the form of a line of the verify keys file.
//
// Contract: never remove or rename these fields.
type signingKeyBody struct {
	ID         string `json:"id"`
	PublicKey  string `json:"publicKey"`
	RecordedAt string `json:"recordedAt"`
	RecordedBy string `json:"recordedBy"`
}

// signingKeysResponse lists the recorded signing keys, oldest first.
type signingKeysResponse struct {
	SigningKeys []signingKeyBody `json:"signingKeys"`
}

// bootstrapTokenBody is one recorded bootstrap admin token on the wire.
//
// Contract: never remove or rename these fields.
type bootstrapTokenBody struct {
	ID         string `json:"id"`
	Subject    string `json:"subject"`
	RecordedAt string `json:"recordedAt"`
	RecordedBy string `json:"recordedBy"`
}

// bootstrapTokensResponse lists the recorded tokens in the order of the list.
type bootstrapTokensResponse struct {
	BootstrapTokens []bootstrapTokenBody `json:"bootstrapTokens"`
}

// agreementRoutes returns the rows of the record in the route table. Without a
// store it returns none.
func (h *Handler) agreementRoutes() []Route {
	if h.agreement == nil {
		return nil
	}

	only := func(action identity.Action) []identity.Action { return []identity.Action{action} }

	return []Route{
		authorizedRoute(http.MethodGet, signingKeysPath, only(identity.ActionServerReadAudit),
			resolveServer, h.listSigningKeys),
		authorizedRoute(http.MethodDelete, signingKeyPath, only(identity.ActionServerManageAudit),
			resolveServer, h.fresh(identity.ActionServerManageAudit, h.deleteSigningKey)),
		authorizedRoute(http.MethodGet, adminRecordsPath, only(identity.ActionServerReadSettings),
			resolveServer, h.listBootstrapTokens),
		authorizedRoute(http.MethodDelete, adminRecordPath, only(identity.ActionServerManageSettings),
			resolveServer, h.fresh(identity.ActionServerManageSettings, h.deleteBootstrapToken)),
	}
}

// agreementKeyInMaintenance is the text of both deletes for maintenance mode.
const agreementKeyInMaintenance = "In maintenance mode, send the request without the Idempotency-Key header: " +
	"with the header, the server deletes nothing and answers 503."

// agreementOperationLabels names the routes of the record in the description.
// The key is the pattern of the route.
func agreementOperationLabels() map[string]apidesc.Label {
	return map[string]apidesc.Label{
		apidesc.Pattern(http.MethodGet, signingKeysPath): apidesc.Name("listAuditSigningKeys", tagAgreement).
			On(apidesc.KindServer).
			WithBodies(apidesc.NoBody, apidesc.Typed[signingKeysResponse]("AuditSigningKeys",
				apidesc.Named[signingKeyBody]("AuditSigningKey"))),
		apidesc.Pattern(http.MethodDelete, signingKeyPath): apidesc.Name("deleteAuditSigningKey", tagAgreement).
			On(apidesc.KindServer).
			Describe("Deletes one recorded audit signing key. The server that answers refuses the key that it "+
				"signs with itself: 409, agreement.key-in-use. It cannot know the keys of the other running "+
				"instances. So first start each instance with --audit-checkpoints=false and without "+
				"--audit-signing-key-file and --audit-verify-keys-file. With the setting freshAuthEnabled on, the "+
				"request needs a fresh authentication. "+agreementKeyInMaintenance).
			WithKey().
			WithBodies(apidesc.NoBody, apidesc.NoBody),
		apidesc.Pattern(http.MethodGet, adminRecordsPath): apidesc.Name("listBootstrapTokens", tagAgreement).
			On(apidesc.KindServer).
			WithBodies(apidesc.NoBody, apidesc.Typed[bootstrapTokensResponse]("BootstrapTokens",
				apidesc.Named[bootstrapTokenBody]("BootstrapToken"))),
		apidesc.Pattern(http.MethodDelete, adminRecordPath): apidesc.Name("deleteBootstrapToken", tagAgreement).
			On(apidesc.KindServer).
			Describe("Deletes the record of one bootstrap admin token. The token itself stays valid on each "+
				"instance that has it. The next start with the token records it again, at any position. With the "+
				"setting freshAuthEnabled on, the request needs a fresh authentication. "+agreementKeyInMaintenance).
			WithKey().
			WithBodies(apidesc.NoBody, apidesc.NoBody),
	}
}

// authorizeAgreement checks action on @server at the point of use. It fails
// closed with no authorizer.
func (h *Handler) authorizeAgreement(ctx context.Context, p identity.Principal, action identity.Action) error {
	// Defense in depth: the route table authorizes the action on @server
	// before each handler of the record runs. This check stays, so that a new
	// row that mounts a handler cannot skip it, and it does not rely on the
	// route table.
	if h.authz == nil {
		return identity.ErrDenied
	}

	if err := h.authz.Authorize(ctx, p, action, identity.ServerObject()); err != nil {
		return fmt.Errorf("use the record of the starts: %w", err)
	}

	return nil
}

// agreementCall names a call on the record for the audit log.
type agreementCall struct {
	action identity.Action
	object string
}

// refuseAgreement writes the entry of a refused call and the answer.
func (h *Handler) refuseAgreement(
	w http.ResponseWriter, r *http.Request, p identity.Principal, call agreementCall, err error,
) {
	h.appendServerChange(r, p, serverChange{
		at: h.now(), action: call.action, object: call.object, outcome: audit.OutcomeDenied,
	})
	h.writeError(r.Context(), w, err)
}

// listSigningKeys serves GET /api/dustpan/v1/audit-signing-keys.
func (h *Handler) listSigningKeys(w http.ResponseWriter, r *http.Request, p identity.Principal, _ identity.Object) {
	ctx := r.Context()

	if err := h.authorizeAgreement(ctx, p, identity.ActionServerReadAudit); err != nil {
		h.refuseAgreement(
			w,
			r,
			p,
			agreementCall{action: identity.ActionServerReadAudit, object: "audit-signing-keys"},
			err,
		)

		return
	}

	rows, err := h.agreement.Store.ListSigningKeys(ctx)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	body := signingKeysResponse{SigningKeys: make([]signingKeyBody, 0, len(rows))}
	for _, row := range rows {
		body.SigningKeys = append(body.SigningKeys, signingKeyBody{
			ID: row.ID, PublicKey: row.PublicKey, RecordedAt: wireTime(row.RecordedAt), RecordedBy: row.RecordedBy,
		})
	}

	h.writeJSON(ctx, w, http.StatusOK, body)
}

// listBootstrapTokens serves GET /api/dustpan/v1/bootstrap-tokens.
func (h *Handler) listBootstrapTokens(
	w http.ResponseWriter, r *http.Request, p identity.Principal, _ identity.Object,
) {
	ctx := r.Context()

	if err := h.authorizeAgreement(ctx, p, identity.ActionServerReadSettings); err != nil {
		h.refuseAgreement(
			w,
			r,
			p,
			agreementCall{action: identity.ActionServerReadSettings, object: "bootstrap-tokens"},
			err,
		)

		return
	}

	rows, err := h.agreement.Store.ListBootstrapTokens(ctx)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	body := bootstrapTokensResponse{BootstrapTokens: make([]bootstrapTokenBody, 0, len(rows))}
	for _, row := range rows {
		body.BootstrapTokens = append(body.BootstrapTokens, bootstrapTokenBody{
			ID: row.ID, Subject: identity.StaticTokenSubject(row.Position),
			RecordedAt: wireTime(row.RecordedAt), RecordedBy: row.RecordedBy,
		})
	}

	h.writeJSON(ctx, w, http.StatusOK, body)
}

// deleteSigningKey serves DELETE /api/dustpan/v1/audit-signing-keys/{id}.
func (h *Handler) deleteSigningKey(w http.ResponseWriter, r *http.Request, p identity.Principal, _ identity.Object) {
	h.deleteAgreementRow(w, r, p, agreementDelete{
		action: identity.ActionServerManageAudit, object: "audit-signing-keys",
		valid: installation.ValidKeyID, run: h.deleteUnusedSigningKey,
	})
}

// deleteUnusedSigningKey deletes the row of a key that this server does not sign
// with.
func (h *Handler) deleteUnusedSigningKey(ctx context.Context, id string, e audit.Entry) error {
	if id == h.agreement.SigningKeyID {
		return errSigningKeyInUse
	}

	return h.agreement.Store.DeleteSigningKey(ctx, id, e)
}

// deleteBootstrapToken serves DELETE /api/dustpan/v1/bootstrap-tokens/{id}.
func (h *Handler) deleteBootstrapToken(
	w http.ResponseWriter, r *http.Request, p identity.Principal, _ identity.Object,
) {
	h.deleteAgreementRow(w, r, p, agreementDelete{
		action: identity.ActionServerManageSettings, object: "bootstrap-tokens",
		valid: installation.ValidRecordID, run: h.agreement.Store.DeleteBootstrapToken,
	})
}

// agreementDelete is the delete of one kind of row of the record.
type agreementDelete struct {
	agreementCall

	valid func(id string) error
	run   func(ctx context.Context, id string, e audit.Entry) error
}

// deleteAgreementRow deletes the row that the path names. The store writes the
// entry of the delete in the transaction of the delete. The request may carry
// the Idempotency-Key header.
func (h *Handler) deleteAgreementRow(
	w http.ResponseWriter, r *http.Request, p identity.Principal, del agreementDelete,
) {
	ctx := r.Context()

	if err := h.authorizeAgreement(ctx, p, del.action); err != nil {
		h.refuseAgreement(w, r, p, del.agreementCall, err)

		return
	}

	id := r.PathValue("id")

	// Defense in depth: the store validates the ID too; this check stays so
	// that a hostile ID never reaches the store or the audit entry.
	if err := del.valid(id); err != nil {
		h.writeError(ctx, w, err)

		return
	}

	// The authorization runs before the lookup of a key, so a caller who lost
	// the action gets no stored answer.
	h.keyed(w, r, p, keyedCall{
		objectID: "",
		build:    noContentAnswer,
		serve:    func(w http.ResponseWriter, r *http.Request) { h.runAgreementDelete(w, r, p, del, id) },
		required: false,
	})
}

// runAgreementDelete deletes the row of id, which deleteAgreementRow checked.
func (h *Handler) runAgreementDelete(
	w http.ResponseWriter, r *http.Request, p identity.Principal, del agreementDelete, id string,
) {
	ctx := r.Context()
	object := del.object + "/" + id

	entry := callerEntry(r, p, del.action)
	entry.At = h.now().UTC()
	entry.Namespace = audit.ServerScope
	entry.Kind = audit.KindChange
	entry.Outcome = audit.OutcomeSuccess
	entry.Object = object

	if err := del.run(ctx, id, entry); err != nil {
		h.appendServerChange(r, p, serverChange{
			at: h.now(), action: del.action, object: object, outcome: audit.OutcomeFailure,
		})
		h.writeError(ctx, w, err)

		return
	}

	w.WriteHeader(http.StatusNoContent)
}

// classifyAgreement maps the errors of the record: an ID that is not allowed
// answers 400, an ID without a row answers 404, and the key that this server
// signs with answers 409. The texts are fixed, so the ID of the request never
// reaches an answer.
func classifyAgreement(err error) (failure, bool) {
	if errors.Is(err, installation.ErrInvalidAgreement) {
		return failCoded(http.StatusBadRequest,
			"invalid ID: use an ID that the GET request of the same path lists", errcode.AgreementInvalidID), true
	}

	if errors.Is(err, installation.ErrSigningKeyNotFound) {
		return failCoded(http.StatusNotFound,
			"recorded signing key not found: GET "+signingKeysPath+" lists the IDs", errcode.AgreementNotFound), true
	}

	if errors.Is(err, errSigningKeyInUse) {
		return failCoded(http.StatusConflict,
			"this server signs with the key: start each instance with --audit-checkpoints=false and without "+
				"--audit-signing-key-file and --audit-verify-keys-file, then delete the key", errcode.AgreementKeyInUse), true
	}

	if errors.Is(err, installation.ErrTokenRecordNotFound) {
		return failCoded(http.StatusNotFound,
			"recorded bootstrap token not found: GET "+adminRecordsPath+" lists the IDs",
			errcode.AgreementNotFound), true
	}

	return fail(0, ""), false
}
