package pulumi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"time"

	"opendustpan.org/opendustpan/internal/api/faultlog"
	"opendustpan.org/opendustpan/internal/api/problem"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/stack"
)

const (
	// revealBodyLimit bounds one reveal request body on the wire. The body
	// holds one value path, so 8 KiB leaves ample room while a large body
	// cannot grow memory without bound.
	revealBodyLimit = 8 << 10
	// maxRevealPathLen caps the value path of one reveal request, in bytes.
	// The audit entry keeps the path, so a longer path is refused instead
	// of stored.
	maxRevealPathLen = 1024
	// noStoreValue is the Cache-Control of every reveal answer: a revealed
	// value never lands in a cache.
	noStoreValue = "no-store"
)

// revealRequest is the body of the reveal call: the value path of one masked
// secret.
type revealRequest struct {
	Path string `json:"path"`
}

// revealResponse answers the reveal call: the value path and the plain JSON
// value at that path.
type revealResponse struct {
	Path  string `json:"path"`
	Value any    `json:"value"`
}

// revealRoute returns the reveal call (ADR 41 decisions 4, 5 and 7): it
// decrypts the secret at one value path of one checkpoint version with the
// data key of the stack. The path must be in the masked set of that version,
// else the call answers 404, so a caller cannot probe paths. A stack with
// another secrets provider answers 409 with an error that names the
// provider. The call needs unit:read and unit:read-secrets, answers
// Cache-Control: no-store, and writes one audit entry of the kind reveal
// before it answers. If the append fails, the call answers no value: 503 when
// the store did not answer, else 500.
func (h *Handler) revealRoute() Route {
	return Route{
		Method:  http.MethodPost,
		Path:    "/api/stacks/{namespace}/{project}/{stack}/state/{version}/reveal",
		Scope:   ScopeAuthorized,
		Actions: []identity.Action{identity.ActionUnitRead, identity.ActionUnitReadSecrets},
		Resolve: resolveGetStack,
		Serve:   h.freshReveal(h.revealStateValue),
		Lease:   nil,
	}
}

// revealStateValue serves the reveal call. It sets Cache-Control: no-store
// before any other work, so every answer of the call, including the errors
// of the state and scope lookups below, carries it.
func (h *Handler) revealStateValue(
	w http.ResponseWriter, r *http.Request, p identity.Principal, obj identity.Object,
) {
	ctx := r.Context()

	w.Header().Set("Cache-Control", noStoreValue)

	path, ok := h.revealPath(w, r)
	if !ok {
		return
	}

	ref, sel, ok := h.stateTargetOf(w, r)
	if !ok {
		return
	}

	current, ok := h.stateCurrent(w, r, ref, sel)
	if !ok {
		return
	}

	cipher, _, err := stack.SecretCiphertextOf(ctx, current.Checkpoint.Deployment, path)
	entry := revealAudit{
		request:   r,
		principal: p,
		object:    obj,
		version:   current.VersionLabel(),
		path:      path,
		outcome:   audit.OutcomeSuccess,
	}

	if err != nil {
		// A path past the depth bound is a refused reveal of a secret path
		// shape, so it leaves an audit entry with no value.
		if errors.Is(err, stack.ErrStateBound) {
			entry.outcome = audit.OutcomeFailure
			if auditErr := h.appendRevealEntry(ctx, entry); auditErr != nil {
				h.writeNoStore(ctx, w, problem.AuditLost(auditErr))

				return
			}
		}

		// A path outside the masked set answers 404 with no audit entry
		// and no value, so a caller cannot probe paths.
		h.writeNoStore(ctx, w, err)

		return
	}

	if err := stack.CheckServiceSecrets(current.Checkpoint.Deployment); err != nil {
		entry.outcome = audit.OutcomeFailure
		if auditErr := h.appendRevealEntry(ctx, entry); auditErr != nil {
			h.writeNoStore(ctx, w, problem.AuditLost(auditErr))

			return
		}
		h.writeNoStore(ctx, w, err)

		return
	}

	h.answerReveal(w, r, entry, cipher)
}

