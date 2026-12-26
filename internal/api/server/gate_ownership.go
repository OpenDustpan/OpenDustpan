package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"

	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/internal/sessionauth"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/idempotency"
	"opendustpan.org/opendustpan/pkg/identity"
)

// OwnershipObjects is the part of GateConfig for the ownership rules of a scope.
type OwnershipObjects interface {
	// OwnershipRules returns the ownership rules stored at scope, ordered by ID.
	OwnershipRules(ctx context.Context, scope gate.Scope) ([]gate.OwnershipRule, error)
	// OwnershipRule returns one ownership rule of scope, or gate.ErrNotFound.
	OwnershipRule(ctx context.Context, scope gate.Scope, id gate.ID) (gate.OwnershipRule, error)
	// PutOwnershipRule checks and stores r, and returns it with its new version.
	// It returns gate.ErrFreshRequired for a write that needs a fresh
	// authentication that ctx does not have.
	PutOwnershipRule(ctx context.Context, r gate.OwnershipRule, prev int64, e audit.Entry) (gate.OwnershipRule, error)
	// DeleteOwnershipRule removes the ownership rule ref at its version.
	DeleteOwnershipRule(ctx context.Context, ref gate.ObjectRef, e audit.Entry) error
}

// tagOwnershipRules is the tag of the operations of the ownership rules.
const tagOwnershipRules = "ownership-rules"

// errOwnershipVersionRequired is the answer of a write that names no version of
// an ownership rule that exists.
var errOwnershipVersionRequired = &codedError{
	status: http.StatusPreconditionRequired, code: errcode.RequestPreconditionRequired, args: nil,
	message: `the ownership rule exists: send If-Match with the ETag of the last read, for example "1"`,
}

// ownershipEntryBody is one entry of the when of an ownership rule on the wire.
type ownershipEntryBody struct {
	If     string `json:"if"`
	Result string `json:"result"`
}

// ownershipRuleBody is an ownership rule on the wire. ID and Version are set on
// an answer: the path names the ID, and the If-Match header carries the expected
// version. A request with no mode makes a rule in evaluate mode.
//
// Contract: never remove or rename these fields. The console reads only this
// API, and it updates on its own schedule.
type ownershipRuleBody struct {
	ID               string               `json:"id,omitempty"`
	Mode             string               `json:"mode"`
	Paths            []string             `json:"paths"`
	When             []ownershipEntryBody `json:"when"`
	Approvers        approversBody        `json:"approvers"`
	Count            int                  `json:"count"`
	FreshAuthSeconds *int                 `json:"freshAuthSeconds"`
	// FreshAuthEnforced is false when the installation setting freshAuthEnabled
	// is off: the stored window stays, and no approval asks for it. It is set
	// on an answer and ignored on a request.
	FreshAuthEnforced bool  `json:"enforced"`
	Version           int64 `json:"version,omitempty"`
}

// ownershipRuleRequest is ownershipRuleBody with the text of when, so that a
// when of the wrong form gets the answer of an invalid rule and not the one of a
// body that is not JSON.
type ownershipRuleRequest struct {
	ownershipRuleBody

	When json.RawMessage `json:"when"`
}

// ownershipRuleListBody is the answer of the list route of the ownership rules.
type ownershipRuleListBody struct {
	OwnershipRules []ownershipRuleBody `json:"ownershipRules"`
	// NextPageToken is empty on the last page.
	NextPageToken string `json:"nextPageToken"`
}

// ownershipRuleOf returns the wire form of r. enforced says if the installation
// asks for a fresh authentication.
func ownershipRuleOf(r gate.OwnershipRule, enforced bool) ownershipRuleBody {
	when := make([]ownershipEntryBody, 0, len(r.When))
	for _, e := range r.When {
		when = append(when, ownershipEntryBody{If: e.If, Result: string(e.Result)})
	}

	window := freshBody(r.FreshAuth)

	return ownershipRuleBody{
		ID: string(r.ID), Mode: string(r.Mode), Paths: nonNil(r.Paths), When: when,
		Approvers: approversOf(r.Approvers), Count: r.Count, FreshAuthSeconds: window,
		FreshAuthEnforced: enforced && window != nil, Version: r.Version,
	}
}

