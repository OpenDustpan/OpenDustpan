package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"slices"

	"opendustpan.org/opendustpan/internal/api/apidesc"
	denials "opendustpan.org/opendustpan/internal/api/refusal"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/collection"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/gate/cedargo"
	"opendustpan.org/opendustpan/pkg/idempotency"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/principal"
)

// The paths that hold the gates and the access limits. The scope is part of
// the path: a namespace, one of its collections, or one of its units. A unit
// is named by its tool and the name that the tool gives it, after the segment
// by-name, so that the path never matches the routes of a unit by its stable
// ID. The name is percent-encoded, so the Pulumi stack web/prod of acme is
// /api/dustpan/v1/namespaces/acme/units/by-name/pulumi/web%2Fprod.
const (
	gateNamespaceBase  = "/api/dustpan/v1/namespaces/{namespace}"
	gateCollectionBase = gateNamespaceBase + "/collections/{collection}"
	gateUnitBase       = gateNamespaceBase + "/units/by-name/{tool}/{name}"
	// gateInstallationBase is the scope of the installation. It has no
	// namespace, collection or unit in its path.
	gateInstallationBase = "/api/dustpan/v1"
)

// Tags of the operations of the gates and the access limits.
const (
	tagGates        = "gates"
	tagAccessLimits = "access-limits"
)

// routesPerObject is the number of routes of one kind of object at one scope
// level: list, get, set and delete.
const routesPerObject = 4

// gateObjectScope is one scope level of the routes of the gates, the access
// limits, the approval rules and the approval defaults.
type gateObjectScope struct {
	// base is the path of the scope.
	base string
	// infix is the part of the operation ID that names the scope level.
	infix string
	// kind is the kind of the object of the actions. The namespace, the
	// collection and the unit level authorize on the namespace: one action
	// covers the namespace, its collections and its units. The installation
	// level authorizes on the installation.
	kind string
	// read and manage are the actions of the read routes and of the write
	// routes of the level.
	read, manage identity.Action
	// resolve returns the object that the actions apply to.
	resolve ObjectResolver
	// approvalDefault is true when the level holds an approval default. The
	// installation holds none.
	approvalDefault bool
}

// gateObjectResource is one kind of object that a scope holds.
type gateObjectResource struct {
	// segment is the path segment after the scope.
	segment string
	// plural and singular are the words of the operation IDs.
	plural, singular string
	tag              string
	// listBody and itemBody are the bodies of the description.
	listBody, itemBody apidesc.Body
	// listQuery holds the query parameters of the list route.
	listQuery []apidesc.QueryParam
	// reasonQuery is true when the delete takes the query parameter reason.
	reasonQuery bool
	// matchRequired is true when a replace and a delete need If-Match.
	matchRequired bool
	// single is true for an object that a scope holds once, with no ID in its
	// path and no list route: the approval default.
	single bool
}

// gateObjectScopes returns the four scope levels, narrowest of the namespace
// last, and the installation after them. Each row of the routes and of the
// labels comes from this table, so a new level gets every row at once.
func gateObjectScopes() []gateObjectScope {
	read, manage := identity.ActionNamespaceReadGates, identity.ActionNamespaceManageGates

	return []gateObjectScope{
		{
			base: gateNamespaceBase, infix: "", kind: apidesc.KindNamespace, read: read, manage: manage,
			resolve: resolveNamespacePath, approvalDefault: true,
		},
		{
			base: gateCollectionBase, infix: "Collection", kind: apidesc.KindNamespace, read: read, manage: manage,
			resolve: resolveNamespacePath, approvalDefault: true,
		},
		{
			base: gateUnitBase, infix: "Unit", kind: apidesc.KindNamespace, read: read, manage: manage,
			resolve: resolveNamespacePath, approvalDefault: true,
		},
		{
			base: gateInstallationBase, infix: "Installation", kind: apidesc.KindServer,
			read: identity.ActionInstallationReadGates, manage: identity.ActionInstallationManageGates,
			resolve: resolveServer, approvalDefault: false,
		},
	}
}