// answerReveal decrypts cipher with the data key of the stack, writes the
// audit entry and answers the plain value. If the append fails, the call
// answers no value: 503 when the store did not answer, else 500.
func (h *Handler) answerReveal(
	w http.ResponseWriter, r *http.Request, entry revealAudit, cipher []byte,
) {
	ctx := r.Context()

	scope, ok := h.secretScope(w, r)
	if !ok {
		return
	}

	plain, err := h.secrets.Decrypt(ctx, scope, [][]byte{cipher})
	if err != nil {
		entry.outcome = audit.OutcomeFailure
		if auditErr := h.appendRevealEntry(ctx, entry); auditErr != nil {
			h.writeNoStore(ctx, w, problem.AuditLost(auditErr))

			return
		}
		h.logger.WarnContext(ctx, "reveal decrypt failed", slog.String("path", oneLine(entry.path)))

		// The store did not give the data key: an outage, not a ciphertext that
		// does not open.
		if errors.Is(err, namespace.ErrUnavailable) {
			h.writeNoStore(ctx, w, err)

			return
		}

		h.writeNoStore(ctx, w, fmt.Errorf("reveal %q: %w", entry.path, errRevealDecrypt))

		return
	}

	if auditErr := h.appendRevealEntry(ctx, entry); auditErr != nil {
		h.writeNoStore(ctx, w, problem.AuditLost(auditErr))

		return
	}

	h.logger.InfoContext(ctx, "reveal completed", slog.String("path", oneLine(entry.path)))

	w.Header().Set("Cache-Control", noStoreValue)
	h.writeJSON(ctx, w, http.StatusOK, revealResponse{Path: entry.path, Value: stack.PlainValue(plain[0])})
}

// errRevealDecrypt reports a ciphertext of the stored state that does not
// open. It carries no value, no key and no scope.
var errRevealDecrypt = errors.New("cannot reveal the value")

// errRevealPathTooLong reports a reveal value path over maxRevealPathLen
// bytes. The audit entry keeps the path, so the call is refused.
var errRevealPathTooLong = errors.New("reveal path over 1024 bytes")

// revealPath reads the value path of one reveal body. An empty path and an
// unreadable body answer 400; an oversized body answers 413. Every answer
// carries Cache-Control: no-store, so no reveal answer lands in a cache.
func (h *Handler) revealPath(w http.ResponseWriter, r *http.Request) (string, bool) {
	ctx := r.Context()

	// Set no-store before the gate writes: hold, largeReader, writeTooLarge
	// and writeInvalidBody answer without it, and the header must already be
	// set when they write.
	w.Header().Set("Cache-Control", noStoreValue)

	releaseHold, ok := h.hold(w, r, revealBodyLimit)
	if !ok {
		return "", false
	}

	defer releaseHold()

	counted, release, ok := h.largeReader(w, r, revealBodyLimit)
	if !ok {
		return "", false
	}

	defer release()

	body, err := io.ReadAll(counted)
	if err != nil {
		if isMaxBytes(err) {
			h.writeTooLarge(w, r, revealBodyLimit)
		} else {
			h.writeInvalidBody(ctx, w)
		}

		return "", false
	}

	if counted.n > revealBodyLimit {
		h.writeTooLarge(w, r, revealBodyLimit)

		return "", false
	}

	var req revealRequest
	if err := json.Unmarshal(body, &req); err != nil {
		h.writeInvalidBody(ctx, w)

		return "", false
	}

	if req.Path == "" {
		h.writeInvalidBody(ctx, w)

		return "", false
	}

	if len(req.Path) > maxRevealPathLen {
		h.writeError(ctx, w, errRevealPathTooLong)

		return "", false
	}

	return req.Path, true
}

// revealAudit holds what the audit entry of a reveal call records: the
// request, the caller, the unit, the version, the value path and the
// outcome.
type revealAudit struct {
	request   *http.Request
	principal identity.Principal
	object    identity.Object
	version   string
	path      string
	outcome   audit.Outcome
}

// appendRevealEntry writes one audit entry of the kind reveal with the action
// unit:read-secrets for a reveal call, before the server answers. A failed
// append writes a log line with no path and no value, and counts the failure. It
// returns the error of the append: the caller then answers no value.
func (h *Handler) appendRevealEntry(ctx context.Context, a revealAudit) error {
	ns, err := h.namespaces.Get(ctx, a.object.Namespace())
	if err != nil {
		h.failAudit(ctx)

		return err
	}

	entry := requestEntry(a.request, a.principal, a.object, auditDetail{
		at:         time.Now().UTC(),
		action:     string(identity.ActionUnitReadSecrets),
		version:    a.version,
		valuePath:  a.path,
		valueCount: nil,
		kind:       audit.KindReveal,
		outcome:    a.outcome,
	})

	if _, err := h.audit.Append(ctx, ns.Fence(), entry); err != nil {
		faultlog.LogFault(ctx, h.logger, "reveal audit append failed", faultlog.Cause(err), "reveal.audit")
		h.failAudit(ctx)

		return err
	}

	return nil
}

// writeNoStore answers err with Cache-Control: no-store, so no reveal
// answer, including an error, lands in a cache. It never writes a value: the
// error text carries no secret.
func (h *Handler) writeNoStore(ctx context.Context, w http.ResponseWriter, err error) {
	w.Header().Set("Cache-Control", noStoreValue)
	h.writeError(ctx, w, err)
}
