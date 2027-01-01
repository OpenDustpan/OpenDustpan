package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"opendustpan.org/opendustpan/internal/api/apidesc"
	"opendustpan.org/opendustpan/internal/api/approvalinfo"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/idempotency"
	"opendustpan.org/opendustpan/pkg/identity"
)

// GateConfig is the gate configuration that the installation API serves:
// the gates, the access limits, the approval defaults, the approval rules, the
// path sets and the ownership rules of a scope. gate.ConfigService is the implementation. It is defined here,
// in the package that consumes it.
type GateConfig interface {
	ApprovalConfig
	GateObjects
	AccessLimitObjects
	PathSetObjects
	OwnershipObjects

	// Expect returns scope with the stable ID of the collection or the unit that has
	// its name now. A write at the result fails when another object has the name. It
	// returns scope unchanged for another level and for a name that no object has.
	Expect(ctx context.Context, scope gate.Scope) (gate.Scope, error)
}

// ApprovalConfig is the part of GateConfig for the approval defaults and the
// approval rules of a namespace.
type ApprovalConfig interface {
	// ApprovalDefault returns the approval default of scope, gate.ErrNotFound when scope sets none, or
	// namespace.ErrNotFound for a namespace that does not exist.
	ApprovalDefault(ctx context.Context, scope gate.Scope) (gate.ApprovalDefault, error)
	// PutApprovalDefault stores d, and returns it with its new version.
	PutApprovalDefault(
		ctx context.Context,
		d gate.ApprovalDefault,
		prev int64,
		e audit.Entry,
	) (gate.ApprovalDefault, error)
	// DeleteApprovalDefault removes the approval default of scope at version prev.
	DeleteApprovalDefault(ctx context.Context, scope gate.Scope, prev int64, e audit.Entry) error
	// ApprovalRules returns the approval rules stored at scope, ordered by ID, or namespace.ErrNotFound for a
	// namespace that does not exist.
	ApprovalRules(ctx context.Context, scope gate.Scope) ([]gate.ApprovalRule, error)
	// ApprovalRule returns one approval rule of scope, gate.ErrNotFound when scope holds no such rule, or
	// namespace.ErrNotFound for a namespace that does not exist.
	ApprovalRule(ctx context.Context, scope gate.Scope, id gate.ID) (gate.ApprovalRule, error)
	// PutApprovalRule stores r, and returns it with its new version.
	PutApprovalRule(ctx context.Context, r gate.ApprovalRule, prev int64, e audit.Entry) (gate.ApprovalRule, error)
	// DeleteApprovalRule removes the approval rule ref at its version.
	DeleteApprovalRule(ctx context.Context, ref gate.ObjectRef, e audit.Entry) error
}

// GateObjects is the part of GateConfig for the gates of a scope.
type GateObjects interface {
	// Gates returns the gates stored at scope, ordered by ID.
	Gates(ctx context.Context, scope gate.Scope) ([]gate.Gate, error)
	// Gate returns one gate of scope, or gate.ErrNotFound.
	Gate(ctx context.Context, scope gate.Scope, id gate.ID) (gate.Gate, error)
	// PutGate checks and stores g, and returns it with its new version.
	// reason is the reason of a change that makes a final gate weaker.
	PutGate(ctx context.Context, g gate.Gate, prev int64, reason string, e audit.Entry) (gate.Gate, error)
	// GateWarnings returns what the author of g must know: the facts without which a
	// deny or an approval gate cannot match.
	GateWarnings(ctx context.Context, g gate.Gate) ([]string, error)
	// DeleteGate removes the gate ref at its version.
	DeleteGate(ctx context.Context, ref gate.ObjectRef, reason string, e audit.Entry) error
}

// AccessLimitObjects is the part of GateConfig for the access limits of a scope.
type AccessLimitObjects interface {
	// AccessLimits returns the access limits stored at scope, ordered by ID.
	AccessLimits(ctx context.Context, scope gate.Scope) ([]gate.AccessLimit, error)
	// AccessLimit returns one access limit of scope, or gate.ErrNotFound.
	AccessLimit(ctx context.Context, scope gate.Scope, id gate.ID) (gate.AccessLimit, error)
	// PutAccessLimit checks and stores l, and returns it with its new version.
	PutAccessLimit(
		ctx context.Context, l gate.AccessLimit, prev int64, caller identity.Principal, e audit.Entry,
	) (gate.AccessLimit, error)
	// DeleteAccessLimit removes the access limit ref at its version.
	DeleteAccessLimit(ctx context.Context, ref gate.ObjectRef, e audit.Entry) error
}