// gateObjectResources returns the gates, the access limits, the approval rules,
// the approval default, the path sets and the ownership rules.
func gateObjectResources() []gateObjectResource {
	return []gateObjectResource{
		{
			segment: "gates", plural: "Gates", singular: "Gate", tag: tagGates,
			listBody: gateListSchema, listQuery: nil, itemBody: gateSchema,
			reasonQuery: true, matchRequired: false, single: false,
		},
		{
			segment:       "access-limits",
			plural:        "AccessLimits",
			singular:      "AccessLimit",
			tag:           tagAccessLimits,
			listBody:      accessLimitListSchema,
			listQuery:     nil,
			itemBody:      accessLimitSchema,
			reasonQuery:   false,
			matchRequired: false,
			single:        false,
		},
		{
			segment:       "approval-rules",
			plural:        "ApprovalRules",
			singular:      "ApprovalRule",
			tag:           tagApprovals,
			listBody:      approvalRuleListSchema,
			listQuery:     nil,
			itemBody:      approvalRuleSchema,
			reasonQuery:   false,
			matchRequired: false,
			single:        false,
		},
		{
			segment:       "approval-default",
			plural:        "",
			singular:      "ApprovalDefault",
			tag:           tagApprovals,
			listBody:      apidesc.NoBody,
			listQuery:     nil,
			itemBody:      approvalDefaultSchema,
			reasonQuery:   false,
			matchRequired: false,
			single:        true,
		},
		{
			segment:       "path-sets",
			plural:        "PathSets",
			singular:      "PathSet",
			tag:           tagPathSets,
			listBody:      pathSetListSchema,
			listQuery:     nil,
			itemBody:      pathSetSchema,
			reasonQuery:   true,
			matchRequired: true,
			single:        false,
		},
		{
			segment: "ownership-rules", plural: "OwnershipRules", singular: "OwnershipRule", tag: tagOwnershipRules,
			listBody: ownershipRuleListSchema, listQuery: ownershipPageParams(), itemBody: ownershipRuleSchema,
			reasonQuery: false, matchRequired: true, single: false,
		},
	}
}

// holds reports whether the scope level has the routes of the resource.
func (sc *gateObjectScope) holds(res *gateObjectResource) bool {
	return !res.single || sc.approvalDefault
}

// gateObjectHandlers holds the handlers of one kind of object.
type gateObjectHandlers struct{ list, read, write, remove RouteHandler }

// gateObjectHandlers returns the handlers of each kind by its path segment. The
// handlers are bound here and not in gateObjectResources: the labels read the
// resources, and the handlers read the labels through queryOf.
func (h *Handler) gateObjectHandlers() map[string]gateObjectHandlers {
	return map[string]gateObjectHandlers{
		"gates": {h.listGates, h.readGate, h.writeGate, h.removeGate},
		"access-limits": {
			h.listAccessLimits, h.readAccessLimit, h.writeAccessLimit, h.removeAccessLimit,
		},
		"approval-rules": {
			h.listApprovalRules, h.readApprovalRule, h.writeApprovalRule, h.removeApprovalRule,
		},
		"approval-default": {nil, h.readApprovalDefault, h.writeApprovalDefault, h.removeApprovalDefault},
		"path-sets":        {h.listPathSets, h.readPathSet, h.writePathSet, h.removePathSet},
		"ownership-rules": {
			h.listOwnershipRules, h.readOwnershipRule, h.writeOwnershipRule, h.removeOwnershipRule,
		},
	}
}

// gateObjectRoutes returns the rows of the gates, the access limits, the
// approval rules, the approval defaults and the path sets of each scope level. A read needs
// the read action of its level, and a write needs the manage action of its
// level and a fresh sign-in. The handlers of the ownership rules ask for the
// sign-in themselves, because only some of their writes need it.
func (h *Handler) gateObjectRoutes() []Route {
	scopes, resources := gateObjectScopes(), gateObjectResources()
	routes := make([]Route, 0, len(scopes)*len(resources)*routesPerObject)

	bound := h.gateObjectHandlers()

	for i := range scopes {
		sc := &scopes[i]

		row := func(method, path string, action identity.Action, serve RouteHandler) Route {
			return Route{
				Method: method, Path: path, Scope: ScopeAuthorized, Actions: []identity.Action{action},
				Resolve: sc.resolve, ActionsFor: nil, OpaqueDenial: false, Serve: serve,
			}
		}

		fresh := func(serve RouteHandler) RouteHandler {
			return h.fresh(sc.manage, h.auditGateRefusal(sc.manage, serve))
		}

		stepInHandler := func(serve RouteHandler) RouteHandler {
			return h.auditGateRefusal(sc.manage, func(
				w http.ResponseWriter, r *http.Request, p identity.Principal, obj identity.Object,
			) {
				serve(w, r.WithContext(h.withFreshness(r.Context())), p, obj)
			})
		}

		for j := range resources {
			res := &resources[j]
			if !sc.holds(res) {
				continue
			}

			serve := bound[res.segment]
			guard := fresh

			if res.segment == tagOwnershipRules {
				guard = stepInHandler
			}

			path := sc.base + "/" + res.segment

			if res.single {
				routes = append(routes,
					row(http.MethodGet, path, sc.read, serve.read),
					row(http.MethodPut, path, sc.manage, fresh(serve.write)),
					row(http.MethodDelete, path, sc.manage, fresh(serve.remove)),
				)

				continue
			}

			item := path + "/{id}"

			routes = append(routes,
				row(http.MethodGet, path, sc.read, serve.list),
				row(http.MethodGet, item, sc.read, serve.read),
				row(http.MethodPut, item, sc.manage, guard(serve.write)),
				row(http.MethodDelete, item, sc.manage, guard(serve.remove)),
			)
		}
	}

	return routes
}

