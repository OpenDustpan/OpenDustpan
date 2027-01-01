package server

// Role and grant routes of the installation API (ADR 52, decisions 3, 5, 7
// and 15).
//
// Roles belong to the installation. Every signed-in principal reads the
// role catalog (role:read). server:manage-roles makes, changes and deletes
// custom roles.
//
// A grant lives on its object, so each object kind has its own routes and
// its own manage-access action, checked on that object:
//
//   - /api/server/grants: the installation, server:manage-access,
//   - /api/server/namespaces/{namespace}/grants: namespace:manage-access,
//   - /api/server/namespaces/{namespace}/collections/{collection}/grants:
//     collection:manage-access,
//   - /api/server/namespaces/{namespace}/unit-grants?tool=&unit=:
//     unit:manage-access. A unit name can hold '/', so the unit is a query.
//   - /api/server/namespaces/{namespace}/profiles/{profile}/grants: one
//     profile, by its prf- ID only, namespace:manage-access on the profile.
//   - /api/server/namespaces/{namespace}/profile-folders/{folder}/grants: one
//     profile folder, namespace:manage-access on the folder.
//
// A grant can give only actions that the granter holds on the object
// (access.ErrEscalation, 403). A revoke ends a grant and keeps its row for
// the history, and a revoke through one object never ends a grant on
// another. DELETE /api/server/grants/{id} revokes any grant by its ID,
// whatever its object: it checks the manage-access action of the grant's
// own object, and a grant the caller may not see answers 404 like an
// unknown ID. The grant lists take limit and cursor, and answer total and
// nextCursor.
//
// Each change writes its audit entry in the transaction of the change (fail
// closed): in the namespace of a grant on a namespace, a collection or a
// unit, and in @server otherwise. A refused change writes a failure entry
// after the fact in the same scope, as well as possible.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"

	denials "opendustpan.org/opendustpan/internal/api/refusal"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/collection"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
)

// Body errors of the role and grant routes. classifyAccess maps each to 400.
var (
	errRoleBody = errors.New(
		`invalid role body: provide {"name":"...","description":"...","actions":["unit:read"]}`,
	)
	errRoleChangeBody = errors.New(
		`invalid role change body: provide {"name":"..."}, {"description":"..."} or {"actions":[...]}`,
	)
	errGrantBody = errors.New(
		`invalid grant body: provide {"subject":"principal:<id>|group:<id>#member","role":"..."}, ` +
			`and "trustIdentityProvider" as true or false for a group`,
	)
	errGrantExpiry = errors.New(
		`invalid expiresAt: provide an RFC 3339 time after the server time and at most 366 days after it`,
	)
	errUnitQuery = errors.New(`invalid unit: provide the query parameters "tool" and "unit"`)
)

// errNoAccessStore reports a server whose store keeps no roles and grants.
// Both SQL adapters keep them, so only a custom store without the port
// answers it.
var errNoAccessStore = errors.New("the store of this server keeps no roles and grants")

// roleResponse is one role on the wire. A built-in role has its name as its
// ID, and its times are the Unix epoch.
//
// Contract: never remove or rename these fields. The console and the
// clients read only this API, and they update on their own schedule.
type roleResponse struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	Description string   `json:"description"`
	CreatedAt   string   `json:"createdAt"`
	UpdatedAt   string   `json:"updatedAt"`
	Actions     []string `json:"actions"`
	BuiltIn     bool     `json:"builtIn"`
}

type roleListResponse struct {
	Roles []roleResponse `json:"roles"`
}

// grantResponse is one grant on the wire. Subject is the text form of the
// holder, "principal:<id>" or "group:<id>#member". Object is the wire form
// of the object: "@server", a namespace, "<namespace>/<collection>" or a
// unit reference.
//
// Contract: never remove or rename these fields.
type grantResponse struct {
	ID        string  `json:"id"`
	Subject   string  `json:"subject"`
	Role      string  `json:"role"`
	Object    string  `json:"object"`
	CreatedAt string  `json:"createdAt"`
	CreatedBy string  `json:"createdBy"`
	ExpiresAt *string `json:"expiresAt,omitempty"`
}

// listedGrantResponse is one grant of a list on the wire, with its holder:
// HolderName is the display name of a principal (its subject when it has no
// display name) or the name of a group, and HolderKind is "person",
// "service", "workload" or "group". So a list shows who holds each grant
// with no read for each holder.
//
// Contract: never remove or rename these fields.
type listedGrantResponse struct {
	grantResponse

	HolderName string `json:"holderName"`
	HolderKind string `json:"holderKind"`
}

// grantListResponse is one page of grants. Total is the count of every
// current grant on the object that matches the filters. NextCursor is empty
// on the last page.
type grantListResponse struct {
	Grants     []listedGrantResponse `json:"grants"`
	NextCursor string                `json:"nextCursor"`
	Total      int64                 `json:"total"`
}

// roleRequest is the body of a role create, and of a role change, where a
// missing field keeps its value.
type roleRequest struct {
	Name        *string   `json:"name"`
	Description *string   `json:"description"`
	Actions     *[]string `json:"actions"`
}

// trustDecision is the decision on the trust of a group in a body. An absent
// field is no decision. A null is not valid: a client that sends the field means
// to decide.
type trustDecision struct{ value *bool }

// UnmarshalJSON implements json.Unmarshaler. It takes true and false only.
func (d *trustDecision) UnmarshalJSON(raw []byte) error {
	var yes *bool

	if err := json.Unmarshal(raw, &yes); err != nil || yes == nil {
		return errGrantBody
	}

	d.value = yes

	return nil
}