// ownershipEntries reads the text of when: a list of entries, each with if and
// result. A missing when and null give no entry.
func ownershipEntries(raw json.RawMessage) ([]gate.OwnershipEntry, error) {
	if len(raw) == 0 {
		return nil, nil
	}

	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()

	var bodies []ownershipEntryBody
	if err := dec.Decode(&bodies); err != nil {
		return nil, fmt.Errorf("%w: when is not a list of entries with if and result", gate.ErrInvalid)
	}

	// Defense in depth: the raw text comes from a full decode of the body, so it
	// holds one value; this check does not rely on that decode.
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("%w: when holds more than one value", gate.ErrInvalid)
	}

	out := make([]gate.OwnershipEntry, 0, len(bodies))
	for _, b := range bodies {
		out = append(out, gate.OwnershipEntry{If: b.If, Result: gate.OwnershipResult(b.Result)})
	}

	return out, nil
}

// domain returns the ownership rule id of scope that in asks for.
func (in *ownershipRuleRequest) domain(scope gate.Scope, id gate.ID) (gate.OwnershipRule, error) {
	if err := in.Approvers.refuseHiddenUsers(); err != nil {
		return gate.OwnershipRule{}, err
	}

	fresh, err := freshOf(in.FreshAuthSeconds)
	if err != nil {
		return gate.OwnershipRule{}, err
	}

	when, err := ownershipEntries(in.When)
	if err != nil {
		return gate.OwnershipRule{}, err
	}

	mode := gate.Mode(in.Mode)
	if mode == "" {
		mode = gate.ModeEvaluate
	}

	return gate.OwnershipRule{
		Scope: scope, ID: id, Version: 0, Mode: mode, Paths: in.Paths, When: when,
		Approvers: in.Approvers.domain(), Count: in.Count, FreshAuth: fresh, Reads: nil,
	}, nil
}

// listOwnershipRules serves GET {scope}/ownership-rules. It lists the rules
// stored at the scope, not those of a wider scope, ordered by ID, one page at a
// time.
func (h *Handler) listOwnershipRules(
	w http.ResponseWriter, r *http.Request, _ identity.Principal, obj identity.Object,
) {
	h.serveObjectList(w, r, obj, func(ctx context.Context, scope gate.Scope) (any, error) {
		page, err := ownershipPageOf(r, scope)
		if err != nil {
			return nil, err
		}

		rules, err := h.gates.OwnershipRules(ctx, scope)
		if err != nil {
			return nil, err
		}

		rules, next, err := page.of(rules, scope)
		if err != nil {
			return nil, err
		}

		enforced := h.freshRequired(ctx)
		out := ownershipRuleListBody{OwnershipRules: make([]ownershipRuleBody, 0, len(rules)), NextPageToken: next}

		for i := range rules {
			out.OwnershipRules = append(out.OwnershipRules, ownershipRuleOf(rules[i], enforced))
		}

		return out, nil
	})
}

// readOwnershipRule serves GET {scope}/ownership-rules/{id}.
func (h *Handler) readOwnershipRule(
	w http.ResponseWriter, r *http.Request, _ identity.Principal, obj identity.Object,
) {
	ctx := r.Context()

	scope, id, err := h.gateObjectKey(r, obj)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	rule, err := h.gates.OwnershipRule(ctx, scope, id)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	w.Header().Set("ETag", etag(rule.Version))
	h.writeJSON(ctx, w, http.StatusOK, ownershipRuleOf(rule, h.freshRequired(ctx)))
}