// gateObjectLabels returns the labels of the gate, access limit, approval rule,
// approval default and path set operations, by the pattern of the route.
func gateObjectLabels() map[string]apidesc.Label {
	reason := apidesc.StringParam("reason", "Why the object is deleted. "+
		"A final gate, and a path set that a final gate reads, need a reason to be deleted.")
	labels := map[string]apidesc.Label{}

	scopes, resources := gateObjectScopes(), gateObjectResources()

	for i := range scopes {
		sc := &scopes[i]

		for j := range resources {
			res := &resources[j]
			if !sc.holds(res) {
				continue
			}

			path := sc.base + "/" + res.segment
			name := sc.infix + res.singular

			match := apidesc.Label.WithIfMatch
			if res.matchRequired {
				match = apidesc.Label.WithIfMatchRequired
			}

			remove := match(apidesc.Name("delete"+name, res.tag)).WithKey().On(sc.kind).
				WithBodies(apidesc.NoBody, apidesc.NoBody)
			if res.reasonQuery {
				remove = remove.WithQuery(reason)
			}

			// A PUT takes no If-Match when it makes a new object, so the
			// header is never required on it.
			set := apidesc.Name("set"+name, res.tag).WithKey().WithIfMatch().WithCreateOnly().WithETag().On(sc.kind).
				WithBodies(res.itemBody, res.itemBody)
			get := apidesc.Name("get"+name, res.tag).WithETag().On(sc.kind).WithBodies(apidesc.NoBody, res.itemBody)

			if res.single {
				labels[apidesc.Pattern(http.MethodGet, path)] = get
				labels[apidesc.Pattern(http.MethodPut, path)] = set
				labels[apidesc.Pattern(http.MethodDelete, path)] = remove

				continue
			}

			item := path + "/{id}"

			labels[apidesc.Pattern(http.MethodGet, path)] = apidesc.Name("list"+sc.infix+res.plural, res.tag).
				On(sc.kind).WithQuery(res.listQuery...).WithBodies(apidesc.NoBody, res.listBody)
			labels[apidesc.Pattern(http.MethodGet, item)] = get
			labels[apidesc.Pattern(http.MethodPut, item)] = set
			labels[apidesc.Pattern(http.MethodDelete, item)] = remove
		}
	}

	return labels
}

// The bodies of the gate, access limit and path set operations.
//
//nolint:gochecknoglobals // Fixed values; Go has no constant structs.
var (
	gateSchema     = apidesc.Typed[gateBody]("Gate", apidesc.Named[checkedWithBody]("GateCheckedWith"))
	gateListSchema = apidesc.Typed[gateListBody](
		"ListGatesResponse", apidesc.Named[gateBody]("Gate"), apidesc.Named[checkedWithBody]("GateCheckedWith"),
	)
	accessLimitSchema     = apidesc.Typed[accessLimitBody]("AccessLimit")
	accessLimitListSchema = apidesc.Typed[accessLimitListBody](
		"ListAccessLimitsResponse", apidesc.Named[accessLimitBody]("AccessLimit"),
	)
	ownershipRuleSchema = apidesc.Typed[ownershipRuleBody](
		"OwnershipRule", apidesc.Named[ownershipEntryBody]("OwnershipEntry"),
		apidesc.Named[approversBody]("Approvers"),
	)
	ownershipRuleListSchema = apidesc.Typed[ownershipRuleListBody](
		"ListOwnershipRulesResponse", apidesc.Named[ownershipRuleBody]("OwnershipRule"),
		apidesc.Named[ownershipEntryBody]("OwnershipEntry"), apidesc.Named[approversBody]("Approvers"),
	)
	pathSetSchema     = apidesc.Typed[pathSetBody]("PathSet")
	pathSetListSchema = apidesc.Typed[pathSetListBody]("ListPathSetsResponse", apidesc.Named[pathSetBody]("PathSet"))
)

// checkedWithBody names the engine and the fact schema that a gate passed at
// its last save.
//
// Contract: never remove or rename these fields. The console reads only this
// API, and it updates on its own schedule.
type checkedWithBody struct {
	Engine string `json:"engine"`
	Schema string `json:"schema"`
}