// grantRequest is the body of a grant.
type grantRequest struct {
	Subject   *string `json:"subject"`
	Role      *string `json:"role"`
	ExpiresAt *string `json:"expiresAt"`
	// TrustIdentityProvider decides the trust of the group of the grant.
	TrustIdentityProvider trustDecision `json:"trustIdentityProvider"`
}

func roleOf(r access.Role) roleResponse {
	actions := make([]string, 0, len(r.Actions))
	for _, a := range r.Actions {
		actions = append(actions, string(a))
	}

	return roleResponse{
		ID:          r.ID,
		Name:        r.Name,
		Description: r.Description,
		CreatedAt:   wireTime(r.CreatedAt),
		UpdatedAt:   wireTime(r.UpdatedAt),
		Actions:     actions,
		BuiltIn:     r.BuiltIn,
	}
}

func grantExpiryTime(expiry *time.Time) *string {
	if expiry == nil {
		return nil
	}
	value := wireTime(*expiry)
	return &value
}

func grantOf(g access.Grant) grantResponse {
	return grantResponse{
		ID:        g.ID,
		Subject:   g.Subject.String(),
		Role:      g.Role,
		Object:    g.Object.String(),
		CreatedAt: wireTime(g.CreatedAt),
		CreatedBy: g.CreatedBy,
		ExpiresAt: grantExpiryTime(g.ExpiresAt),
	}
}

// accessOp is one role or grant operation. It answers its result, or an
// error with the result so far: a change names its record in both.
// The call holds the audit entry of the caller, which a change hands to the
// Service.
type accessOp func(w http.ResponseWriter, r *http.Request, svc *access.Service, c *call) (principalResult, error)

// serveAccessRead adapts a read to a route handler.
func (h *Handler) serveAccessRead(op accessOp) RouteHandler {
	return func(w http.ResponseWriter, r *http.Request, p identity.Principal, obj identity.Object) {
		var none audit.Entry

		if res, err := h.runAccessOp(w, r, &call{p: p, obj: obj, e: none}, op); err == nil {
			h.writePrincipalResult(w, r, res, readResult)
		}
	}
}

// serveAccessChange adapts a change to a route handler. The Service writes
// the success entry in the transaction of the change. A refused change
// writes one failure entry here, as well as possible, with the reason of the
// refusal.
func (h *Handler) serveAccessChange(action identity.Action, op accessOp) RouteHandler {
	return func(w http.ResponseWriter, r *http.Request, p identity.Principal, obj identity.Object) {
		res, err := h.runAccessOp(w, r, &call{p: p, obj: obj, e: callerEntry(r, p, action)}, op)
		if err == nil {
			h.revokeLostMakers(r, p, action, res.object)
			h.writePrincipalResult(w, r, res, committedWrite)

			return
		}

		if res.object != "" && h.access != nil {
			h.appendObjectChangeReason(r, p, obj, serverChange{
				at: h.access.Now(), action: action, object: res.object, outcome: audit.OutcomeFailure,
			}, refusalReason(err))
		}
	}
}

// serveFreshAccessChange is serveAccessChange for a change that gives rights:
// it needs a console session with a recent sign-in, and refuses an access
// token.
func (h *Handler) serveFreshAccessChange(action identity.Action, op accessOp) RouteHandler {
	return h.fresh(action, h.serveAccessChange(action, op))
}

// call is the caller, the object and the audit entry of one operation.
type call struct {
	p   identity.Principal
	obj identity.Object
	e   audit.Entry
}

// runAccessOp runs op and writes its error. It answers the result in both
// cases, and the error of op, or nil when op succeeded.
func (h *Handler) runAccessOp(w http.ResponseWriter, r *http.Request, c *call, op accessOp) (principalResult, error) {
	ctx := r.Context()

	if h.access == nil {
		h.writeError(ctx, w, errNoAccessStore)

		return failed(""), errNoAccessStore
	}

	res, err := op(w, r, h.access, c)
	if err != nil {
		refused := denials.Denial{
			Action: identity.Action(c.e.Action), Object: c.obj, Reason: "", ReasonWithin: nil, Window: 0,
		}
		h.recordEscalation(ctx, r, c.p, refused, err)
		h.writeError(ctx, w, err)

		return res, err
	}

	return res, nil
}

// reasonEscalation is the reason of the entry of a grant that gives more than
// the granter holds.
const reasonEscalation = "grant gives more than the granter holds"

// reasonTrustDecision is the reason of the entry of a grant with a decision on
// the trust of its group, from a caller without the action.
const reasonTrustDecision = "the decision on the trust of the group needs the action server:manage-sign-in"

// reasonTrustReach is the reason of the entry of a grant with a decision on the
// trust of its group, when the server did not find that the reach of the caller
// covers the group and has no missing action to name.
const reasonTrustReach = "the server could not show that the reach of the caller covers the group"

// The codes of the causes of a refused decision, for the key of the entry. A
// flood of refusals of one cause then hides no refusal of the other.
const (
	causeTrustAction = "trust-decision-action"
	causeTrustReach  = "trust-decision-reach"
	causeTrustLimit  = "trust-decision-limit"
)

// trustRefusalReason returns the reason of a refused decision on the trust of a
// group, and the key hint of its cause.
func trustRefusalReason(err error) (string, denials.KeyHint) {
	if _, ok := errors.AsType[*gate.RefusalError](err); ok {
		return denials.ReasonFor(err), denials.KeyHint{Code: causeTrustLimit, ByClient: false}
	}

	if !errors.Is(err, access.ErrEscalation) {
		return reasonTrustDecision, denials.KeyHint{Code: causeTrustAction, ByClient: false}
	}

	return reasonTrustReach, denials.KeyHint{Code: causeTrustReach, ByClient: false}
}