// writeOwnershipRule serves PUT {scope}/ownership-rules/{id}. It answers 200
// with the stored rule. A new rule takes no If-Match, the version 0, or
// If-None-Match: *. A replace needs the version that it replaces.
func (h *Handler) writeOwnershipRule(
	w http.ResponseWriter, r *http.Request, p identity.Principal, obj identity.Object,
) {
	h.noteOwnershipRule(r, obj)

	// The answer is made in the transaction of the write, so the setting is read
	// before it.
	enforced := h.freshRequired(r.Context())

	h.keyed(w, r, p, keyedCall{
		build: func(result any) (idempotency.Answer, error) {
			stored, ok := result.(gate.OwnershipRule)
			if !ok {
				return idempotency.Answer{}, errOwnershipResult
			}

			return ownershipAnswer(stored, enforced)
		},
		serve: func(w http.ResponseWriter, r *http.Request) {
			stored, err := h.putOwnershipRule(w, r, p, obj)
			if err != nil {
				h.refuseOwnership(w, r, obj, err)

				return
			}

			answer, err := ownershipAnswer(stored, enforced)
			if err != nil {
				h.writeError(r.Context(), w, err)

				return
			}

			writeAnswer(w, answer)
		},
		required: false,
	})
}

// errOwnershipResult reports a store that passed no ownership rule for the
// answer of a set.
var errOwnershipResult = errors.New("the store passed no ownership rule for the answer")

// ownershipAnswer makes the answer of a set. The stored answer of a keyed
// request and the sent answer both come from it.
func ownershipAnswer(stored gate.OwnershipRule, enforced bool) (idempotency.Answer, error) {
	return jsonAnswer(http.StatusOK, stored.Version, ownershipRuleOf(stored, enforced), "")
}

// putOwnershipRule reads, checks and stores the rule of the request r.
func (h *Handler) putOwnershipRule(
	w http.ResponseWriter, r *http.Request, p identity.Principal, obj identity.Object,
) (gate.OwnershipRule, error) {
	ctx := r.Context()

	rule, err := h.ownershipRuleOfRequest(w, r, obj)
	if err != nil {
		return gate.OwnershipRule{}, err
	}

	want, sent, err := strictVersion(r)
	if err != nil {
		return gate.OwnershipRule{}, err
	}

	if stepOfRequest(rule, want.prev) {
		if stepErr := requireFresh(r); stepErr != nil {
			return gate.OwnershipRule{}, stepErr
		}
	}

	stored, err := h.gates.PutOwnershipRule(withStepCheck(ctx, r), rule, want.prev, gateEntry(r, p, obj))

	switch {
	case err == nil:
		return stored, nil
	case !sent && errors.Is(err, gate.ErrConflict):
		return gate.OwnershipRule{}, errOwnershipVersionRequired
	case errors.Is(err, gate.ErrApprovers):
		return gate.OwnershipRule{}, h.approversAnswer(ctx, p, rule.Approvers, err)
	default:
		return gate.OwnershipRule{}, want.failure(err)
	}
}

// ownershipRuleOfRequest returns the rule that the path and the body of r ask
// for. The path is checked before the body.
func (h *Handler) ownershipRuleOfRequest(
	w http.ResponseWriter, r *http.Request, obj identity.Object,
) (gate.OwnershipRule, error) {
	scope, id, err := h.gateObjectKey(r, obj)
	if err != nil {
		return gate.OwnershipRule{}, err
	}

	var in ownershipRuleRequest

	err = decodeGateBody(w, r, &in)
	if err != nil {
		return gate.OwnershipRule{}, err
	}

	if in.ID != "" {
		return gate.OwnershipRule{}, errInvalidBody
	}

	return in.domain(scope, id)
}

// withStepCheck returns ctx, the context of r, with the step check of the handler. The
// service runs it for a write that needs a fresh authentication, so it also
// refuses a recent sign-in of a kind that is not a fresh step.
func withStepCheck(ctx context.Context, r *http.Request) context.Context {
	return sessionauth.WithStepCheck(ctx, func() error { return requireFresh(r) })
}