// gateBody is a gate on the wire. ID, Version and CheckedWith are set on an
// answer and refused or ignored on a request: the path names the ID, the
// If-Match header carries the expected version, and the server sets
// CheckedWith. Reason is read on a request only: the reason of a change that
// makes a final gate weaker. An empty mode means evaluate, and an empty
// onError means fail.
//
// Contract: never remove or rename these fields. The console reads only this
// API, and it updates on its own schedule.
type gateBody struct {
	ID            string `json:"id,omitempty"`
	DecisionPoint string `json:"decisionPoint"`
	Condition     string `json:"condition"`
	Unless        string `json:"unless"`
	Outcome       string `json:"outcome"`
	Message       string `json:"message"`
	Mode          string `json:"mode"`
	OnError       string `json:"onError"`
	Final         bool   `json:"final"`
	Reason        string `json:"reason,omitempty"`
	// AcceptHeldLocks is a field of a request only: the save of a gate at
	// state.write goes on while tool locks are held in its scope.
	AcceptHeldLocks bool             `json:"acceptHeldLocks,omitempty"`
	CheckedWith     *checkedWithBody `json:"checkedWith,omitempty"`
	Version         int64            `json:"version,omitempty"`
	// Warnings is a field of the answer of a save only: each entry names facts
	// without which the gate cannot match.
	Warnings []string `json:"warnings,omitempty"`
}

// gateListBody is the answer of the list route of the gates.
type gateListBody struct {
	Gates []gateBody `json:"gates"`
}

// accessLimitBody is an access limit on the wire. ID and Version are set on an
// answer: the path names the ID, and the If-Match header carries the expected
// version.
//
// Contract: never remove or rename these fields. The console reads only this
// API, and it updates on its own schedule.
type accessLimitBody struct {
	ID      string `json:"id,omitempty"`
	Policy  string `json:"policy"`
	Version int64  `json:"version,omitempty"`
}

// accessLimitListBody is the answer of the list route of the access limits.
type accessLimitListBody struct {
	AccessLimits []accessLimitBody `json:"accessLimits"`
}

func gateOf(g gate.Gate) gateBody {
	var checked *checkedWithBody
	if g.CheckedWith.Engine != "" {
		checked = &checkedWithBody{Engine: g.CheckedWith.Engine, Schema: g.CheckedWith.Schema.String()}
	}

	return gateBody{
		ID: string(g.ID), DecisionPoint: string(g.DecisionPoint), Condition: g.Condition, Unless: g.Unless,
		Outcome: string(g.Outcome), Message: g.Message, Mode: string(g.Mode), OnError: string(g.OnError),
		Final: g.Final, Reason: "", AcceptHeldLocks: false, CheckedWith: checked, Version: g.Version,
		Warnings: nil,
	}
}

func accessLimitOf(l gate.AccessLimit) accessLimitBody {
	return accessLimitBody{ID: string(l.ID), Policy: l.Policy, Version: l.Version}
}

// gateScopeOf returns the scope that the path names: the installation when obj
// is the installation, else the namespace of obj, or one of its collections,
// or one of its units. A name that is not valid
// answers 400 before any store call.
func gateScopeOf(r *http.Request, obj identity.Object) (gate.Scope, error) {
	if obj.IsServer() {
		// Defense in depth: no route of the installation has a collection or
		// a unit in its path, and the service refuses a scope that a level
		// does not hold too. This check stays so that a new row cannot name
		// a narrower scope on the installation object.
		if r.PathValue("collection") != "" || r.PathValue("tool") != "" {
			return gate.Scope{}, fmt.Errorf(
				"%w: the installation has no collection or unit scope", identity.ErrInvalidObject,
			)
		}

		return gate.InstallationScope(), nil
	}

	ns := obj.Namespace()

	if c := r.PathValue("collection"); c != "" {
		name, err := collection.ParseName(c)
		if err != nil {
			return gate.Scope{}, fmt.Errorf("%w: collection %q", identity.ErrInvalidObject, c)
		}

		return withExpectedID(r, gate.CollectionScope(ns, name))
	}

	if tool := r.PathValue("tool"); tool != "" {
		scope, err := gate.UnitScope(ns, tool, r.PathValue("name"))
		if err != nil {
			return gate.Scope{}, fmt.Errorf("%w: unit %q of the tool %q", identity.ErrInvalidObject,
				r.PathValue("name"), tool)
		}

		return withExpectedID(r, scope)
	}

	return gate.NamespaceScope(ns), nil
}

// objectIDOf reads the ID of a gate or an access limit from the path. An ID
// that does not match the grammar answers 422. A request never names the ID of
// a gate that only the server makes.
func objectIDOf(r *http.Request) (gate.ID, error) {
	return gate.ParseID(r.PathValue("id"))
}

