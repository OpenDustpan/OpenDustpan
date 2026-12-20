package changeorders

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"unicode/utf8"

	"opendustpan.org/opendustpan/internal/api/refusal"
	"opendustpan.org/opendustpan/internal/api/route"
	"opendustpan.org/opendustpan/internal/changeordersvc"
	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/pkg/changeorder"
	"opendustpan.org/opendustpan/pkg/identity"
	coreinventory "opendustpan.org/opendustpan/pkg/inventory"
	"opendustpan.org/opendustpan/pkg/ipallow"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// Scope names how a route is protected. Every route declares one explicitly
// and the route test enforces the meaning of each value.
type Scope int

const (
	// ScopePublic serves without sign-in. This API has no such route.
	ScopePublic Scope = iota + 1
	// ScopeAuthorized needs a signed-in principal and the Authorizer to allow
	// the checks of the route before the handler runs.
	ScopeAuthorized
)

// Target names what the path of a route points at.
type Target int

const (
	// TargetNamespace is the namespace of the path. A create also names its
	// units in the body.
	TargetNamespace Target = iota + 1
	// TargetOrder is the change order of the path.
	TargetOrder
)

// RouteHandler serves a route after the wrapper has authenticated and
// authorized it.
type RouteHandler func(w http.ResponseWriter, r *http.Request, p identity.Principal, t *target)

// Route declares one endpoint. NewHandler registers every route from the
// table that buildRoutes returns, so a route without a row is never served.
//
// The wrapper runs the checks in this order:
//
//  1. NamespaceActions on the namespace of the path. A refusal answers as an
//     unknown namespace, or as an unknown change order for a route of one
//     change order.
//  2. Reads on each unit: the units of the change order of the path, or the
//     units of the body of a create. A refusal answers as an unknown change
//     order, or, for a create, as an unknown unit ID with its index.
//  3. Actions on each unit. A refusal answers 403 with the action, because
//     the caller can already read each unit.
//
// The service checks each of them again.
type Route struct {
	Method string
	Path   string
	Scope  Scope
	Target Target
	// NamespaceActions lists the actions on the namespace of the path.
	NamespaceActions []identity.Action
	// Reads lists the read actions on each unit.
	Reads []identity.Action
	// Actions lists the other actions on each unit.
	Actions []identity.Action
	// Filters lists the read actions that the service checks on each unit of
	// each item of a list. It is documentation: the wrapper does not check it.
	Filters []identity.Action
	// IdempotencyKey is true for a route that takes the Idempotency-Key
	// header.
	IdempotencyKey bool
	// ETag is true for a route whose answer has the ETag header.
	ETag  bool
	Serve RouteHandler
}

const (
	ordersPath = "/api/dustpan/v1/namespaces/{namespace}/change-orders"
	orderPath  = ordersPath + "/{id}"
	closePath  = orderPath + "/close"
)

// buildRoutes returns the route table. It is the single source of the
// patterns that NewHandler registers and of what each pattern enforces.
func (h *Handler) buildRoutes() []Route {
	nsRead := []identity.Action{identity.ActionNamespaceRead}
	read := []identity.Action{identity.ActionChangeOrderRead}
	author := []identity.Action{identity.ActionChangeOrderAuthor}

	return []Route{
		{
			Method: http.MethodPost, Path: ordersPath, Scope: ScopeAuthorized, Target: TargetNamespace,
			NamespaceActions: nsRead, Reads: read, Actions: author, Filters: nil,
			IdempotencyKey: true, ETag: true, Serve: h.create,
		},
		{
			Method: http.MethodGet, Path: ordersPath, Scope: ScopeAuthorized, Target: TargetNamespace,
			NamespaceActions: nsRead, Reads: nil, Actions: nil, Filters: read,
			IdempotencyKey: false, ETag: false, Serve: h.list,
		},
		{
			Method: http.MethodGet, Path: orderPath, Scope: ScopeAuthorized, Target: TargetOrder,
			NamespaceActions: nsRead, Reads: read, Actions: nil, Filters: nil,
			IdempotencyKey: false, ETag: true, Serve: h.get,
		},
		{
			Method: http.MethodPost, Path: closePath, Scope: ScopeAuthorized, Target: TargetOrder,
			NamespaceActions: nsRead, Reads: read, Actions: author, Filters: nil,
			IdempotencyKey: true, ETag: true, Serve: h.closeOrder,
		},
	}
}