// recordEscalation writes the audit entry of a change that the access service
// refused with access.ErrEscalation, or with access.ErrTrustDecisionDenied. The
// entry of the second one names the action of a trust change. The 403 alone leaves no trace, and the
// check of the manage action above passed, so no other layer writes an entry.
// A reach refusal names the missing actions with their objects; any other
// escalation keeps the fixed reason. It does nothing for any other error.
func (h *Handler) recordEscalation(
	ctx context.Context, r *http.Request, p identity.Principal, d denials.Denial, err error,
) {
	hint := denials.KeyHint{Code: "", ByClient: false}

	switch {
	case errors.Is(err, access.ErrTrustDecisionDenied):
		d.Action, d.Object = identity.ActionServerManageSignIn, identity.ServerObject()
		d.Reason, hint = trustRefusalReason(err)
	case errors.Is(err, access.ErrEscalation):
		d.Reason = reasonEscalation
	default:
		return
	}

	if reason := reachReason(err); reason != "" {
		d.Reason = reason

		if refusal, ok := errors.AsType[access.ReachRefusal](err); ok {
			missing := refusal.MissingActions()
			d.ReasonWithin = func(limit int) string {
				return access.MissingActionsReasonWithin(missing, limit)
			}
		}
	}

	h.guard.RecordKeyed(ctx, r, p, d, hint)
}

// Route paths of the roles and the grants.
const (
	rolesPath            = "/api/server/roles"
	rolePath             = "/api/server/roles/{id}"
	serverGrantsPath     = "/api/server/grants"
	namespaceGrantsPath  = "/api/server/namespaces/{namespace}/grants"
	collectionGrantsPath = "/api/server/namespaces/{namespace}/collections/{collection}/grants"
	unitGrantsPath       = "/api/server/namespaces/{namespace}/unit-grants"
	// profileGrantsPath holds the grants on one profile. The path names the
	// profile by its prf- ID only: the grant follows the ID, so a rename
	// keeps it.
	profileGrantsPath = "/api/server/namespaces/{namespace}/profiles/{profile}/grants"
	// profileFolderGrantsPath holds the grants on one profile folder.
	profileFolderGrantsPath = "/api/server/namespaces/{namespace}/profile-folders/{folder}/grants"
	// principalGrantsPath holds the grants on one service principal. Their
	// action is server:manage-access, which only a grant on the
	// installation gives: a grant on a principal lets its holder act as
	// the principal.
	principalGrantsPath = "/api/server/principals/{principal}/grants"
	grantIDSuffix       = "/{id}"
)

// roleRoutes returns the role rows of the route table.
func (h *Handler) roleRoutes() []Route {
	read := []identity.Action{identity.ActionRoleRead}
	manage := []identity.Action{identity.ActionServerManageRoles}

	return []Route{
		{
			Method:       http.MethodGet,
			Path:         rolesPath,
			Scope:        ScopeAuthorized,
			Actions:      read,
			Resolve:      resolveServer,
			ActionsFor:   nil,
			OpaqueDenial: false,
			Serve:        h.serveAccessRead(listRoles),
		},
		{
			Method:       http.MethodGet,
			Path:         rolePath,
			Scope:        ScopeAuthorized,
			Actions:      read,
			Resolve:      resolveServer,
			ActionsFor:   nil,
			OpaqueDenial: false,
			Serve:        h.serveAccessRead(getRole),
		},
		{
			Method:     http.MethodPost,
			Path:       rolesPath,
			Scope:      ScopeAuthorized,
			Actions:    manage,
			Resolve:    resolveServer,
			ActionsFor: nil, OpaqueDenial: false,
			Serve: h.serveFreshAccessChange(identity.ActionServerManageRoles, createRole),
		},
		{
			Method:     http.MethodPatch,
			Path:       rolePath,
			Scope:      ScopeAuthorized,
			Actions:    manage,
			Resolve:    resolveServer,
			ActionsFor: nil, OpaqueDenial: false,
			Serve: h.serveFreshAccessChange(identity.ActionServerManageRoles, changeRole),
		},
		{
			Method:     http.MethodDelete,
			Path:       rolePath,
			Scope:      ScopeAuthorized,
			Actions:    manage,
			Resolve:    resolveServer,
			ActionsFor: nil, OpaqueDenial: false,
			Serve: h.serveAccessChange(identity.ActionServerManageRoles, deleteRole),
		},
	}
}