// maxGateConfigBodyBytes bounds the body of an approval default or an
// approval rule. The approver lists are small, so this is ample.
const maxGateConfigBodyBytes = 64 * 1024

// The answers of the gate configuration routes.
const (
	gateConfigNotFoundMsg = "no such gate, access limit, approval rule, approval default, path set or ownership rule"
	// gateUnitNotFoundMsg is the answer to a write for a name that no live
	// stack or workspace has in the namespace.
	gateUnitNotFoundMsg = "no stack or workspace has this name in the namespace: create it first"
)

// errIfMatchInvalid answers an If-Match header that is not one version in
// quotes. The header is part of the request, so the answer has its own code.
var errIfMatchInvalid = &codedError{
	status: http.StatusBadRequest, code: errcode.RequestIfMatchInvalid, args: nil,
	message: `If-Match must be one stored version in quotes, for example "1"`,
}

// errIfNoneMatchInvalid answers an If-None-Match header that is not *, and a
// request with both preconditions.
var errIfNoneMatchInvalid = &codedError{
	status: http.StatusBadRequest, code: errcode.RequestIfNoneMatchInvalid, args: nil,
	message: "If-None-Match must be *, and a request must not have If-Match too",
}

// errGateObjectExists answers a create-only write of an object that exists.
var errGateObjectExists = &codedError{
	status: http.StatusPreconditionFailed, code: errcode.GateObjectExists, args: nil,
	message: "the object exists, and If-None-Match: * only makes a new one: read it, " +
		"or repeat the request with If-Match to replace it",
}

// approversBody is the approvers of a default or a rule on the wire.
//
// Contract: never remove or rename these fields. The console reads only this
// API, and it updates on its own schedule.
type approversBody struct {
	Groups     []string `json:"groups"`
	Users      []string `json:"users"`
	UnitOwners bool     `json:"unitOwners"`
	// MachineIDs holds the stable principal IDs of the service principals and
	// the persons that may approve a job with an access token.
	MachineIDs []string `json:"machineIds,omitempty"`
	// HumansOnly keeps access tokens out of this requirement, even for a principal in MachineIDs.
	HumansOnly bool `json:"humansOnly,omitempty"`
	// MachineEligibility describes the named IDs in order. The server sets it.
	MachineEligibility *approvalinfo.MachineEligibility `json:"machineEligibility,omitempty"`
}

// approvalDefaultBody is an approval default on the wire. Version is set on
// an answer and ignored on a request: the If-Match header carries the
// expected version.
type approvalDefaultBody struct {
	Count            int           `json:"count"`
	Approvers        approversBody `json:"approvers"`
	FreshAuthSeconds *int          `json:"freshAuthSeconds"`
	// FreshAuthEnforced is false when the installation setting freshAuthEnabled
	// is off: the stored window stays, and no approval asks for it. It is set
	// on an answer and ignored on a request.
	FreshAuthEnforced bool  `json:"enforced"`
	Version           int64 `json:"version,omitempty"`
}

// approvalRuleBody is an approval rule on the wire.
type approvalRuleBody struct {
	ID               string        `json:"id,omitempty"`
	Count            int           `json:"count"`
	Approvers        approversBody `json:"approvers"`
	AuthorMayApprove bool          `json:"authorMayApprove"`
	FreshAuthSeconds *int          `json:"freshAuthSeconds"`
	// FreshAuthEnforced is false when the installation setting freshAuthEnabled
	// is off: the stored window stays, and no approval asks for it. It is set
	// on an answer and ignored on a request.
	FreshAuthEnforced bool   `json:"enforced"`
	TimeoutSeconds    *int64 `json:"timeoutSeconds"`
	Version           int64  `json:"version,omitempty"`
}

// approvalRuleListBody is the answer of the list route.
type approvalRuleListBody struct {
	Rules []approvalRuleBody `json:"rules"`
}