// Routes returns a copy of the route table. The action lists are copied too,
// so callers cannot mutate handler state through the result.
func (h *Handler) Routes() []Route {
	out := make([]Route, len(h.routes))
	for i := range h.routes {
		out[i] = h.routes[i]
		out[i].NamespaceActions = append([]identity.Action(nil), h.routes[i].NamespaceActions...)
		out[i].Reads = append([]identity.Action(nil), h.routes[i].Reads...)
		out[i].Actions = append([]identity.Action(nil), h.routes[i].Actions...)
		out[i].Filters = append([]identity.Action(nil), h.routes[i].Filters...)
	}

	return out
}

// target is what the path and the body of a request point at, found before
// the checks of the route.
type target struct {
	ns namespace.Namespace
	// order is the change order of the path, for a route of one change
	// order.
	order changeorder.Order
	// units are the units that the reads and the actions of the route apply
	// to.
	units []identity.Object
	// create is the body of a create.
	create *createBody
}

// enforce wraps one route table row: it authenticates, finds the target,
// runs the checks in the order of Route, and only then runs the handler.
func (h *Handler) enforce(rt Route) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		g := route.Guard{Tokens: h.authn, Sessions: h.sessions, Refusals: h.guard, Addresses: h.addresses}

		p, caller, err := g.Authenticate(r)
		if err != nil {
			h.writeError(ctx, w, err)

			return
		}

		ctx = route.WithCaller(ctx, caller)
		r = r.WithContext(ctx)

		if err = h.checkAddress(ctx, r, p); err != nil {
			h.writeError(ctx, w, err)

			return
		}

		t, err := h.authorize(w, r, p, rt)
		if err != nil {
			h.writeError(ctx, w, err)

			return
		}

		rt.Serve(w, r, p, t)
	}
}

// errNoNamespaceAction reports a route row with no namespace action.
var errNoNamespaceAction = errors.New("the route declares no namespace action")

// authorize finds the target of the request and runs the checks of rt.
func (h *Handler) authorize(w http.ResponseWriter, r *http.Request, p identity.Principal, rt Route) (*target, error) {
	notFound := namespace.ErrNotFound
	if rt.Target == TargetOrder {
		notFound = changeorder.ErrNotFound
	}

	ns, err := h.resolveNamespace(r, notFound)
	if err != nil {
		return nil, err
	}

	nsObj := identity.NamespaceObject(ns.Name)

	// Defense in depth: a row with no check would serve with no action.
	// The route test refuses such a row too; this check stays so that a new
	// row fails closed.
	if len(rt.NamespaceActions) == 0 {
		return nil, fmt.Errorf("%w: %s %s", errNoNamespaceAction, rt.Method, rt.Path)
	}

	for _, action := range rt.NamespaceActions {
		if readErr := h.readCheck(r, p, action, nsObj, notFound); readErr != nil {
			return nil, readErr
		}
	}

	t := &target{ns: ns, order: changeorder.Order{}, units: nil, create: nil}

	switch {
	case rt.Target == TargetOrder:
		if orderErr := h.resolveOrder(r, t); orderErr != nil {
			return nil, orderErr
		}
	case rt.Method == http.MethodPost:
		if bodyErr := h.resolveCreate(w, r, t); bodyErr != nil {
			return nil, bodyErr
		}
	default:
		// A list: the service filters each change order by its units.
	}

	if unitErr := h.checkUnits(r, p, rt, t); unitErr != nil {
		return nil, unitErr
	}

	return t, nil
}

// checkUnits checks the reads of rt on each unit of t, and then its
// actions. For a create, a refused read answers as an unknown unit ID with
// its index, never 403, so the handler never tells that a unit ID exists.
func (h *Handler) checkUnits(r *http.Request, p identity.Principal, rt Route, t *target) error {
	ctx := r.Context()

	for i := range t.units {
		notFound := changeorder.ErrNotFound
		if t.create != nil {
			notFound = changeordersvc.UnitNotUsable(i)
		}

		for _, action := range rt.Reads {
			if err := h.readCheck(r, p, action, t.units[i], notFound); err != nil {
				return err
			}
		}
	}

	for i := range t.units {
		for _, action := range rt.Actions {
			if err := h.guard.Authorize(ctx, r, p, action, t.units[i]); err != nil {
				return fmt.Errorf("authorize %s: %w", action, err)
			}
		}
	}

	return nil
}