// grantRoutes returns the grant rows of the route table: a list, a grant
// and a revoke on each object kind. DELETE /api/server/grants/{id} is the
// exception: it revokes any grant by its ID, whatever its object, so its
// resolver returns the grant's own object and its route check authorizes
// the manage-access action of that object.
func (h *Handler) grantRoutes() []Route {
	kinds := []struct {
		resolve ObjectResolver
		path    string
		action  identity.Action
		// fresh makes the grant need a fresh authentication.
		fresh bool
	}{
		{resolveServer, serverGrantsPath, identity.ActionServerManageAccess, true},
		{resolveNamespacePath, namespaceGrantsPath, identity.ActionNamespaceManageAccess, true},
		{resolveCollectionPath, collectionGrantsPath, identity.ActionCollectionManageAccess, true},
		{resolveUnitQuery, unitGrantsPath, identity.ActionUnitManageAccess, false},
		{resolveProfilePath, profileGrantsPath, identity.ActionNamespaceManageAccess, false},
		{resolveProfileFolderPath, profileFolderGrantsPath, identity.ActionNamespaceManageAccess, false},
		{resolvePrincipalPath, principalGrantsPath, identity.ActionServerManageAccess, true},
	}

	const routesPerKind = 3 // a list, a grant and a revoke

	out := make([]Route, 0, routesPerKind*len(kinds))

	for _, k := range kinds {
		actions := []identity.Action{k.action}

		grant := h.serveAccessChange(k.action, createGrant)
		if k.fresh {
			grant = h.serveFreshAccessChange(k.action, createGrant)
		}

		out = append(out,
			authorizedRoute(http.MethodGet, k.path, actions, k.resolve, h.serveAccessRead(listGrants)),
			authorizedRoute(http.MethodPost, k.path, actions, k.resolve, grant),
		)

		if k.path == serverGrantsPath {
			// DELETE on the installation path revokes any grant by ID.
			continue
		}

		out = append(out, authorizedRoute(
			http.MethodDelete, k.path+grantIDSuffix, append([]identity.Action(nil), actions...),
			k.resolve, h.serveAccessChange(k.action, revokeGrant),
		))
	}

	// Defense in depth: the service authorizes the manage-access action of
	// the grant's object again at the point of use, in the transaction of the
	// revoke, and it requires that action for a grant whose holder is a
	// principal of the source builtin. This route check stays so that a
	// caller without the action never reaches the service. It does not rely
	// on the service check.
	out = append(out, Route{
		Method: http.MethodDelete, Path: serverGrantsPath + grantIDSuffix, Scope: ScopeAuthorized,
		Actions: []identity.Action{
			identity.ActionServerManageAccess,
			identity.ActionNamespaceManageAccess,
			identity.ActionCollectionManageAccess,
			identity.ActionUnitManageAccess,
		},
		Resolve:      h.resolveGrantObject,
		ActionsFor:   grantManageActionsFor,
		OpaqueDenial: false,
		Serve:        h.serveRevokeGrantByID,
	})

	return out
}

// resolveCollectionPath returns the collection that the path names. A name
// that breaks the rules of a collection name answers
// identity.ErrInvalidObject before the authorization runs.
func resolveCollectionPath(_ http.ResponseWriter, r *http.Request) (identity.Object, error) {
	ns, err := namespace.ParseName(r.PathValue("namespace"))
	if err != nil {
		return identity.Object{}, err
	}

	name, err := collection.ParseName(r.PathValue("collection"))
	if err != nil {
		return identity.Object{}, fmt.Errorf("%w: %w", identity.ErrInvalidObject, err)
	}

	return identity.CollectionObject(ns, name.String()), nil
}

// resolveProfilePath returns the profile that the path names by its prf- ID:
// profile/<namespace>/<prf-ID>. A name, or any other text, answers
// identity.ErrInvalidObject: a grant follows the ID, never the name.
func resolveProfilePath(_ http.ResponseWriter, r *http.Request) (identity.Object, error) {
	ns, err := namespace.ParseName(r.PathValue("namespace"))
	if err != nil {
		return identity.Object{}, err
	}

	return identity.ProfileObject(ns, r.PathValue("profile"))
}

// resolveProfileFolderPath returns the profile folder that the path names:
// profile-folder/<namespace>/<folder>. A text that is not a folder name
// answers identity.ErrInvalidObject.
func resolveProfileFolderPath(_ http.ResponseWriter, r *http.Request) (identity.Object, error) {
	ns, err := namespace.ParseName(r.PathValue("namespace"))
	if err != nil {
		return identity.Object{}, err
	}

	return identity.ProfileFolderObject(ns, r.PathValue("folder"))
}

// resolveUnitQuery returns the unit that the namespace in the path and the
// query parameters tool and unit name.
func resolveUnitQuery(_ http.ResponseWriter, r *http.Request) (identity.Object, error) {
	ns, err := namespace.ParseName(r.PathValue("namespace"))
	if err != nil {
		return identity.Object{}, err
	}

	q := queryOf(r)

	tool, name := q.Get("tool"), q.Get("unit")
	if tool == "" || name == "" {
		return identity.Object{}, errUnitQuery
	}

	return identity.UnitObject(tool, ns, name)
}

// listRoles serves GET /api/server/roles: the built-in roles in catalog
// order, then the custom roles by name.
func listRoles(
	_ http.ResponseWriter, r *http.Request, svc *access.Service, _ *call,
) (principalResult, error) {
	roles, err := svc.ListRoles(r.Context())
	if err != nil {
		return failed(""), err
	}

	out := roleListResponse{Roles: make([]roleResponse, 0, len(roles))}
	for i := range roles {
		out.Roles = append(out.Roles, roleOf(roles[i]))
	}

	return ok(http.StatusOK, out, ""), nil
}

// getRole serves GET /api/server/roles/{id}. An unknown ID answers 404.
func getRole(
	_ http.ResponseWriter, r *http.Request, svc *access.Service, _ *call,
) (principalResult, error) {
	role, err := svc.GetRole(r.Context(), r.PathValue("id"))
	if err != nil {
		return failed(""), err
	}

	return ok(http.StatusOK, roleOf(role), ""), nil
}

// actionsOf maps the action names of a body to actions.
func actionsOf(names []string) []identity.Action {
	out := make([]identity.Action, 0, len(names))
	for _, n := range names {
		out = append(out, identity.Action(n))
	}

	return out
}