// listGates serves GET {scope}/gates. It lists the gates stored at the scope,
// not the gates of a wider scope.
func (h *Handler) listGates(w http.ResponseWriter, r *http.Request, _ identity.Principal, obj identity.Object) {
	h.serveObjectList(w, r, obj, func(ctx context.Context, scope gate.Scope) (any, error) {
		gates, err := h.gates.Gates(ctx, scope)
		if err != nil {
			return nil, err
		}

		out := gateListBody{Gates: make([]gateBody, 0, len(gates))}
		for i := range gates {
			out.Gates = append(out.Gates, gateOf(gates[i]))
		}

		return out, nil
	})
}

// serveObjectList answers a list route: it reads the scope of the path, asks
// list for the body of the answer, and writes it.
func (h *Handler) serveObjectList(
	w http.ResponseWriter, r *http.Request, obj identity.Object,
	list func(context.Context, gate.Scope) (any, error),
) {
	ctx := r.Context()

	scope, err := gateScopeOf(r, obj)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	out, err := list(ctx, scope)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	h.writeJSON(ctx, w, http.StatusOK, out)
}

// readGate serves GET {scope}/gates/{id}.
func (h *Handler) readGate(w http.ResponseWriter, r *http.Request, _ identity.Principal, obj identity.Object) {
	ctx := r.Context()

	scope, id, err := h.gateObjectKey(r, obj)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	g, err := h.gates.Gate(ctx, scope, id)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	w.Header().Set("ETag", etag(g.Version))
	h.writeJSON(ctx, w, http.StatusOK, gateOf(g))
}

// gateObjectKey reads the scope and the ID of the path.
func (h *Handler) gateObjectKey(r *http.Request, obj identity.Object) (gate.Scope, gate.ID, error) {
	scope, err := gateScopeOf(r, obj)
	if err != nil {
		return gate.Scope{}, "", err
	}

	id, err := objectIDOf(r)
	if err != nil {
		return gate.Scope{}, "", err
	}

	return scope, id, nil
}

// writeGate serves PUT {scope}/gates/{id}. It answers 200 with the stored gate.
// With If-Match, the write replaces that version only. Without it, the write
// replaces the stored gate, or creates it. With If-None-Match: *, it only
// creates the gate. The body names no ID: the path names it.
func (h *Handler) writeGate(
	w http.ResponseWriter, r *http.Request, p identity.Principal, obj identity.Object,
) {
	// The answer is made in the transaction of the write, so putGate fills the
	// warnings before that.
	var warnings []string

	serveGateSet(h, w, r, p, gateSet[gate.Gate]{
		object: obj,
		put: func(w http.ResponseWriter, r *http.Request) (gate.Gate, error) {
			return h.putGate(w, r, gateCall{principal: p, object: obj, warnings: &warnings})
		},
		answer: func(stored gate.Gate) (idempotency.Answer, error) { return gateAnswer(stored, warnings) },
		refuse: h.refuseGate,
	})
}

// gateCall is one request to save a gate.
type gateCall struct {
	principal identity.Principal
	object    identity.Object
	// warnings gets the warnings of the answer before the write starts.
	warnings *[]string
}

// putGate reads, checks and stores the gate of the request r.
func (h *Handler) putGate(w http.ResponseWriter, r *http.Request, c gateCall) (gate.Gate, error) {
	ctx := r.Context()

	scope, id, err := h.gateObjectKey(r, c.object)
	if err != nil {
		return gate.Gate{}, err
	}

	var in gateBody
	if decodeErr := decodeGateBody(w, r, &in); decodeErr != nil {
		return gate.Gate{}, decodeErr
	}

	if in.ID != "" || in.Warnings != nil {
		return gate.Gate{}, errInvalidBody
	}

	g := gateFrom(scope, id, in)

	want, err := h.expectedVersion(r, func() (int64, error) {
		cur, getErr := h.gates.Gate(ctx, scope, id)

		return cur.Version, getErr
	})
	if err != nil {
		return gate.Gate{}, err
	}

	held, err := h.heldLocksOf(ctx, g)
	if err != nil {
		return gate.Gate{}, err
	}

	// A held lock was taken under the gates of its time, and a new gate does
	// not change it. So the save goes on only when the request accepts the
	// held locks, and its entry names each one.
	if len(held) > 0 && !in.AcceptHeldLocks {
		return gate.Gate{}, &heldLocksError{locks: held}
	}

	entry := gateEntry(r, c.principal, c.object)
	entry.Changes = gate.HeldLockChanges(g.ID, heldLockLines(held))

	*c.warnings = h.gateWarnings(ctx, g)

	stored, err := h.gates.PutGate(ctx, g, want.prev, in.Reason, entry)
	if err != nil {
		return gate.Gate{}, want.failure(err)
	}

	return stored, nil
}