// readCheck checks a read action on obj. A refusal answers notFound, except
// a refusal of the IP allowlist, which keeps its own 403. The recorder writes
// the denial entry.
func (h *Handler) readCheck(
	r *http.Request, p identity.Principal, action identity.Action, obj identity.Object, notFound error,
) error {
	err := h.guard.Authorize(r.Context(), r, p, action, obj)

	switch {
	case err == nil:
		return nil
	case errors.Is(err, ipallow.ErrAddressNotAllowed):
		return fmt.Errorf("authorize %s: %w", action, err)
	case errors.Is(err, identity.ErrDenied):
		return notFound
	default:
		return fmt.Errorf("authorize %s: %w", action, err)
	}
}

// resolveNamespace finds the namespace of the path. A name that is not valid
// and an unknown namespace answer notFound.
func (h *Handler) resolveNamespace(r *http.Request, notFound error) (namespace.Namespace, error) {
	name, err := namespace.ParseName(r.PathValue("namespace"))
	if err != nil {
		return namespace.Namespace{}, notFound
	}

	ns, err := h.namespaces.Get(r.Context(), name)
	if errors.Is(err, namespace.ErrNotFound) {
		return namespace.Namespace{}, notFound
	}

	if err != nil {
		return namespace.Namespace{}, fmt.Errorf("get namespace: %w", err)
	}

	return ns, nil
}

// resolveOrder finds the change order of the path in the namespace of t. An
// ID that is not valid, an unknown ID and a change order of another
// namespace answer changeorder.ErrNotFound alike.
func (h *Handler) resolveOrder(r *http.Request, t *target) error {
	id, err := changeorder.ParseID(r.PathValue("id"))
	if err != nil {
		return changeorder.ErrNotFound
	}

	o, err := h.orders.GetChangeOrder(r.Context(), id)
	if err != nil {
		return fmt.Errorf("get change order: %w", err)
	}

	// Defense in depth: the ID is unique in the installation, and the
	// service checks the namespace again. This check stays so that a change
	// order of another namespace never answers under this one.
	if o.Namespace() != t.ns.Name || o.ID() != id {
		return changeorder.ErrNotFound
	}

	t.order = o
	t.units = o.Current().Units()

	return nil
}

// resolveCreate reads the body of a create and resolves each unit ID to its
// unit in the namespace of t. An unknown unit ID, a deleted unit and a unit
// of another namespace answer changeordersvc.UnitNotUsable with the index,
// as a unit that the caller cannot read does.
func (h *Handler) resolveCreate(w http.ResponseWriter, r *http.Request, t *target) error {
	body, err := readBody[createBody](w, r)
	if err != nil {
		return err
	}

	if checkErr := body.check(); checkErr != nil {
		return checkErr
	}

	units := make([]identity.Object, 0, len(body.Units))

	for i, id := range body.Units {
		obj, err := h.resolveUnit(r.Context(), t.ns.Name, id)
		if errors.Is(err, errUnknownUnit) {
			return changeordersvc.UnitNotUsable(i)
		}

		if err != nil {
			return err
		}

		units = append(units, obj)
	}

	t.create = &body
	t.units = units

	return nil
}

// errUnknownUnit reports a unit ID that names no live unit of the namespace.
var errUnknownUnit = errors.New("unknown unit")

// maxUnitIDLength bounds a unit ID of a body. A longer value is no unit ID.
const maxUnitIDLength = 128

// resolveUnit returns the unit reference of the live unit id of ns, with its
// stable ID, or errUnknownUnit.
func (h *Handler) resolveUnit(ctx context.Context, ns namespace.Name, id string) (identity.Object, error) {
	if !ident.Valid(id, maxUnitIDLength) {
		return identity.Object{}, errUnknownUnit
	}

	entry, err := h.units.GetUnit(ctx, id)
	if errors.Is(err, coreinventory.ErrUnitNotFound) {
		return identity.Object{}, errUnknownUnit
	}

	if err != nil {
		return identity.Object{}, fmt.Errorf("get unit: %w", err)
	}

	// Defense in depth: the service and the store check the namespace of
	// each unit again. This check stays so that a unit of another namespace
	// is never checked as a unit of this one.
	if entry.Namespace != ns || entry.UnitID != id {
		return identity.Object{}, errUnknownUnit
	}

	obj, err := identity.UnitObject(entry.Tool, ns, entry.Name)
	if err != nil {
		return identity.Object{}, errUnknownUnit
	}

	return obj.WithUnitID(id), nil
}

// maxBody bounds the body of a create and of a close. A create has a title,
// a description of at most 16 KiB and 100 unit IDs: far less.
const maxBody = 64 << 10