func (b approversBody) domain() gate.Approvers {
	return gate.Approvers{
		Groups:     nonNil(b.Groups),
		GroupIDs:   nil,
		Users:      nonNil(b.Users),
		UnitOwners: b.UnitOwners,
		UserIDs:    nil,
		MachineIDs: nonNil(b.MachineIDs), HumansOnly: b.HumansOnly,
	}
}

// errHiddenApprover reports an approver user name with a hidden character.
// classifyGateConfig maps it to the answer of an invalid approver user name,
// the same one that the gate domain gives.
var errHiddenApprover = errors.New("invalid approver user name")

// refuseHiddenUsers returns an error that wraps errHiddenApprover for an
// approver user name with a hidden character.
func (b approversBody) refuseHiddenUsers() error {
	for _, u := range b.Users {
		if r, found := ident.FirstHidden(u); found {
			return fmt.Errorf("%w: the name holds the control, format or separator character %U",
				errHiddenApprover, r)
		}
	}

	return nil
}

func approversOf(a gate.Approvers, count int, window bool) approversBody {
	conditions := approvalinfo.Conditions{HumansOnly: a.HumansOnly, Window: window, StarterID: "", DestroyStep: false}

	return approversBody{
		Groups:             nonNil(a.Groups),
		Users:              nonNil(a.Users),
		UnitOwners:         a.UnitOwners,
		MachineIDs:         a.MachineIDs,
		HumansOnly:         a.HumansOnly,
		MachineEligibility: conditions.Describe(a.MachineIDs, count),
	}
}

// nonNil returns s, or an empty list for nil, so the JSON form is [] and never null.
func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}

	return s
}

// freshOf reads the optional fresh authentication window of a request.
func freshOf(seconds *int) (gate.FreshAuth, error) {
	if seconds == nil {
		return gate.NoFreshAuth(), nil
	}

	return gate.ParseFreshAuth(*seconds)
}

// freshBody returns the wire form of f: null for none, else the seconds.
func freshBody(f gate.FreshAuth) *int {
	if !f.Set {
		return nil
	}

	seconds := f.Seconds

	return &seconds
}

// approvalDefaultOf returns the wire form of d. enforced is the answer of the
// fresh step policy for the request. A null window is never enforced, so
// enforced is false for it whatever the policy says.
func approvalDefaultOf(d gate.ApprovalDefault, enforced bool) approvalDefaultBody {
	window := freshBody(d.FreshAuth)

	return approvalDefaultBody{
		Count: d.Count, Approvers: approversOf(d.Approvers, d.Count, window != nil), FreshAuthSeconds: window,
		FreshAuthEnforced: enforced && window != nil, Version: d.Version,
	}
}

// approvalRuleOf returns the wire form of r. enforced is the answer of the
// fresh step policy for the request. A null window is never enforced, so
// enforced is false for it whatever the policy says.
func approvalRuleOf(r gate.ApprovalRule, enforced bool) approvalRuleBody {
	var timeout *int64

	if r.Timeout != 0 {
		seconds := int64(r.Timeout / time.Second)
		timeout = &seconds
	}

	window := freshBody(r.FreshAuth)

	return approvalRuleBody{
		ID: string(r.ID), Count: r.Count, Approvers: approversOf(r.Approvers, r.Count, window != nil),
		AuthorMayApprove: r.AuthorMayApprove, FreshAuthSeconds: window,
		FreshAuthEnforced: enforced && window != nil, TimeoutSeconds: timeout, Version: r.Version,
	}
}

// decodeGateBody reads one JSON object from r into v. It refuses an unknown
// field, trailing data, and a body above maxGateConfigBodyBytes.
func decodeGateBody(w http.ResponseWriter, r *http.Request, v any) error {
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxGateConfigBodyBytes))
	if err != nil {
		return errInvalidBody
	}

	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()

	if err := dec.Decode(v); err != nil {
		return errInvalidBody
	}

	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return errInvalidBody
	}

	return nil
}

// ifMatch returns the version of the If-Match header, and whether the
// request sent one. The header holds one quoted version, as the ETag of a
// read gives it. A value that is not one version is errIfMatchInvalid.
func ifMatch(r *http.Request) (int64, bool, error) {
	raw := apidesc.Header(r, "If-Match")
	if raw == "" {
		return 0, false, nil
	}

	v, err := strconv.ParseInt(strings.Trim(raw, `"`), 10, 64)
	if err != nil || v < 1 {
		return 0, false, errIfMatchInvalid
	}

	return v, true, nil
}