// gateWarnings returns the warnings of the answer of a save of g. The save checks g
// again and refuses a gate that is not valid, so that is no fault here. After another
// error the save can still store the gate, and the answer says what the author misses.
func (h *Handler) gateWarnings(ctx context.Context, g gate.Gate) []string {
	warnings, err := h.gates.GateWarnings(ctx, g)
	if err == nil {
		return warnings
	}

	if !errors.Is(err, gate.ErrInvalid) && !errors.Is(err, gate.ErrLimit) {
		h.logger.WarnContext(ctx, "the check of a gate for facts that it needs failed",
			slog.String("gate", string(g.ID)), slog.String("error", err.Error()))
	}

	return []string{"The server stored the gate, but it could not find out which facts the gate needs to match."}
}

// gateFrom builds the gate of a request body. The values are not checked
// here: the service checks each one, and the engine checks the policy.
func gateFrom(scope gate.Scope, id gate.ID, in gateBody) gate.Gate {
	mode := gate.Mode(in.Mode)
	if in.Mode == "" {
		mode = gate.ModeEvaluate
	}

	onError := gate.OnError(in.OnError)
	if in.OnError == "" {
		onError = gate.OnErrorFail
	}

	return gate.Gate{
		Scope: scope, ID: id, Version: 0, DecisionPoint: gate.DecisionPoint(in.DecisionPoint),
		Condition: in.Condition, Unless: in.Unless, Outcome: gate.Outcome(in.Outcome), Message: in.Message,
		Mode: mode, OnError: onError, Final: in.Final, CheckedWith: gate.CheckedWith{
			Engine: "", Schema: gate.SchemaVersion{Subject: "", Major: 0, Minor: 0},
		}, State: "", Reads: nil,
	}
}

// removeGate serves DELETE {scope}/gates/{id}. It answers 204. The query
// parameter reason holds the reason that a final gate needs to be deleted.
func (h *Handler) removeGate(
	w http.ResponseWriter, r *http.Request, p identity.Principal, obj identity.Object,
) {
	h.serveGateRemove(w, r, p, gateRemove{
		object: obj, refuse: h.refuseGate,
		remove: func(r *http.Request) error { return h.deleteGate(r, p, obj) },
	})
}

// deleteGate deletes the gate of the request r.
func (h *Handler) deleteGate(
	r *http.Request, p identity.Principal, obj identity.Object,
) error {
	ctx := r.Context()

	scope, id, err := h.gateObjectKey(r, obj)
	if err != nil {
		return err
	}

	version, err := h.existingVersion(r, func() (int64, error) {
		cur, getErr := h.gates.Gate(ctx, scope, id)

		return cur.Version, getErr
	})
	if err != nil {
		return err
	}

	ref := gate.ObjectRef{Scope: scope, ID: id, Version: version}
	return h.gates.DeleteGate(ctx, ref, queryOf(r).Get("reason"), gateEntry(r, p, obj))
}

// listAccessLimits serves GET {scope}/access-limits. It lists the access limits
// stored at the scope, not those of a wider scope.
func (h *Handler) listAccessLimits(
	w http.ResponseWriter, r *http.Request, _ identity.Principal, obj identity.Object,
) {
	h.serveObjectList(w, r, obj, func(ctx context.Context, scope gate.Scope) (any, error) {
		limits, err := h.gates.AccessLimits(ctx, scope)
		if err != nil {
			return nil, err
		}

		out := accessLimitListBody{AccessLimits: make([]accessLimitBody, 0, len(limits))}
		for i := range limits {
			out.AccessLimits = append(out.AccessLimits, accessLimitOf(limits[i]))
		}

		return out, nil
	})
}

// readAccessLimit serves GET {scope}/access-limits/{id}.
func (h *Handler) readAccessLimit(
	w http.ResponseWriter, r *http.Request, _ identity.Principal, obj identity.Object,
) {
	ctx := r.Context()

	scope, id, err := h.gateObjectKey(r, obj)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	l, err := h.gates.AccessLimit(ctx, scope, id)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	w.Header().Set("ETag", etag(l.Version))
	h.writeJSON(ctx, w, http.StatusOK, accessLimitOf(l))
}

// writeAccessLimit serves PUT {scope}/access-limits/{id}. The version rules
// follow writeGate.
func (h *Handler) writeAccessLimit(
	w http.ResponseWriter, r *http.Request, p identity.Principal, obj identity.Object,
) {
	serveGateSet(h, w, r, p, gateSet[gate.AccessLimit]{
		object: obj,
		put: func(w http.ResponseWriter, r *http.Request) (gate.AccessLimit, error) {
			return h.putAccessLimit(w, r, p, obj)
		},
		answer: accessLimitAnswer,
		refuse: h.refuseGate,
	})
}