// stepOfRequest reports whether the request alone shows that the write of rule
// over the version prev needs a fresh authentication: a new rule with an auto
// entry, or a change that ends in enforce mode.
//
// Defense in depth: the service compares the write with the stored rule and
// refuses each write that needs the step, these two too. This check does not
// rely on the service.
func stepOfRequest(rule gate.OwnershipRule, prev int64) bool {
	if prev != 0 {
		return rule.Mode != gate.ModeEvaluate
	}

	for _, e := range rule.When {
		if e.Result == gate.ResultAuto {
			return true
		}
	}

	return false
}

// removeOwnershipRule serves DELETE {scope}/ownership-rules/{id}. It answers
// 204. It needs the version that it deletes and a fresh authentication.
func (h *Handler) removeOwnershipRule(
	w http.ResponseWriter, r *http.Request, p identity.Principal, obj identity.Object,
) {
	h.noteOwnershipRule(r, obj)

	h.keyed(w, r, p, keyedCall{
		build: noContentAnswer,
		serve: func(w http.ResponseWriter, r *http.Request) {
			if err := h.deleteOwnershipRule(r, p, obj); err != nil {
				h.refuseOwnership(w, r, obj, err)

				return
			}

			w.WriteHeader(http.StatusNoContent)
		},
		required: false,
	})
}

// deleteOwnershipRule deletes the rule of the request r.
func (h *Handler) deleteOwnershipRule(r *http.Request, p identity.Principal, obj identity.Object) error {
	ctx := r.Context()

	scope, id, err := h.gateObjectKey(r, obj)
	if err != nil {
		return err
	}

	version, sent, err := ifMatch(r)
	if err != nil {
		return err
	}

	// Defense in depth: the service asks for the step too. This check does not
	// rely on it.
	err = requireFresh(r)
	if err != nil {
		return err
	}

	if !sent {
		// The read tells a missing rule from a missing header.
		if _, err = h.gates.OwnershipRule(ctx, scope, id); err != nil {
			return err
		}

		return errOwnershipVersionRequired
	}

	return h.gates.DeleteOwnershipRule(
		withStepCheck(ctx, r),
		gate.ObjectRef{Scope: scope, ID: id, Version: version},
		gateEntry(r, p, obj),
	)
}

// refuseOwnership answers err, and gives the audit entry of the refusal the
// cause. A refusal of the service for a missing step answers as the check of the
// handler does, with the path of a new sign-in for a session.
func (h *Handler) refuseOwnership(w http.ResponseWriter, r *http.Request, obj identity.Object, err error) {
	ctx := r.Context()

	if errors.Is(err, gate.ErrFreshRequired) {
		err = errFreshStepRequired

		if stepErr := requireFresh(r); stepErr != nil {
			err = stepErr
		}
	}

	if errors.Is(err, gate.ErrInvalid) {
		noteGateRefusalDetail(ctx, h.ownershipRuleName(r, obj)+": "+err.Error())
	}

	h.writeError(ctx, w, err)
}

// noteOwnershipRule names the rule of the request r in the audit entry of a
// refusal. It runs before the check of the Idempotency-Key, so the entry of a
// refused key names the rule too.
func (h *Handler) noteOwnershipRule(r *http.Request, obj identity.Object) {
	noteGateRefusalDetail(r.Context(), h.ownershipRuleName(r, obj))
}

// ownershipRuleName returns the text that names the rule of the request r. Two
// scopes can hold a rule with one ID, so it holds the scope too.
func (h *Handler) ownershipRuleName(r *http.Request, obj identity.Object) string {
	name := r.PathValue("id")
	if scope, id, err := h.gateObjectKey(r, obj); err == nil {
		name = gate.PolicyID{Scope: scope, ID: id}.String()
	}

	return "ownership rule " + name
}