// createOnly reports whether the request has the header If-None-Match: *, which
// makes an object and never replaces one. Each other value, a second value and
// an If-Match beside it are errIfNoneMatchInvalid: a precondition that the
// server does not understand must never be ignored.
func createOnly(r *http.Request) (bool, error) {
	values := apidesc.HeaderValues(r, "If-None-Match")
	if len(values) == 0 {
		return false, nil
	}

	if len(values) > 1 || values[0] != "*" || len(apidesc.HeaderValues(r, "If-Match")) > 0 {
		return false, errIfNoneMatchInvalid
	}

	return true, nil
}

func etag(version int64) string {
	return `"` + strconv.FormatInt(version, 10) + `"`
}

// gateEntry returns the audit entry of the caller p for a gate configuration
// write at obj. The service sets the namespace, the time, the object and the
// action. The seed action is the manage action of the level of obj, so that an
// installation route never carries a namespace action.
func gateEntry(r *http.Request, p identity.Principal, obj identity.Object) audit.Entry {
	action := identity.ActionNamespaceManageGates
	if obj.IsServer() {
		action = identity.ActionInstallationManageGates
	}

	entry := callerEntry(r, p, action)
	entry.Kind = audit.KindChange
	entry.Outcome = audit.OutcomeSuccess

	return entry
}

// gateConfigRoutes returns the rows of the gates, the access limits, the
// approval rules and the approval defaults of a namespace, of one of its
// collections and of one of its units, and the rows of the gates, the access
// limits and the approval rules of the installation. Nil GateConfig means the
// store keeps no gate configuration: no route is mounted. A read of a
// namespace scope needs namespace:read-gates and a write needs
// namespace:manage-gates, both on the namespace of the path. A read of the
// installation needs installation:read-gates and a write needs
// installation:manage-gates, both on the installation. While
// freshAuthEnabled is on, a write also needs a fresh sign-in of a console
// session, except the install of a starter pack.
func (h *Handler) gateConfigRoutes() []Route {
	if h.gates == nil {
		return nil
	}

	return append(h.gateObjectRoutes(), h.gatePackRoutes()...)
}

// readApprovalDefault serves GET {scope}/approval-default.
// The scope is one row of gateObjectScopes: a namespace, one of its collections,
// one of its units. The installation holds no approval default.
func (h *Handler) readApprovalDefault(
	w http.ResponseWriter, r *http.Request, _ identity.Principal, obj identity.Object,
) {
	ctx := r.Context()

	scope, err := gateScopeOf(r, obj)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	d, err := h.gates.ApprovalDefault(ctx, scope)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	w.Header().Set("ETag", etag(d.Version))
	h.writeJSON(ctx, w, http.StatusOK, approvalDefaultOf(d, h.freshRequired(ctx)))
}

// writeApprovalDefault serves PUT {scope}/approval-default.
// The scope is one row of gateObjectScopes: a namespace, one of its collections,
// one of its units. The installation holds no approval default.
// It answers 200 with the stored default. With If-Match, the write
// replaces that version only. Without it, the write replaces the stored
// default, or creates it.
func (h *Handler) writeApprovalDefault(
	w http.ResponseWriter, r *http.Request, p identity.Principal, obj identity.Object,
) {
	serveGateSet(h, w, r, p, gateSet[gate.ApprovalDefault]{
		object: obj,
		put: func(w http.ResponseWriter, r *http.Request) (gate.ApprovalDefault, error) {
			return h.putApprovalDefault(w, r, p, obj)
		},
		answer: approvalDefaultAnswer(h.freshRequired(r.Context())),
		refuse: h.refuseGate,
	})
}