// createRole serves POST /api/server/roles: it answers 201 with the new
// custom role. A name that another role holds without regard to case
// answers 409. A bad name, an unknown action or a bad body answers 400.
func createRole(
	w http.ResponseWriter, r *http.Request, svc *access.Service, c *call,
) (principalResult, error) {
	var req roleRequest
	if err := decodeStrict(w, r, &req, errRoleBody); err != nil {
		return failed("roles"), err
	}

	if req.Name == nil || req.Actions == nil {
		return failed("roles"), errRoleBody
	}

	in := access.RoleInput{Name: *req.Name, Description: "", Actions: actionsOf(*req.Actions)}
	if req.Description != nil {
		in.Description = *req.Description
	}

	role, err := svc.CreateRole(r.Context(), c.e, c.p, in)
	if err != nil {
		return failed("roles"), err
	}

	return ok(http.StatusCreated, roleOf(role), access.RoleRef(role.ID)), nil
}

// changeRole serves PATCH /api/server/roles/{id}: it changes the name, the
// description or the actions of a custom role, and answers 200 with the
// stored role. A built-in role answers 409.
func changeRole(
	w http.ResponseWriter, r *http.Request, svc *access.Service, c *call,
) (principalResult, error) {
	id := r.PathValue("id")
	object := access.RoleRef(id)

	var req roleRequest

	err := decodeChange(w, r, &req, errRoleChangeBody, func() bool {
		return req.Name == nil && req.Description == nil && req.Actions == nil
	})
	if err != nil {
		return failed(object), err
	}

	current, err := svc.GetRole(r.Context(), id)
	if err != nil {
		return failed(object), err
	}

	in := access.RoleInput{Name: current.Name, Description: current.Description, Actions: current.Actions}

	if req.Name != nil {
		in.Name = *req.Name
	}

	if req.Description != nil {
		in.Description = *req.Description
	}

	if req.Actions != nil {
		in.Actions = actionsOf(*req.Actions)
	}

	role, err := svc.UpdateRole(r.Context(), c.e, c.p, id, in)
	if err != nil {
		return failed(object), err
	}

	return ok(http.StatusOK, roleOf(role), object), nil
}

// deleteRole serves DELETE /api/server/roles/{id}: it answers 204. A
// built-in role, or a custom role that a grant holds, answers 409.
func deleteRole(
	_ http.ResponseWriter, r *http.Request, svc *access.Service, c *call,
) (principalResult, error) {
	object := access.RoleRef(r.PathValue("id"))

	if err := svc.DeleteRole(r.Context(), c.e, r.PathValue("id")); err != nil {
		return failed(object), err
	}

	return ok(http.StatusNoContent, nil, object), nil
}

// listGrants serves GET on a grants path: one page of the current grants on
// the object, ordered by subject, then role, each with its holder. The
// query value holder keeps the grants of one subject
// ("principal:<id>" or "group:<id>#member"), and role keeps the grants of
// one role.
func listGrants(
	_ http.ResponseWriter, r *http.Request, svc *access.Service, c *call,
) (principalResult, error) {
	req, err := pageRequest(r)
	if err != nil {
		return failed(""), err
	}

	q := queryOf(r)

	page, err := svc.ListGrants(r.Context(), c.obj, access.PageRequest{
		Cursor: req.Cursor, Holder: q.Get("holder"), Role: q.Get("role"), Limit: req.Limit,
	})
	if err != nil {
		return failed(""), err
	}

	out := grantListResponse{
		Grants: make([]listedGrantResponse, 0, len(page.Grants)), NextCursor: page.NextCursor, Total: page.Total,
	}
	for i := range page.Grants {
		l := &page.Grants[i]
		out.Grants = append(out.Grants, listedGrantResponse{
			grantResponse: grantOf(l.Grant), HolderName: l.Holder.Name, HolderKind: l.Holder.Kind,
		})
	}

	return ok(http.StatusOK, out, ""), nil
}

// createGrant serves POST on a grants path: it gives the role of the body
// to the subject of the body on the object, and answers 201 with the grant.
// A grant that gives an action the caller does not hold on the object
// answers 403. An unknown subject, role or namespace answers 404, and a
// grant that exists 409. A grant that leaves a group protected while the
// identity provider can manage its members needs trustIdentityProvider in the
// body, and answers 400 without it.
func createGrant(
	w http.ResponseWriter, r *http.Request, svc *access.Service, c *call,
) (principalResult, error) {
	object := "grants " + c.obj.String()

	var req grantRequest
	if err := decodeStrict(w, r, &req, errGrantBody); err != nil {
		return failed(object), err
	}

	if req.Subject == nil || req.Role == nil {
		return failed(object), errGrantBody
	}

	subject, err := access.ParseSubject(*req.Subject)
	if err != nil {
		return failed(object), err
	}

	var expiresAt *time.Time

	if req.ExpiresAt != nil {
		expiry, expiryErr := grantExpiryOf(*req.ExpiresAt, svc.Now())
		if expiryErr != nil {
			return failed(object), expiryErr
		}

		expiresAt = &expiry
	}

	g, err := svc.GrantWithTrust(
		r.Context(),
		c.e,
		c.p,
		access.GrantInput{ExpiresAt: expiresAt, Object: c.obj, Role: *req.Role, Subject: subject},
		req.TrustIdentityProvider.value,
	)
	if err != nil {
		return failed(strings.Join([]string{object, subject.String(), roleText(*req.Role)}, " ")), err
	}

	return ok(http.StatusCreated, grantOf(g), access.GrantRef(g)), nil
}

// grantMaxExpiry is the longest life of a grant: 366 days.
const grantMaxExpiry = 366 * 24 * time.Hour