// putAccessLimit reads, checks and stores the access limit of the request r.
func (h *Handler) putAccessLimit(
	w http.ResponseWriter, r *http.Request, p identity.Principal, obj identity.Object,
) (gate.AccessLimit, error) {
	ctx := r.Context()

	scope, id, err := h.gateObjectKey(r, obj)
	if err != nil {
		return gate.AccessLimit{}, err
	}

	var in accessLimitBody
	if decodeErr := decodeGateBody(w, r, &in); decodeErr != nil {
		return gate.AccessLimit{}, decodeErr
	}

	if in.ID != "" {
		return gate.AccessLimit{}, errInvalidBody
	}

	// Defense in depth: PutAccessLimit checks the groups of the limit too,
	// for each save path. This check stays so that the refusal of an author
	// who may not manage groups has its own audit reason, and so that the
	// handler does not rely on the port of the service.
	if groupErr := h.checkLimitGroups(r, p, obj, scope, in.Policy); groupErr != nil {
		return gate.AccessLimit{}, groupErr
	}

	want, err := h.expectedVersion(r, func() (int64, error) {
		cur, getErr := h.gates.AccessLimit(ctx, scope, id)

		return cur.Version, getErr
	})
	if err != nil {
		return gate.AccessLimit{}, err
	}

	l := gate.AccessLimit{Scope: scope, ID: id, Version: 0, Policy: in.Policy}

	stored, err := h.gates.PutAccessLimit(ctx, l, want.prev, p, gateEntry(r, p, obj))
	if err != nil {
		return gate.AccessLimit{}, want.failure(err)
	}

	return stored, nil
}

// checkLimitGroups checks the groups that the text of an access limit names:
// the author may manage groups, and each group ID exists. The refusal of an
// author who may not manage groups is recorded as a denial.
func (h *Handler) checkLimitGroups(
	r *http.Request, p identity.Principal, obj identity.Object, scope gate.Scope, policy string,
) error {
	ctx := r.Context()

	if err := h.checkLimitGroupReach(r, p, obj, scope, policy); err != nil {
		return err
	}

	if err := h.limitGroupsExist(ctx, policy); err != nil {
		return err
	}

	// A text that LimitGroupDirections refuses is not decided here: the save
	// below refuses it with the membership rule or a diagnostic, and that
	// answer comes before the check of the principals.
	if _, shapeErr := cedargo.LimitGroupDirections(policy); shapeErr == nil {
		return h.limitPrincipalsExist(ctx, policy)
	}

	return nil
}

// checkLimitGroupReach refuses a text that names a group when p may not
// manage groups. A text that LimitGroupDirections refuses is not decided
// here: it goes to PutAccessLimit, whose check refuses each such text too,
// with the membership rule or a diagnostic.
func (h *Handler) checkLimitGroupReach(
	r *http.Request, p identity.Principal, obj identity.Object, scope gate.Scope, policy string,
) error {
	if groups, err := cedargo.LimitGroupDirections(policy); err == nil && len(groups) > 0 {
		return h.refuseUnmanagedGroups(r, p, obj, scope)
	}

	return nil
}

// refuseUnmanagedGroups refuses p when p may not manage groups, and records
// the refusal as a denial. A decision that fails is no refusal of the author:
// it returns an error that wraps gate.ErrUnavailable, and the audit wrapper
// of the route records it with the outcome failure.
func (h *Handler) refuseUnmanagedGroups(
	r *http.Request, p identity.Principal, obj identity.Object, scope gate.Scope,
) error {
	ctx := r.Context()

	reachErr := h.limitGroupReach(ctx, p)
	if reachErr == nil || !errors.Is(reachErr, gate.ErrLimitGroupReach) {
		return reachErr
	}

	action := identity.ActionNamespaceManageGates
	if scope.Level() == gate.LevelInstallation {
		action = identity.ActionInstallationManageGates
	}

	h.guard.Record(ctx, r, p, denials.Denial{
		Action:       action,
		Object:       obj,
		Reason:       "access limit names a group that the author cannot manage",
		ReasonWithin: nil,
		Window:       0,
	})
	noteGateRefusalAudited(ctx)

	return reachErr
}