// putApprovalDefault reads, checks and stores the approval default of the request r.
func (h *Handler) putApprovalDefault(
	w http.ResponseWriter, r *http.Request, p identity.Principal, obj identity.Object,
) (gate.ApprovalDefault, error) {
	ctx := r.Context()

	scope, err := gateScopeOf(r, obj)
	if err != nil {
		return gate.ApprovalDefault{}, err
	}

	var in approvalDefaultBody
	if decodeErr := decodeGateBody(w, r, &in); decodeErr != nil {
		return gate.ApprovalDefault{}, decodeErr
	}

	if hiddenErr := in.Approvers.refuseHiddenUsers(); hiddenErr != nil {
		return gate.ApprovalDefault{}, hiddenErr
	}

	fresh, err := freshOf(in.FreshAuthSeconds)
	if err != nil {
		return gate.ApprovalDefault{}, err
	}

	want, err := h.expectedVersion(r, func() (int64, error) {
		d, getErr := h.gates.ApprovalDefault(ctx, scope)

		return d.Version, getErr
	})
	if err != nil {
		return gate.ApprovalDefault{}, err
	}

	d := gate.ApprovalDefault{
		Scope: scope, Version: 0, Count: in.Count, FreshAuth: fresh, Approvers: in.Approvers.domain(),
		Unless: "", Reads: nil,
	}

	stored, err := h.gates.PutApprovalDefault(ctx, d, want.prev, gateEntry(r, p, obj))
	if err != nil {
		return gate.ApprovalDefault{}, h.approversAnswer(ctx, p, d.Approvers, want.failure(err))
	}

	return stored, nil
}

// removeApprovalDefault serves DELETE {scope}/approval-default.
// The scope is one row of gateObjectScopes: a namespace, one of its collections,
// one of its units. The installation holds no approval default.
// It answers 204, also when the namespace sets no default. With If-Match, it
// removes that version only. A namespace that does not exist answers 404.
func (h *Handler) removeApprovalDefault(
	w http.ResponseWriter, r *http.Request, p identity.Principal, obj identity.Object,
) {
	h.serveGateRemove(w, r, p, gateRemove{
		object: obj, refuse: h.refuseGate,
		remove: func(r *http.Request) error { return h.deleteApprovalDefault(r, p, obj) },
	})
}

// deleteApprovalDefault deletes the approval default of the scope of the request r.
func (h *Handler) deleteApprovalDefault(
	r *http.Request, p identity.Principal, obj identity.Object,
) error {
	ctx := r.Context()

	scope, err := gateScopeOf(r, obj)
	if err != nil {
		return err
	}

	prev, err := h.existingVersion(r, func() (int64, error) {
		d, getErr := h.gates.ApprovalDefault(ctx, scope)

		return d.Version, getErr
	})
	if errors.Is(err, gate.ErrNotFound) {
		idempotency.NothingToWrite(ctx)

		return nil
	}

	if err != nil {
		return err
	}

	err = h.gates.DeleteApprovalDefault(ctx, scope, prev, gateEntry(r, p, obj))
	// Another collection or unit took the name after the server read the ID. The
	// new object can hold a default, so the goal of the request does not hold.
	if errors.Is(err, gate.ErrCollectionNotFound) ||
		(scope.ExpectedID() != "" && errors.Is(err, gate.ErrUnitNotFound)) {
		return err
	}

	if errors.Is(err, gate.ErrNotFound) {
		// The default went away between the read and the delete. The goal of
		// the request holds, so the answer is the same as for no default.
		idempotency.NothingToWrite(ctx)

		return nil
	}

	if err != nil {
		return err
	}

	return nil
}

// listApprovalRules serves GET {scope}/approval-rules.
// The scope is one row of gateObjectScopes: a namespace, one of its collections,
// one of its units, or the installation.
// It lists the rules stored at the namespace, not the rules of a wider scope.
func (h *Handler) listApprovalRules(
	w http.ResponseWriter, r *http.Request, _ identity.Principal, obj identity.Object,
) {
	ctx := r.Context()

	scope, err := gateScopeOf(r, obj)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	rules, err := h.gates.ApprovalRules(ctx, scope)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	enforced := h.freshRequired(ctx)
	out := approvalRuleListBody{Rules: make([]approvalRuleBody, 0, len(rules))}

	for i := range rules {
		out.Rules = append(out.Rules, approvalRuleOf(rules[i], enforced))
	}

	h.writeJSON(ctx, w, http.StatusOK, out)
}

// ruleIDOf reads the rule ID of the path. An ID that does not match the grammar
// answers 422.
func ruleIDOf(r *http.Request) (gate.ID, error) {
	return gate.ParseRuleID(r.PathValue("id"))
}