// time.Parse accepts a single-digit hour, a comma before a fraction, a
// fraction of any length and offsets with hour 24 or minute 60. Require the
// RFC 3339 spelling before parsing, with each field in its range: month 01 to
// 12, day 01 to 31, hour 00 to 23, minute and second 00 to 59, a fraction of
// 1 to 9 digits and an offset of at most 23:59. None of the other inputs
// becomes a valid grant expiry.
//
// Defense in depth: time.Parse checks the calendar date too, for example
// February 30. The pattern stays so that it refuses the field ranges alone,
// and it does not rely on time.Parse.
var grantExpiryPattern = regexp.MustCompile(
	`^\d{4}-(0[1-9]|1[0-2])-(0[1-9]|[12]\d|3[01])T([01]\d|2[0-3]):[0-5]\d:[0-5]\d(\.\d{1,9})?` +
		`(Z|[+-]([01]\d|2[0-3]):[0-5]\d)$`,
)

// grantExpiryOf reads the expiresAt text of a grant body (RFC 3339). It
// answers errGrantExpiry for text that is not a time, and a 400 error for a
// time that is not after now or is more than 366 days after now.
//
// Defense in depth: the access service checks the same bound before it
// writes. This check stays so that the route refuses a bad time before the
// service call, and it does not rely on the check of the service.
func grantExpiryOf(text string, now time.Time) (time.Time, error) {
	if !grantExpiryPattern.MatchString(text) {
		return time.Time{}, errGrantExpiry
	}

	parsed, err := time.Parse(time.RFC3339, text)
	if err != nil {
		return time.Time{}, errGrantExpiry
	}

	expiry := parsed.UTC().Truncate(time.Millisecond)
	now = now.UTC().Truncate(time.Millisecond)

	if !expiry.After(now) || expiry.After(now.Add(grantMaxExpiry)) {
		return time.Time{}, errGrantExpiry
	}

	return expiry, nil
}

// roleText returns role when it can be a role ID, and "invalid" otherwise,
// so request text never reaches the audit log.
func roleText(role string) string {
	if ident.Valid(role, maxRoleIDLength) {
		return role
	}

	return "invalid"
}

// maxRoleIDLength bounds a role ID in an audit object, in bytes.
const maxRoleIDLength = 64

// revokeGrant serves DELETE on a grant path: it ends the grant and answers
// 204. The row stays for the history. A grant on another object answers
// 404.
func revokeGrant(
	_ http.ResponseWriter, r *http.Request, svc *access.Service, c *call,
) (principalResult, error) {
	id := r.PathValue("id")

	// Defense in depth: the service and both store adapters check the shape
	// of the ID too. This check stays so that the handler never passes a
	// text that is not a grant ID on, and it does not rely on them. The
	// refusal is an unknown grant, 404, and the entry of the failure names
	// "grant:invalid", never the text.
	if !access.ValidGrantID(id) {
		return failed(access.GrantIDRef(id)), errUnknownGrant()
	}

	g, err := svc.Revoke(r.Context(), c.e, c.p, c.obj, id)
	if err != nil {
		return failed(access.GrantIDRef(id)), err
	}

	return ok(http.StatusNoContent, nil, access.GrantRef(g)), nil
}

// grantActions holds the manage-access action and the read action of a
// grant's object.
type grantActions struct {
	manage identity.Action
	read   identity.Action
}

// grantAccessActions returns the manage-access action and the read action
// of the object of a grant. The read action is what lets a caller see the
// grant: server:read-access on the installation, else the read action of
// the namespace, the collection or the unit, and profile:read for a profile
// or a profile folder.
func grantAccessActions(obj identity.Object) (grantActions, bool) {
	kind, isGrant := access.KindOf(obj)
	if !isGrant {
		return grantActions{manage: "", read: ""}, false
	}

	switch kind {
	case access.ObjectInstallation, access.ObjectPrincipal:
		return grantActions{
			manage: identity.ActionServerManageAccess,
			read:   identity.ActionServerReadAccess,
		}, true
	case access.ObjectNamespace:
		return grantActions{
			manage: identity.ActionNamespaceManageAccess,
			read:   identity.ActionNamespaceRead,
		}, true
	case access.ObjectCollection:
		return grantActions{
			manage: identity.ActionCollectionManageAccess,
			read:   identity.ActionCollectionRead,
		}, true
	case access.ObjectUnit:
		return grantActions{
			manage: identity.ActionUnitManageAccess,
			read:   identity.ActionUnitRead,
		}, true
	case access.ObjectProfile, access.ObjectProfileFolder:
		// A profile and a profile folder have no manage-access action of
		// their own: the namespace administrator manages their grants.
		return grantActions{
			manage: identity.ActionNamespaceManageAccess,
			read:   identity.ActionProfileRead,
		}, true
	default:
		return grantActions{manage: "", read: ""}, false
	}
}

// grantManageActionsFor returns the manage-access action of the resolved
// object of DELETE /api/server/grants/{id}: server:manage-access on the
// installation and on a service principal, else the manage-access action of
// the namespace, the collection or the unit.
func grantManageActionsFor(obj identity.Object) []identity.Action {
	if actions, known := grantAccessActions(obj); known {
		return []identity.Action{actions.manage}
	}

	return []identity.Action{identity.ActionServerManageAccess}
}