// readBody decodes one JSON object of at most maxBody bytes, and puts the
// bytes back in the request, so that the idempotency middleware reads the
// same body. It refuses an unknown field, a second value and a body over the
// limit.
func readBody[T any](w http.ResponseWriter, r *http.Request) (T, error) {
	var v T

	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBody))
	if err != nil {
		return v, fmt.Errorf("%w: the request body is not readable or is over 64 KiB", errBody)
	}

	r.Body = io.NopCloser(bytes.NewReader(raw))

	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()

	if err = dec.Decode(&v); err != nil || dec.More() {
		return v, fmt.Errorf("%w: the request body must be one JSON object with known fields", errBody)
	}

	return v, nil
}

// createBody is the body of a create. A field that is not in this type fails
// the request.
type createBody struct {
	Title string   `json:"title"`
	Units []string `json:"units"`
	// Description is optional.
	Description string `dustpan:"optional" json:"description"`
}

// check checks the fields of a create body at the boundary. It refuses a
// value and does not change it.
//
// Defense in depth: the domain value checks each field again. This check
// stays so that a value that the server cannot keep is refused before
// another layer holds it.
func (b createBody) check() error {
	n := utf8.RuneCountInString(b.Title)

	switch {
	case !utf8.ValidString(b.Title) || n == 0 || n > changeorder.MaxTitle || strings.TrimSpace(b.Title) == "":
		return fmt.Errorf("%w: title: 1 to %d characters", changeorder.ErrInvalid, changeorder.MaxTitle)
	case ident.HasHidden(b.Title):
		return fmt.Errorf("%w: title: has a control or hidden character", changeorder.ErrInvalid)
	case len(b.Description) > changeorder.MaxDescription || !utf8.ValidString(b.Description) ||
		strings.ContainsRune(b.Description, 0):
		return fmt.Errorf(
			"%w: description: at most %d bytes of text",
			changeorder.ErrInvalid,
			changeorder.MaxDescription,
		)
	case len(b.Units) == 0 || len(b.Units) > changeorder.MaxUnits:
		return fmt.Errorf(
			"%w: units: %d units, want 1 to %d",
			changeorder.ErrInvalid,
			len(b.Units),
			changeorder.MaxUnits,
		)
	}

	return nil
}

// checkAddress refuses a client address that is outside the IP allowlist of
// the namespace in the path, before any lookup of the namespace or of the
// change order. The answer is the same 403 for a name that exists and for a
// name that does not exist. Every other result continues. It asks through
// Decide, which writes no entry, and writes the entry of a refusal itself.
// Before Decide, the address gate checks the address with no policy, so that
// a principal without read on the namespace, for example one with a grant on
// a unit only, gets the same 403.
//
// Defense in depth: the read check of the namespace checks the allowlist
// again on the found namespace. This check stays so that the order of the
// lookup never decides the answer.
func (h *Handler) checkAddress(ctx context.Context, r *http.Request, p identity.Principal) error {
	// An invalid name names no namespace and has no allowlist: the lookup
	// that follows answers 404 for it.
	name, parseErr := namespace.ParseName(r.PathValue("namespace"))
	if parseErr == nil {
		return h.checkNamespaceAddress(ctx, r, p, name)
	}

	return nil
}

// checkNamespaceAddress is the address check of checkAddress for the
// namespace name.
func (h *Handler) checkNamespaceAddress(
	ctx context.Context, r *http.Request, p identity.Principal, name namespace.Name,
) error {
	action := identity.ActionNamespaceRead
	obj := identity.NamespaceObject(name)

	if h.addresses != nil {
		if err := h.addresses.CheckAddress(ctx, name); err != nil {
			h.guard.Record(ctx, r, p, refusal.Denial{
				Action: action, Object: obj, Reason: refusal.ReasonFor(err), ReasonWithin: nil, Window: 0,
			})

			return fmt.Errorf("check address: %w", err)
		}
	}

	// Defense in depth: the address gate above asks no policy. This
	// decision stays so that a handler with no address gate still refuses
	// an address that the allowlist gate of the authorizer refuses.
	err := h.guard.Decide(ctx, p, action, obj)
	if err != nil && (errors.Is(err, ipallow.ErrAddressNotAllowed) || !errors.Is(err, identity.ErrDenied)) {
		h.guard.Record(ctx, r, p, refusal.Denial{
			Action: action, Object: obj, Reason: refusal.ReasonFor(err), ReasonWithin: nil, Window: 0,
		})

		return fmt.Errorf("authorize %s: %w", action, err)
	}

	return nil
}