// ruleKey reads the scope and the rule ID of the path. The scope is checked
// before the ID, and both before any store call.
func (h *Handler) ruleKey(r *http.Request, obj identity.Object) (gate.Scope, gate.ID, error) {
	scope, err := gateScopeOf(r, obj)
	if err != nil {
		return gate.Scope{}, "", err
	}

	id, err := ruleIDOf(r)
	if err != nil {
		return gate.Scope{}, "", err
	}

	return scope, id, nil
}

// readApprovalRule serves GET {scope}/approval-rules/{id}.
// The scope is one row of gateObjectScopes: a namespace, one of its collections,
// one of its units, or the installation.
func (h *Handler) readApprovalRule(
	w http.ResponseWriter, r *http.Request, _ identity.Principal, obj identity.Object,
) {
	ctx := r.Context()

	scope, id, err := h.ruleKey(r, obj)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	rule, err := h.gates.ApprovalRule(ctx, scope, id)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	w.Header().Set("ETag", etag(rule.Version))
	h.writeJSON(ctx, w, http.StatusOK, approvalRuleOf(rule, h.freshRequired(ctx)))
}

// writeApprovalRule serves PUT {scope}/approval-rules/{id}.
// The scope is one row of gateObjectScopes: a namespace, one of its collections,
// one of its units, or the installation.
// The version rules follow writeApprovalDefault. The body names no ID: the
// path names it.
func (h *Handler) writeApprovalRule(
	w http.ResponseWriter, r *http.Request, p identity.Principal, obj identity.Object,
) {
	serveGateSet(h, w, r, p, gateSet[gate.ApprovalRule]{
		object: obj,
		put: func(w http.ResponseWriter, r *http.Request) (gate.ApprovalRule, error) {
			return h.putApprovalRule(w, r, p, obj)
		},
		answer: approvalRuleAnswer(h.freshRequired(r.Context())),
		refuse: h.refuseGate,
	})
}

// putApprovalRule reads, checks and stores the approval rule of the request r.
func (h *Handler) putApprovalRule(
	w http.ResponseWriter, r *http.Request, p identity.Principal, obj identity.Object,
) (gate.ApprovalRule, error) {
	ctx := r.Context()

	scope, id, err := h.ruleKey(r, obj)
	if err != nil {
		return gate.ApprovalRule{}, err
	}

	var in approvalRuleBody
	if decodeErr := decodeGateBody(w, r, &in); decodeErr != nil {
		return gate.ApprovalRule{}, decodeErr
	}

	if in.ID != "" {
		return gate.ApprovalRule{}, errInvalidBody
	}

	rule, err := approvalRuleFrom(scope, id, in)
	if err != nil {
		return gate.ApprovalRule{}, err
	}

	want, err := h.expectedVersion(r, func() (int64, error) {
		cur, getErr := h.gates.ApprovalRule(ctx, rule.Scope, id)

		return cur.Version, getErr
	})
	if err != nil {
		return gate.ApprovalRule{}, err
	}

	stored, err := h.gates.PutApprovalRule(ctx, rule, want.prev, gateEntry(r, p, obj))
	if err != nil {
		return gate.ApprovalRule{}, h.approversAnswer(ctx, p, rule.Approvers, want.failure(err))
	}

	return stored, nil
}

// approvalRuleFrom builds the rule of a request body.
func approvalRuleFrom(scope gate.Scope, id gate.ID, in approvalRuleBody) (gate.ApprovalRule, error) {
	if err := in.Approvers.refuseHiddenUsers(); err != nil {
		return gate.ApprovalRule{}, err
	}

	fresh, err := freshOf(in.FreshAuthSeconds)
	if err != nil {
		return gate.ApprovalRule{}, err
	}

	var timeout time.Duration

	if in.TimeoutSeconds != nil {
		timeout = time.Duration(*in.TimeoutSeconds) * time.Second
		if timeout < gate.MinApprovalTimeout || timeout > gate.MaxApprovalTimeout {
			return gate.ApprovalRule{}, fmt.Errorf(
				"%w: timeoutSeconds %d: give 3600 to 2592000",
				gate.ErrInvalid,
				*in.TimeoutSeconds,
			)
		}
	}

	return gate.ApprovalRule{
		Scope: scope, ID: id, Version: 0, Approvers: in.Approvers.domain(), Count: in.Count,
		AuthorMayApprove: in.AuthorMayApprove, FreshAuth: fresh, Timeout: timeout,
	}, nil
}