// resolveGrantObject returns the object of the grant in the path, for the
// route check of DELETE /api/server/grants/{id}. An unknown grant answers
// 404. A grant the caller may not see answers 404 with the same body,
// never 403: the caller must hold the read action of the grant's object.
// A request without the caller that enforce stores answers 401, so the
// visibility check never runs without a caller. The route check authorizes
// the manage-access action of the returned object.
func (h *Handler) resolveGrantObject(_ http.ResponseWriter, r *http.Request) (identity.Object, error) {
	if h.access == nil {
		return identity.ServerObject(), nil
	}

	id := r.PathValue("id")

	p, ok := principalFromRequest(r)
	if !ok {
		return identity.Object{}, fmt.Errorf("revoke grant: %w", identity.ErrUnauthenticated)
	}

	// Defense in depth: the service and both store adapters check the shape
	// of the ID too. This check stays so that the resolver never reads a
	// grant by a text that is not a grant ID, and it does not rely on them.
	// The refusal answers 404 like an unknown grant, and writes an entry.
	if !access.ValidGrantID(id) {
		h.auditGrantRefusal(r, p, id, grantRefusalInvalidID)

		return identity.Object{}, errUnknownGrant()
	}

	g, err := h.access.GetGrant(r.Context(), id)
	if errors.Is(err, access.ErrNotFound) {
		h.auditGrantRefusal(r, p, id, grantRefusalUnknown)

		return identity.Object{}, errUnknownGrant()
	}

	if err != nil {
		return identity.Object{}, fmt.Errorf("revoke grant: %w", err)
	}

	actions, known := grantAccessActions(g.Object)
	if !known {
		h.auditGrantRefusal(r, p, id, grantRefusalNoActions)

		return identity.Object{}, errUnknownGrant()
	}

	if authErr := h.guard.Authorize(r.Context(), r, p, actions.read, g.Object); authErr != nil {
		if errors.Is(authErr, identity.ErrDenied) {
			return identity.Object{}, errUnknownGrant()
		}

		return identity.Object{}, fmt.Errorf("authorize %s: %w", actions.read, authErr)
	}

	return g.Object, nil
}

// errUnknownGrant is the refusal of a grant ID that names no grant: 404. Its
// text holds no part of the ID, so request text never reaches the error.
func errUnknownGrant() error {
	return fmt.Errorf("revoke grant: %w", access.ErrNotFound)
}

// auditGrantRefusal writes the denied entry of a revoke by ID that found no
// grant, in the installation scope, through the shared denial limiter. The
// reason names "grant:<id>" for a valid ID, and "grant:invalid" for any other
// text.
func (h *Handler) auditGrantRefusal(r *http.Request, p identity.Principal, id string, cause grantRefusal) {
	h.recordGrantRefusal(r, p, refusedGrant{
		object: identity.ServerObject(), action: identity.ActionServerManageAccess, id: id, cause: cause,
	})
}

// grantRefusal is the cause of a refused revoke by grant ID. Each cause is a
// fixed code of the key of the denial limiter, so a flood of one cause cannot
// hide another cause in the same window.
type grantRefusal string

// The causes of a refused revoke by grant ID.
const (
	// grantRefusalInvalidID is an ID that does not have the shape of a grant ID.
	grantRefusalInvalidID grantRefusal = "grant-id-invalid"
	// grantRefusalUnknown is a grant ID that names no grant.
	grantRefusalUnknown grantRefusal = "grant-unknown"
	// grantRefusalNoActions is a grant whose object has no grant actions.
	grantRefusalNoActions grantRefusal = "grant-object-unknown"
)

// reason returns the fixed sentence of the cause.
func (c grantRefusal) reason() string {
	switch c {
	case grantRefusalInvalidID:
		return "the ID is not a grant ID"
	case grantRefusalUnknown:
		return "no grant has this ID"
	case grantRefusalNoActions:
		return "the object of the grant has no grant actions"
	default:
		return "the grant ID was refused"
	}
}

// recordGrantRefusal writes the denied entry of a refused revoke by grant ID
// through the shared denial limiter: a caller can repeat the refusal, so the
// first refusal of a window for the caller, the action and the cause writes
// the entry, and the next entry of that key holds the count of the others.
// The reason names the grant as access.GrantIDRef gives it, so the entry
// never holds request text that is not a grant ID.
func (h *Handler) recordGrantRefusal(r *http.Request, p identity.Principal, g refusedGrant) {
	h.guard.RecordKeyed(r.Context(), r, p, denials.Denial{
		Action: g.action, Object: g.object, ReasonWithin: nil, Window: 0,
		Reason: "revoke of " + access.GrantIDRef(g.id) + " refused: " + g.cause.reason(),
	}, denials.KeyHint{Code: string(g.cause), ByClient: false})
}

// refusedGrant is one refused revoke by grant ID: the action and the object
// that the entry names, the ID of the request and the cause.
type refusedGrant struct {
	object identity.Object
	action identity.Action
	id     string
	cause  grantRefusal
}