// limitPrincipalsExist checks that each principal that the text of an access
// limit names by ID is a principal that exists. A limit names a principal by
// the stable ID of its record, so an ID that no principal has would name no
// one: an exemption or a forbid that was meant for a principal would hold for
// nobody, and the save refuses it instead. It returns gate.ErrInvalid for such
// an ID. A text that LimitPrincipalIDs refuses is not decided here: the save
// below refuses it with its own error.
func (h *Handler) limitPrincipalsExist(ctx context.Context, policy string) error {
	ids, err := cedargo.LimitPrincipalIDs(policy)
	if err != nil {
		// Not decided here: the save below refuses the text with its own error.
		ids = nil
	}

	for _, id := range ids {
		_, getErr := h.principals.GetPrincipal(ctx, id)
		if errors.Is(getErr, principal.ErrNotFound) {
			return fmt.Errorf("%w: the access limit names the principal %q, and no principal has this ID",
				gate.ErrInvalid, id)
		}

		if getErr != nil {
			return fmt.Errorf("read the principal %q of the access limit: %w", id, getErr)
		}
	}

	return nil
}

// limitGroupsExist checks that each group that the text of an access limit
// names by ID is a group that exists. A limit names a group by its stable ID,
// so an ID that no group has would name no one: a forbid that was meant to hold
// for a group would hold for nobody, and the save refuses it instead. It
// returns gate.ErrInvalid for such an ID. A text that LimitGroupDirections
// refuses is not decided here: the save below refuses it with its own error.
func (h *Handler) limitGroupsExist(ctx context.Context, policy string) error {
	groups, err := cedargo.LimitGroupDirections(policy)
	if err != nil {
		// Not decided here: the save below refuses the text with its own error.
		groups = nil
	}

	for _, id := range slices.Sorted(maps.Keys(groups)) {
		_, getErr := h.principals.GetGroup(ctx, id)
		if errors.Is(getErr, principal.ErrNotFound) {
			return fmt.Errorf("%w: the access limit names the group %q, and no group has this ID", gate.ErrInvalid, id)
		}

		if getErr != nil {
			return fmt.Errorf("read the group %q of the access limit: %w", id, getErr)
		}
	}

	return nil
}

// limitGroupReach checks that p may manage the groups of the installation,
// which an access limit that names a group can freeze. It returns nil for the
// bootstrap administrator and for a caller whom the access decision allows to
// manage the groups of the installation.
func (h *Handler) limitGroupReach(ctx context.Context, p identity.Principal) error {
	if p.Admin {
		return nil
	}

	err := h.authz.Authorize(ctx, p, identity.ActionServerManageGroups, identity.ServerObject())
	switch {
	case err == nil:
		return nil
	case errors.Is(err, identity.ErrDenied):
		return gate.ErrLimitGroupReach
	default:
		// The decision failed: an internal error, not a refusal of the
		// author. It still refuses the save.
		return fmt.Errorf("%w: decide whether the author may manage groups: %w", gate.ErrUnavailable, err)
	}
}

// objectRemoval says how removeObject reads and deletes one kind of object.
type objectRemoval struct {
	// key reads the scope and the ID of the path.
	key func(r *http.Request, obj identity.Object) (gate.Scope, gate.ID, error)
	// version returns the stored version of the object, or gate.ErrNotFound.
	version func(ctx context.Context, scope gate.Scope, id gate.ID) (int64, error)
	// remove deletes the object that ref names.
	remove func(ctx context.Context, ref gate.ObjectRef, e audit.Entry) error
}

// removeObject serves a DELETE of one object. It checks the scope and the ID
// before any store call, reads the version that the delete removes (the
// If-Match version, else the stored one), and answers 204.
func (h *Handler) removeObject(
	w http.ResponseWriter, r *http.Request, p identity.Principal, obj identity.Object, spec objectRemoval,
) {
	h.serveGateRemove(w, r, p, gateRemove{
		object: obj, refuse: h.refuseGate,
		remove: func(r *http.Request) error { return h.deleteObject(r, p, obj, spec) },
	})
}

// deleteObject deletes the object of the request r.
func (h *Handler) deleteObject(
	r *http.Request, p identity.Principal, obj identity.Object, spec objectRemoval,
) error {
	ctx := r.Context()

	scope, id, err := spec.key(r, obj)
	if err != nil {
		return err
	}

	version, err := h.existingVersion(r, func() (int64, error) { return spec.version(ctx, scope, id) })
	if err != nil {
		return err
	}

	ref := gate.ObjectRef{Scope: scope, ID: id, Version: version}
	return spec.remove(ctx, ref, gateEntry(r, p, obj))
}

// removeAccessLimit serves DELETE {scope}/access-limits/{id}. It answers 204.
func (h *Handler) removeAccessLimit(
	w http.ResponseWriter, r *http.Request, p identity.Principal, obj identity.Object,
) {
	h.removeObject(w, r, p, obj, objectRemoval{
		key: h.gateObjectKey,
		version: func(ctx context.Context, scope gate.Scope, id gate.ID) (int64, error) {
			cur, err := h.gates.AccessLimit(ctx, scope, id)

			return cur.Version, err
		},
		remove: h.gates.DeleteAccessLimit,
	})
}