// removeApprovalRule serves DELETE {scope}/approval-rules/{id}.
// The scope is one row of gateObjectScopes: a namespace, one of its collections,
// one of its units, or the installation.
// It answers 204. A rule that a stored gate names answers 422.
func (h *Handler) removeApprovalRule(
	w http.ResponseWriter, r *http.Request, p identity.Principal, obj identity.Object,
) {
	h.removeObject(w, r, p, obj, objectRemoval{
		key: h.ruleKey,
		version: func(ctx context.Context, scope gate.Scope, id gate.ID) (int64, error) {
			cur, err := h.gates.ApprovalRule(ctx, scope, id)

			return cur.Version, err
		},
		remove: func(ctx context.Context, ref gate.ObjectRef, e audit.Entry) error {
			return h.gates.DeleteApprovalRule(ctx, ref, e)
		},
	})
}

// putVersion is what a put expects of the stored object.
type putVersion struct {
	// prev is the version that the put replaces, or 0 for a new object.
	prev int64
	// create tells that the request only makes a new object.
	create bool
}

// failure returns the error of the write for the answer. A conflict of a
// create-only put means that the object exists.
func (v putVersion) failure(err error) error {
	if v.create && errors.Is(err, gate.ErrConflict) {
		return errGateObjectExists
	}

	return err
}

// expectedVersion returns what a put expects of the stored object: with
// If-None-Match: * no object, with If-Match that version, else the stored
// version, and version 0 for an object that does not exist.
//
// The read here only gives an early answer. The store compares the version in
// the transaction of the write, so another request that makes the object
// between the read and the write also gives errGateObjectExists.
func (h *Handler) expectedVersion(r *http.Request, stored func() (int64, error)) (putVersion, error) {
	var none putVersion

	create, err := createOnly(r)
	if err != nil {
		return none, err
	}

	v, sent, err := ifMatch(r)
	if err != nil || sent {
		return putVersion{prev: v, create: false}, err
	}

	cur, err := stored()

	switch {
	case err == nil && create:
		return none, errGateObjectExists
	case err == nil:
		return putVersion{prev: cur, create: false}, nil
	case errors.Is(err, gate.ErrNotFound):
		return putVersion{prev: 0, create: create}, nil
	default:
		return none, err
	}
}

// existingVersion returns the version that a delete removes: the If-Match
// version, else the stored version. A missing object returns gate.ErrNotFound.
func (h *Handler) existingVersion(r *http.Request, stored func() (int64, error)) (int64, error) {
	v, sent, err := ifMatch(r)
	if err != nil || sent {
		return v, err
	}

	return stored()
}

// classifyGateConfig maps the gate configuration errors to their status and
// message. The domain text of an invalid or conflicting write names the
// field or the object and holds no driver detail. A stale fence is a
// namespace error, which classifyNamespace maps.
func classifyGateConfig(err error) (failure, bool) {
	switch {
	case errors.Is(err, gate.ErrNotFound):
		return classifyGateNotFound(err), true
	case errors.Is(err, gate.ErrConflict):
		return failCoded(http.StatusConflict, "the stored version changed: read it again and retry",
			errcode.GateVersionConflict), true
	case errors.Is(err, gate.ErrFinal):
		return failCoded(http.StatusConflict, err.Error(), errcode.GateFinal), true
	case errors.Is(err, errHiddenApprover), errors.Is(err, errApproversUnmet):
		return classifyGateApproverRefusal(err)
	case errors.Is(err, gate.ErrApprovers):
		return classifyApprovers(err)
	case errors.Is(err, gate.ErrLimit):
		return failCoded(http.StatusUnprocessableEntity, err.Error(), errcode.GateLimit), true
	case errors.Is(err, gate.ErrLimitGroupReach), errors.Is(err, gate.ErrLimitMembership):
		return classifyGateLimitMembership(err)
	case errors.Is(err, gate.ErrInvalid):
		return failCoded(http.StatusUnprocessableEntity, err.Error(), errcode.GateInvalid), true
	case errors.Is(err, gate.ErrUnavailable):
		return failCoded(http.StatusServiceUnavailable, "the gate configuration is not available",
			errcode.GateUnavailable), true
	default:
		return fail(0, ""), false
	}
}