// serveRevokeGrantByID serves DELETE /api/server/grants/{id}: it ends any
// grant by its ID, whatever its object, and answers 204. The row stays for
// the history. The wrapper already checked visibility and authorized the
// manage-access action of the grant's object, which the resolver returned.
// The Service refuses a grant that gives more than the caller holds. A
// refused revoke writes one failure entry in the scope of the grant, as the
// other grant changes do.
func (h *Handler) serveRevokeGrantByID(
	w http.ResponseWriter, r *http.Request, p identity.Principal, obj identity.Object,
) {
	ctx := r.Context()

	if h.access == nil {
		h.writeError(ctx, w, errNoAccessStore)

		return
	}

	id := r.PathValue("id")

	actions, known := grantAccessActions(obj)
	if !known {
		// The same refusal and the same failure entry as an ID that is not
		// a grant ID. The object of the entry is the ID of the request.
		h.writeError(ctx, w, errUnknownGrant())
		h.auditGrantRefusal(r, p, id, grantRefusalNoActions)

		return
	}

	// Defense in depth: the resolver, the service and both store adapters
	// check the shape of the ID too. This check does not rely on them.
	if !access.ValidGrantID(id) {
		h.writeError(ctx, w, errUnknownGrant())
		h.recordGrantRefusal(r, p, refusedGrant{
			object: obj, action: actions.manage, id: id, cause: grantRefusalInvalidID,
		})

		return
	}

	revoked, err := h.access.RevokeByID(ctx, callerEntry(r, p, actions.manage), p, id)
	if err != nil {
		h.recordEscalation(ctx, r, p, denials.Denial{
			Action: actions.manage, Object: obj, Reason: "", ReasonWithin: nil, Window: 0,
		}, err)
		h.writeError(ctx, w, err)
		h.appendObjectChangeReason(r, p, obj, serverChange{
			at: h.access.Now(), action: actions.manage, object: access.GrantIDRef(id),
			outcome: audit.OutcomeFailure,
		}, refusalReason(err))

		return
	}

	h.revokeLostMakers(r, p, actions.manage, access.GrantRef(revoked))
	h.writePrincipalResult(w, r, ok(http.StatusNoContent, nil, access.GrantRef(revoked)), committedWrite)
}

// callerPageCode returns the catalog code of a page error of the caller
// routes, or the empty text for another error.
func callerPageCode(err error) string {
	switch {
	case errors.Is(err, errCallerPageSize):
		return errcode.RequestPageSizeInvalid
	case errors.Is(err, errCallerPageToken):
		return errcode.RequestPageTokenInvalid
	default:
		return ""
	}
}

// classifyAccessCoded maps a bad caller page to 400, a grant to a housekeeping
// principal of a role out of its purpose to 422 with the purpose, and a grant
// that needs a decision on the trust of its group to 400.
func classifyAccessCoded(err error) (failure, bool) {
	if code := callerPageCode(err); code != "" {
		return failCoded(http.StatusBadRequest, err.Error(), code), true
	}

	if out, ok := errors.AsType[*access.OutOfPurposeError](err); ok {
		return failCoded(http.StatusUnprocessableEntity, out.Error(), errcode.AccessGrantOutOfPurpose,
			errcode.Identifier("purpose", out.Purpose)), true
	}

	if errors.Is(err, access.ErrNoTrustDecision) {
		return failCoded(http.StatusBadRequest, err.Error(), errcode.AccessTrustDecisionRequired), true
	}

	return fail(0, ""), false
}

// classifyAccess maps the role and grant errors to their status and
// message: a bad body or role answers 400, an escalation 403, an unknown
// role or grant 404, a taken name or grant, a built-in role, a role in use,
// the end of the last site administrator and a unit that moved to another
// collection during the request 409, and a store with no access or review port 501.
// A grant to a housekeeping principal of a role out of its purpose answers 422
// with the purpose.
func classifyAccess(err error) (failure, bool) {
	if f, ok := classifyAccessCoded(err); ok {
		return f, true
	}

	switch {
	case errors.Is(err, access.ErrLastSiteAdministrator):
		// The first case, so that an error that also wraps another error of
		// this list keeps the answer and the code of this refusal.
		return failCoded(http.StatusConflict, err.Error(), errcode.AccessLastSiteAdministrator), true
	case errors.Is(err, principal.ErrNoWorkingBreakGlass):
		// The revoke of a grant that leaves too few working break-glass
		// accounts. The text is the fixed text of the principal routes, so
		// it names no account.
		//
		// Defense in depth: classifyBreakGlass answers first for the routes
		// that it handles. This case stays so that a new caller of
		// classifyIdentity cannot skip the mapping, and it does not rely on
		// the order of the callers.
		return failCoded(http.StatusConflict, noWorkingBreakGlassMessage, errcode.PrincipalNoWorkingBreakGlass), true
	case errors.Is(err, errCallerQuery), errors.Is(err, errCallerObjectsQuery):
		return failCoded(http.StatusBadRequest, err.Error(), errcode.RequestInvalidQuery), true
	case errors.Is(err, errRoleBody), errors.Is(err, errRoleChangeBody), errors.Is(err, errGrantBody),
		errors.Is(err, errUnitQuery), errors.Is(err, errReviewQuery), errors.Is(err, errCallerAccessQuery),
		errors.Is(err, errExpandQuery),
		errors.Is(err, access.ErrInvalid):
		return fail(http.StatusBadRequest, err.Error()), true
	case errors.Is(err, errGrantExpiry):
		return failCoded(http.StatusBadRequest, err.Error(), errcode.RequestBodyInvalid), true
	case errors.Is(err, access.ErrEscalation):
		return fail(http.StatusForbidden, withBreakGlassHint(err.Error(), err)), true
	case errors.Is(err, access.ErrNotFound):
		return fail(http.StatusNotFound, err.Error()), true
	case errors.Is(err, access.ErrAlreadyExists), errors.Is(err, access.ErrBuiltIn), errors.Is(err, access.ErrInUse),
		errors.Is(err, access.ErrUnitMoved):
		return fail(http.StatusConflict, err.Error()), true
	case errors.Is(err, errNoAccessStore), errors.Is(err, access.ErrNoReview),
		errors.Is(err, access.ErrCollectionReview):
		return fail(http.StatusNotImplemented, err.Error()), true
	default:
		return fail(0, ""), false
	}
}