// classifyGateNotFound maps a missing unit, collection or object to its code.
func classifyGateNotFound(err error) failure {
	switch {
	case errors.Is(err, gate.ErrUnitNotFound):
		return failCoded(http.StatusNotFound, gateUnitNotFoundMsg, errcode.UnitNotFound)
	case errors.Is(err, gate.ErrCollectionNotFound):
		return failCoded(http.StatusNotFound, "the collection was deleted during the request: read it again",
			errcode.CollectionNotFound)
	default:
		return failCoded(http.StatusNotFound, gateConfigNotFoundMsg, errcode.GateNotFound)
	}
}

// classifyGateLimitMembership maps the refusal of the group names of an
// access limit to its status and its code.
func classifyGateLimitMembership(err error) (failure, bool) {
	if errors.Is(err, gate.ErrLimitGroupReach) {
		return failCoded(http.StatusForbidden, gate.ErrLimitGroupReach.Error(), errcode.GateLimitGroupReach), true
	}

	return failCoded(http.StatusBadRequest, gate.ErrLimitMembership.Error(), errcode.GateLimitMembership), true
}

// classifyGateApproverRefusal maps an invalid approver user name and an
// approver list that no one can meet to their status and their code.
func classifyGateApproverRefusal(err error) (failure, bool) {
	if errors.Is(err, errHiddenApprover) {
		return failCoded(http.StatusUnprocessableEntity, err.Error(), errcode.GateApproversUserInvalid), true
	}

	return failCoded(http.StatusUnprocessableEntity, errApproversUnmet.Error(), errcode.GateApproversUnmet), true
}

// errApproversUnmet is the answer to a caller who may not read the principals
// when no one can meet an approver list because of a missing approver or the count. It
// names no approver and no number of people.
var errApproversUnmet = errors.New(
	"no one can meet the approvers and the count: lower the count, or ask an administrator to check the approvers",
)

// approversAnswer hides missing principals and counts derived from directory
// lookups unless the caller can read principals. A failed authorization check
// gives the same answer as a denial.
func (h *Handler) approversAnswer(ctx context.Context, p identity.Principal, a gate.Approvers, err error) error {
	reason := approvers(err).Reason
	hide := reason == gate.ApproversGroupMissing || reason == gate.ApproversUserMissing ||
		reason == gate.ApproversMachineMissing ||
		(reason == gate.ApproversCountAbove && (len(a.Groups) > 0 || len(a.Users) > 0 || len(a.MachineIDs) > 0))
	if !hide {
		return err
	}

	if identity.Probe(ctx, h.authz, p, identity.ActionServerReadPrincipals, identity.ServerObject()) == nil {
		return err
	}

	return errApproversUnmet
}

// approvers returns the *gate.ApproversError in the chain of err, or an
// error with no reason when the chain has none.
func approvers(err error) *gate.ApproversError {
	if e, ok := errors.AsType[*gate.ApproversError](err); ok {
		return e
	}

	return &gate.ApproversError{Reason: 0, Count: 0, People: 0}
}

// classifyApprovers maps an error that matches gate.ErrApprovers to its status
// and its code. The message names the reason.
func classifyApprovers(err error) (failure, bool) {
	switch approvers(err).Reason {
	case gate.ApproversGroupInvalid:
		return failCoded(http.StatusUnprocessableEntity, err.Error(), errcode.GateApproversGroupInvalid), true
	case gate.ApproversGroupMissing:
		return failCoded(http.StatusUnprocessableEntity, err.Error(), errcode.GateApproversGroupMissing), true
	case gate.ApproversUserMissing:
		return failCoded(http.StatusUnprocessableEntity, err.Error(), errcode.GateApproversUserMissing), true
	case gate.ApproversMachineMissing:
		return failCoded(http.StatusUnprocessableEntity, err.Error(), errcode.GateApproversMachineMissing), true
	case gate.ApproversUserInvalid:
		return failCoded(http.StatusUnprocessableEntity, err.Error(), errcode.GateApproversUserInvalid), true
	case gate.ApproversCountAbove:
		return failCoded(http.StatusUnprocessableEntity, err.Error(), errcode.GateApproversCountAbove,
			errcode.Quantity("people", approvers(err).People)), true
	default:
		// No reason: only a bug makes this error. Fail closed.
		return failCoded(http.StatusInternalServerError, "internal error", errcode.ServerInternal), true
	}
}
