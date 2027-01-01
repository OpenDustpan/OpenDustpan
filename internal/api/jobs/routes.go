package jobs

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"opendustpan.org/opendustpan/internal/api/faultlog"
	"opendustpan.org/opendustpan/internal/api/refusal"
	"opendustpan.org/opendustpan/internal/api/route"
	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/internal/requestid"
	"opendustpan.org/opendustpan/internal/sessionauth"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/ipallow"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// Scope names how a route is protected. Every route declares one explicitly
// and the route test enforces the meaning of each value.
type Scope int

const (
	// ScopePublic serves without sign-in. Only routes on the public list may
	// use it. This API has none.
	ScopePublic Scope = iota + 1
	// ScopeAuthorized needs a signed-in principal and the Authorizer to allow
	// the checks of the route before the handler runs.
	ScopeAuthorized
)

// maxIDLength bounds the job ID of a path. A longer value is no job ID.
const maxIDLength = 64

// target is the object of a request, found before any authorization check:
// the namespace of the path, the job, and the unit reference of the job.
type target struct {
	proof        *verdictProof
	sessionOwner *string
	// signIn is the sign-in of the session that signed a verdict, or nil for a
	// request with no session.
	signIn *sessionauth.SignIn
	ns     namespace.Namespace
	job    job.Job
	obj    identity.Object
	// damaged is true when the stored row of the job cannot be read. The job
	// then holds the ID and the unit of the row only, and no other value.
	damaged bool
	// damagedState is the state column of the row of a damaged job, or "" when
	// the job is not damaged.
	damagedState job.State
	// deletedUnit is the stable ID of the unit of a damaged job when the unit
	// is deleted, else empty. The object of the request is then the namespace.
	deletedUnit string
}

// TargetResolver finds the object of a request. It answers errNotFound for
// an object that does not exist. It runs after the sign-in and before any
// authorization check.
type TargetResolver func(r *http.Request) (target, error)

// RouteHandler serves a route after the registration wrapper has
// authenticated and authorized it.
type RouteHandler func(w http.ResponseWriter, r *http.Request, p identity.Principal, t *target)

// Route declares one endpoint: its ServeMux pattern, how it is protected,
// the actions it needs, how to find its object, and how to serve it.
// NewHandler registers every route from the table that buildRoutes returns,
// so a route without a row is never served.
//
// The registration wrapper runs the checks in this order. A refusal of any
// of them answers the one 404 of an unknown job, so a caller learns nothing
// about a job that it cannot read:
//
//  1. identity.ActionNamespaceRead on the namespace of the path.
//  2. Reads on the unit of the job.
//  3. Actions on the unit of the job. A caller that may read the job already
//     knows that it exists, so a refusal of these answers 403.
//
// The handler of a route with Filters then checks them on each item.
type Route struct {
	// Method is the HTTP method, for example GET.
	Method string
	// Path is the ServeMux path pattern.
	Path string
	// Scope names how the route is protected.
	Scope Scope
	// Reads lists the read actions that the route needs on the unit of the
	// job.
	Reads []identity.Action
	// Actions lists the other actions that the route needs on the unit of the
	// job, after Reads. A refusal answers 403.
	Actions []identity.Action
	// Filters lists the read actions that the handler checks on the unit of
	// each item of its answer. The wrapper cannot check them: a list holds
	// many units. An item that the caller may not read is not in the answer.
	Filters []identity.Action
	// Writes lists the actions that the job service checks on the unit that
	// the request body names, before it does anything. The wrapper cannot
	// check them: the body names the unit, and the action depends on the
	// operation and the executor. The service checks them for its caller,
	// and the handler writes the audit entry of a refusal.
	Writes []identity.Action
	// IdempotencyKey says that the route takes the Idempotency-Key header.
	// The wrapper does not check the header: the handler of a route with the
	// flag reads it. A read without the flag ignores the header, because a
	// read has no effect to repeat. A write without the flag must refuse the
	// header with 400 in its handler, so that the server never ignores a key
	// without an error. TestHeaderFlagsMatchTheHandler checks the write case.
	IdempotencyKey bool
	// ETag says that the answer holds the ETag header: the version of the
	// job, in quotes.
	ETag bool
	// ServesDamaged says that the route serves a job whose stored row cannot
	// be read. Only the cancel route does. The wrapper answers every other
	// route with 409 and the code job.damaged, after the checks of Reads and
	// Actions, so that a caller who may not read the job gets the 404.
	ServesDamaged bool
	// Resolve finds the object of the request.
	Resolve TargetResolver
	// Serve handles the request after the wrapper has enforced the row.
	Serve RouteHandler
}

// artifactRoutes returns the routes that read the logs of a job.
func (h *Handler) artifactRoutes() []Route {
	return []Route{
		{
			Method: http.MethodGet, Path: logPath,
			Scope: ScopeAuthorized, Reads: []identity.Action{identity.ActionJobRead},
			Actions: []identity.Action{identity.ActionJobReadLogs}, Filters: nil, Writes: nil,
			IdempotencyKey: false, ETag: false, ServesDamaged: false, Resolve: h.resolveJob, Serve: h.getLog,
		},
		{
			Method: http.MethodGet, Path: proxyRecordsPath,
			Scope: ScopeAuthorized, Reads: []identity.Action{identity.ActionJobRead},
			Actions: []identity.Action{identity.ActionJobReadLogs}, Filters: nil, Writes: nil,
			IdempotencyKey: false, ETag: false, ServesDamaged: false, Resolve: h.resolveJob, Serve: h.getProxyRecords,
		},
	}
}

// buildRoutes returns the route table. It is the single source of the
// patterns that NewHandler registers and of what each pattern enforces. The
// path holds the namespace and the job ID, and no tool.
func (h *Handler) buildRoutes() []Route {
	routes := []Route{
		{
			Method: http.MethodGet, Path: jobPath,
			Scope: ScopeAuthorized, Reads: []identity.Action{identity.ActionJobRead},
			Actions: nil, Filters: nil, Writes: nil,
			IdempotencyKey: false, ETag: true, ServesDamaged: false, Resolve: h.resolveJob, Serve: h.getJob,
		},
		{
			// The handler checks job:read on the unit of each job of the page.
			Method: http.MethodGet, Path: jobsPath,
			Scope: ScopeAuthorized, Reads: nil, Actions: nil, Writes: nil,
			Filters:        listFilters(),
			IdempotencyKey: false, ETag: false, ServesDamaged: false, Resolve: h.resolveNamespace, Serve: h.listJobs,
		},
	}

	// Without an artifact reader the server serves no log.
	if h.artifacts != nil {
		routes = append(routes, h.artifactRoutes()...)
	}

	routes = append(routes, h.planRoutes()...)
	routes = append(routes, h.unstoredRoutes()...)

	// Without a job service the server starts no job, so it serves no route
	// that would only answer an error.
	if h.starter != nil {
		routes = append(routes, h.personRoutes()...)
		routes = append(routes, Route{
			Method: http.MethodPost, Path: jobsPath, Scope: ScopeAuthorized, Reads: nil, Actions: nil, Filters: nil,
			Writes: startActions(),
			// The service checks namespace:break-freeze only for a break-glass
			// start. The service resolves the ID of the active freeze that the
			// start passes.
			IdempotencyKey: true, ETag: true, ServesDamaged: false, Resolve: h.resolveNamespace, Serve: h.startJob,
		}, Route{
			// The service checks job:read and job:approve on the unit again, and
			// the state, the approver, the plan and the MFA step of a destroy. The
			// handler and the service also check job:cancel on the unit when the
			// caller rejects a job that another principal started.
			Method: http.MethodPost, Path: approvalsPath, Scope: ScopeAuthorized,
			Reads: []identity.Action{identity.ActionJobRead}, Actions: []identity.Action{identity.ActionJobApprove},
			Filters: nil, Writes: nil,
			IdempotencyKey: false, ETag: true, ServesDamaged: false, Resolve: h.resolveJob, Serve: h.approveJob,
		}, Route{
			// The service checks job:read and job:cancel on the unit again, and
			// the state of the job.
			Method: http.MethodPost, Path: cancelPath, Scope: ScopeAuthorized,
			Reads: []identity.Action{identity.ActionJobRead}, Actions: []identity.Action{identity.ActionJobCancel},
			Filters: nil, Writes: nil,
			IdempotencyKey: false, ETag: true, ServesDamaged: true, Resolve: h.resolveJob, Serve: h.cancelJob,
		}, Route{
			// The service checks job:read and unit:redact on the unit again, and the
			// log version.
			Method: http.MethodPost, Path: redactPath, Scope: ScopeAuthorized,
			Reads: []identity.Action{identity.ActionJobRead}, Actions: []identity.Action{identity.ActionUnitRedact},
			Filters: nil, Writes: nil,
			IdempotencyKey: false, ETag: false, ServesDamaged: false, Resolve: h.resolveJob, Serve: h.redactLog,
		})
	}

	if h.edits != nil {
		routes = append(routes, h.editsRoute())
	}

	// Without a freeze store the server serves no freeze route.
	if h.freezes != nil {
		routes = append(routes, h.freezeRoutes()...)
	}

	return routes
}

// personRoutes returns the routes with which a person lets a waiting job go on: the
// confirmation of the requester and the start after a warn of the gates.
func (h *Handler) personRoutes() []Route {
	writes := []identity.Action{
		identity.ActionUnitRunPlan, identity.ActionUnitRunApply, identity.ActionUnitRunDestroy,
		identity.ActionUnitWriteBack,
	}

	return []Route{
		{
			// The start action of the job depends on its operation and executor, so
			// the service picks it after it read the job. It checks job:read and
			// that action again, the state, the requester, the fresh step and the
			// plan.
			Method: http.MethodPost, Path: confirmationsPath, Scope: ScopeAuthorized,
			Reads: []identity.Action{identity.ActionJobRead}, Actions: nil, Filters: nil,
			Writes:         writes,
			IdempotencyKey: false, ETag: true, ServesDamaged: false, Resolve: h.resolveJob, Serve: h.confirmJob,
		},
		{
			// The service picks the start action after it read the job, as for a
			// confirmation. It checks job:read and that action again, the person, the
			// state and the decision.
			Method: http.MethodPost, Path: applyStartsPath, Scope: ScopeAuthorized,
			Reads: []identity.Action{identity.ActionJobRead}, Actions: nil, Filters: nil,
			Writes:         writes,
			IdempotencyKey: true, ETag: true, ServesDamaged: false, Resolve: h.resolveJob, Serve: h.startApply,
		},
	}
}

// freezeRoutes returns the rows of the freeze routes. Their objects are the
// namespace of the path, so each row names namespace actions and no unit action.
func (h *Handler) freezeRoutes() []Route {
	manage := []identity.Action{identity.ActionNamespaceManageFreezes}

	return []Route{
		{
			// The wrapper checks namespace:read on the namespace.
			Method: http.MethodGet, Path: freezesPath, Scope: ScopeAuthorized,
			Reads: nil, Actions: nil, Filters: nil, Writes: nil,
			IdempotencyKey: false, ETag: false, ServesDamaged: false,
			Resolve: h.resolveNamespace, Serve: h.listFreezes,
		},
		{
			Method: http.MethodPost, Path: freezesPath, Scope: ScopeAuthorized,
			Reads: nil, Actions: manage, Filters: nil, Writes: nil,
			IdempotencyKey: false, ETag: false, ServesDamaged: false,
			Resolve: h.resolveNamespace, Serve: h.createFreeze,
		},
		{
			Method: http.MethodPost, Path: currentFreezeEndPath, Scope: ScopeAuthorized,
			Reads: nil, Actions: manage, Filters: nil, Writes: nil,
			IdempotencyKey: false, ETag: false, ServesDamaged: false,
			Resolve: h.resolveNamespace, Serve: h.endFreeze,
		},
	}
}

// startActions lists the runner actions, the action of a write-back and the
// optional break-glass action.
func startActions() []identity.Action {
	return []identity.Action{
		identity.ActionUnitRunPlan, identity.ActionUnitRunApply,
		identity.ActionUnitRunDestroy, identity.ActionUnitWriteBack, identity.ActionNamespaceBreakFreeze,
	}
}

// listFilters are the read actions that the job list checks on the unit of
// each job. The route row declares them and the list handler checks them.
func listFilters() []identity.Action { return []identity.Action{identity.ActionJobRead} }

const (
	jobsPath = "/api/dustpan/v1/namespaces/{namespace}/jobs"
	jobPath  = jobsPath + "/{job_id}"
	logPath  = jobPath + "/logs/{phase}"
	// proxyRecordsPath is the path of the requests that the steps of a job sent
	// through its job proxy.
	proxyRecordsPath = jobPath + "/proxy-records"
	// approvalsPath is the path of the verdicts of the approvers of a job.
	approvalsPath = jobPath + "/approvals"
)

// Routes returns a copy of the route table. The action lists are copied too,
// so callers cannot mutate handler state through the result.
func (h *Handler) Routes() []Route {
	out := make([]Route, len(h.routes))
	for i := range h.routes {
		rt := &h.routes[i]
		out[i] = *rt
		out[i].Reads = append([]identity.Action(nil), rt.Reads...)
		out[i].Actions = append([]identity.Action(nil), rt.Actions...)
		out[i].Filters = append([]identity.Action(nil), rt.Filters...)
		out[i].Writes = append([]identity.Action(nil), rt.Writes...)
	}

	return out
}

// RegisteredPatterns returns a copy of every ServeMux pattern the handler
// serves, in registration order. The route test compares this with the route
// table in both directions.
func (h *Handler) RegisteredPatterns() []string {
	return h.mux.Patterns()
}

// patternMux is an http.ServeMux that records every pattern registered on
// it, so the route test can list every served route.
type patternMux struct {
	servemux *http.ServeMux

	patterns []string
}

// newPatternMux returns a patternMux ready to register routes.
func newPatternMux() *patternMux {
	return &patternMux{servemux: http.NewServeMux(), patterns: nil}
}

// HandleFunc registers pattern and records it.
func (m *patternMux) HandleFunc(pattern string, handler func(http.ResponseWriter, *http.Request)) {
	m.patterns = append(m.patterns, pattern)
	m.servemux.Handle(pattern, requestid.WithRoute(pattern, http.HandlerFunc(handler)))
}

// ServeHTTP implements http.Handler.
func (m *patternMux) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	m.servemux.ServeHTTP(w, r)
}

// Patterns returns a copy of the recorded patterns.
func (m *patternMux) Patterns() []string {
	return append([]string(nil), m.patterns...)
}

// resolveNamespace finds the namespace of the path. The object of the request
// is the namespace until the handler finds the unit of the body.
func (h *Handler) resolveNamespace(r *http.Request) (target, error) {
	name, err := namespace.ParseName(r.PathValue("namespace"))
	if err != nil {
		return target{}, errNotFound
	}

	ns, err := h.namespaces.Get(r.Context(), name)
	if errors.Is(err, namespace.ErrNotFound) {
		return target{}, errNotFound
	}

	if err != nil {
		return target{}, fmt.Errorf("get namespace: %w", err)
	}

	var noJob job.Job

	return target{
		sessionOwner: nil,
		signIn:       nil,
		proof:        nil,
		ns:           ns,
		job:          noJob,
		obj:          identity.NamespaceObject(ns.Name),
		damaged:      false,
		damagedState: "",
		deletedUnit:  "",
	}, nil
}

// resolveJob finds the namespace of the path and the job of the path in it.
// An invalid name or ID, an unknown namespace, an unknown job and a job of
// another namespace answer errNotFound alike.
//
// A job whose stored body does not decode resolves to its unit, found from
// the unit ID column of the row and not from the body, and the target is
// marked damaged. The wrapper authorizes the caller on that unit first, and
// then answers 409 for each route except cancel. When the unit is deleted, the
// wrapper authorizes the caller on the namespace. A row whose namespace is
// another one, or whose unit the handler cannot find or trust, answers
// errNotFound, so that the answer never tells that the row exists.
func (h *Handler) resolveJob(r *http.Request) (target, error) {
	ns, id, err := h.pathJob(r)
	if err != nil {
		return target{}, err
	}

	t, err := h.loadTarget(r.Context(), ns, id)
	if errors.Is(err, job.ErrDamaged) {
		return h.damagedTarget(r.Context(), ns, id)
	}

	return t, err
}

// pathJob finds the namespace and the job ID of the path.
func (h *Handler) pathJob(r *http.Request) (namespace.Namespace, job.ID, error) {
	name, err := namespace.ParseName(r.PathValue("namespace"))
	if err != nil {
		return namespace.Namespace{}, "", errNotFound
	}

	ns, err := h.namespaces.Get(r.Context(), name)
	// Defense in depth: writeError maps the raw namespace.ErrNotFound to the
	// same 404. This mapping stays so that this resolver does not rely on that
	// error-writer mapping.
	if errors.Is(err, namespace.ErrNotFound) {
		return namespace.Namespace{}, "", errNotFound
	}

	if err != nil {
		return namespace.Namespace{}, "", fmt.Errorf("get namespace: %w", err)
	}

	raw := r.PathValue("job_id")
	if !strings.HasPrefix(raw, job.IDPrefix) || !ident.Valid(raw, maxIDLength) {
		return namespace.Namespace{}, "", errNotFound
	}

	return ns, job.ID(raw), nil
}

// loadTarget reads the job id and checks that it belongs to ns. A damaged job
// gives an error that wraps job.ErrDamaged.
func (h *Handler) loadTarget(ctx context.Context, ns namespace.Namespace, id job.ID) (target, error) {
	j, err := h.jobs.Get(ctx, id)
	// Defense in depth: writeError maps the raw job.ErrNotFound to the same
	// 404. This mapping stays so that this resolver does not rely on that
	// error-writer mapping.
	if errors.Is(err, job.ErrNotFound) {
		return target{}, errNotFound
	}

	if err != nil {
		return target{}, fmt.Errorf("get job: %w", err)
	}

	// Defense in depth: the store looks a job up by its ID alone. A job of
	// another namespace must not answer under this namespace, whatever the
	// caller may read there. The IsUnit clause is a defense-in-depth layer that no
	// stored job reaches today: the UnitID clause also refuses an object that is
	// not a unit, and this clause does not rely on it.
	if j.Spec.Unit.Namespace() != ns.Name || !j.Spec.Unit.IsUnit() || j.Spec.Unit.UnitID() == "" {
		return target{}, errNotFound
	}

	return target{
		sessionOwner: nil,
		signIn:       nil,
		proof:        nil,
		ns:           ns, job: j, obj: j.Spec.Unit, damaged: false, damagedState: "", deletedUnit: "",
	}, nil
}

// errRepaired is the answer when the row of a job was repaired between the
// read that reported it as damaged and the read of the row. It is a
// job.ErrConflict. The text is fixed and holds no text of the store.
var errRepaired = fmt.Errorf(
	"%w: the stored job was repaired while it was canceled; send the request again",
	job.ErrConflict,
)

// damagedTarget finds the unit of the damaged job id from the unit ID of its
// row. The target holds the ID and the unit, and nothing else of the job. For a
// deleted unit, the object of the target is the namespace.
func (h *Handler) damagedTarget(ctx context.Context, ns namespace.Namespace, id job.ID) (target, error) {
	row, rowNs, err := h.jobs.GetDamaged(ctx, id)
	if errors.Is(err, job.ErrNotFound) {
		return target{}, errNotFound
	}

	// The row was repaired between the read that reported it as damaged and
	// this read. The answer is a conflict with fixed text, the same as the
	// job service gives, and not a 400 that blames the request.
	if errors.Is(err, job.ErrInvalid) {
		return target{}, errRepaired
	}

	if err != nil {
		return target{}, fmt.Errorf("get damaged job: %w", err)
	}

	// Defense in depth: the store looks a job up by its ID alone. A job of
	// another namespace must not answer under this namespace.
	if rowNs != ns.Name {
		return target{}, errNotFound
	}

	unit, deleted, err := h.damagedObject(ctx, ns.Name, row.UnitID)

	switch {
	case errors.Is(err, errUnitUnresolved):
		// A unit that the server cannot trust answers as an unknown job: the caller learns
		// nothing about the row.
		return target{}, errNotFound
	case err != nil:
		// A failure of the inventory is not "no such job". The log holds a
		// fixed message and the cause class. It holds no text of the error,
		// because the text of an adapter error can hold connection details,
		// and no content of the row.
		faultlog.LogFault(ctx, h.logger, "find the unit of a damaged job failed",
			faultlog.Cause(err), "jobs.damaged_unit")

		return target{}, fmt.Errorf("find unit of damaged job: %w", err)
	}

	var stub job.Job

	stub.ID, stub.Spec.Unit = id, unit

	return target{
		sessionOwner: nil,
		signIn:       nil,
		proof:        nil,
		ns:           ns, job: stub, obj: unit, damaged: true, damagedState: row.State, deletedUnit: deleted,
	}, nil
}

// enforce wraps one route table row: it authenticates, finds the object,
// runs the checks in the order of Route, and only then runs the handler.
func (h *Handler) enforce(rt Route) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()

		p, caller, err := h.authenticate(r, rt.Path)
		if err != nil {
			h.writeError(ctx, w, err)

			return
		}

		ctx = route.WithCaller(ctx, caller)
		r = r.WithContext(ctx)

		if err = h.checkAddress(ctx, r, p, rt.Path); err != nil {
			h.writeError(ctx, w, err)

			return
		}

		if err = h.checkOwnJob(ctx, r, p, &rt); err != nil {
			h.writeError(ctx, w, err)

			return
		}

		t, err := rt.resolveRequest(r, caller)
		if err != nil {
			h.recordMissedJob(ctx, r, p, err)
			h.writeError(ctx, w, err)

			return
		}

		if err := h.authorizeRow(r, p, &t, &rt); err != nil {
			h.writeError(ctx, w, err)

			return
		}

		// The caller may read the unit, so the answer may tell the damage. Only
		// the route that cancels serves a damaged job.
		if t.damaged && !rt.ServesDamaged {
			h.writeError(ctx, w, h.damagedRefusal(ctx, p, &t))

			return
		}

		rt.Serve(w, r, p, &t)
	}
}

// checkOwnJob refuses a job token on each request but the read of its own job,
// before any lookup, and writes a denied entry. The answer is the 404 of an
// unknown job, so it does not tell which jobs exist. Any other caller passes.
//
// Code rule: a job token reads the document of its own job, and no other job.
//
// Defense in depth: the server also refuses a job token on the other routes, and
// the rule of job tokens bounds job:read to the unit of the job. This check does
// not rely on them: another job of the same unit has the same unit.
func (h *Handler) checkOwnJob(ctx context.Context, r *http.Request, p identity.Principal, rt *Route) error {
	if !p.ClaimsJob() {
		return nil
	}

	own := p.JobTokenID()
	if rt.Method == http.MethodGet && rt.Path == jobPath && own != "" && r.PathValue("job_id") == own {
		return nil
	}

	h.recordOtherJob(ctx, r, p)

	return errNotFound
}

// recordMissedJob writes a denied entry when a job token names its own job in a
// place that does not hold it, for example another namespace. err is the error of
// the lookup.
func (h *Handler) recordMissedJob(ctx context.Context, r *http.Request, p identity.Principal, err error) {
	if p.ClaimsJob() && errors.Is(err, errNotFound) {
		h.recordOtherJob(ctx, r, p)
	}
}

// recordOtherJob writes the denied entry of a job token that asks for more than its
// own job.
func (h *Handler) recordOtherJob(ctx context.Context, r *http.Request, p identity.Principal) {
	obj := identity.CallerObject()
	if name, err := namespace.ParseName(r.PathValue("namespace")); err == nil {
		obj = identity.NamespaceObject(name)
	}

	h.guard.Record(ctx, r, p, refusal.Denial{
		Action: identity.ActionJobRead, Object: obj, Reason: reasonOtherJob, ReasonWithin: nil, Window: 0,
	})
}

// reasonOtherJob is the reason of the entry of a job token that asks for more than
// its own job.
const reasonOtherJob = "a job token reads the document of its own job only"

// authorizeRow checks the actions of the row rt on the object of t.
func (h *Handler) authorizeRow(r *http.Request, p identity.Principal, t *target, rt *Route) error {
	g := route.Guard{Tokens: nil, Sessions: nil, Refusals: h.guard, Addresses: h.addresses}
	checks := route.Checks{
		Namespace:     identity.NamespaceObject(t.ns.Name),
		Reads:         rt.Reads,
		Actions:       rt.Actions,
		NotFound:      errNotFound,
		RequireAction: false,
	}

	// A job token has no action on a namespace. checkOwnJob let only the read of
	// its own job pass.
	if p.ClaimsJob() {
		return g.AuthorizeUnit(r.Context(), r, p, t.obj, checks)
	}

	return g.AuthorizeObject(r.Context(), r, p, t.obj, checks)
}

// provenPath reports whether the route of path reads the proof of a fresh
// step: a verdict and the reveal of a plan.
func provenPath(path string) bool {
	return path == approvalsPath || path == confirmationsPath || path == planRevealPath
}

func (rt *Route) resolveRequest(r *http.Request, caller *sessionauth.Caller) (target, error) {
	t, err := rt.Resolve(r)
	if err != nil || !provenPath(rt.Path) {
		return t, err
	}
	// Defense in depth: the resolver checks the namespace too. Bind the
	// verdict or the reveal to both path fields before anything uses it.
	if t.job.ID != job.ID(r.PathValue("job_id")) || t.ns.Name.String() != r.PathValue("namespace") {
		return target{}, errNotFound
	}
	t.proof = proofOf(caller)
	if caller != nil {
		t.sessionOwner = &caller.Match.Owner.ID
		in := caller.SignIn()
		t.signIn = &in
	}

	return t, nil
}

// checkAddress refuses a client address that is outside the IP allowlist of
// the namespace in the path, before any lookup of the namespace or of the
// job. The answer is the same 403 for a name that exists and for a name that
// does not exist, so it does not tell whether the job exists. Every other
// result, also an invalid name, continues. An authorizer error stops the
// request here and writes one entry, also for a namespace that does not exist.
// Except on the routes that read a proof, a policy refusal continues so the later check
// records it once. Decide writes no entry. Before Decide, the address gate
// checks the address with no policy, so that a principal without read on the
// namespace, for example one with a grant on a collection or a unit only,
// gets the same 403.
//
// Defense in depth: AuthorizeObject checks the allowlist again on the found
// namespace. This check stays so that the order of the lookup never decides
// the answer.
func (h *Handler) checkAddress(
	ctx context.Context, r *http.Request, p identity.Principal, path string,
) error {
	// An invalid name names no namespace and has no allowlist: the lookup that
	// follows answers 404 for it.
	name, parseErr := namespace.ParseName(r.PathValue("namespace"))
	if parseErr == nil {
		return h.checkNamespaceAddress(ctx, r, p, name, path)
	}

	return nil
}

// checkNamespaceAddress is the address check of checkAddress for the
// namespace name.
func (h *Handler) checkNamespaceAddress(
	ctx context.Context, r *http.Request, p identity.Principal, name namespace.Name, path string,
) error {
	action := identity.ActionNamespaceRead
	obj := identity.NamespaceObject(name)

	if err := h.checkAddressGate(ctx, r, p, name); err != nil {
		return err
	}

	// Defense in depth: the address gate above asks no policy. This
	// decision stays so that a handler with no address gate still refuses
	// an address that the allowlist gate of the authorizer refuses.
	err := h.guard.Decide(ctx, p, action, obj)
	if err == nil {
		return nil
	}

	denied := errors.Is(err, identity.ErrDenied) && !errors.Is(err, ipallow.ErrAddressNotAllowed)
	if denied && !provenPath(path) {
		return nil
	}

	h.guard.Record(ctx, r, p, refusal.Denial{
		Action: action, Object: obj, Reason: refusal.ReasonFor(err), ReasonWithin: nil, Window: 0,
	})
	// Defense in depth: AuthorizeObject checks namespace access again.
	// For these routes a denied namespace must not trigger a job lookup.
	if denied {
		return errNotFound
	}

	return fmt.Errorf("authorize %s: %w", action, err)
}

// checkAddressGate checks the client address against the IP allowlist of the
// namespace name with the address gate, which asks no policy. A refusal and an
// error write one entry and stop the request. A handler with no address gate
// skips this check.
func (h *Handler) checkAddressGate(
	ctx context.Context, r *http.Request, p identity.Principal, name namespace.Name,
) error {
	if h.addresses == nil {
		return nil
	}

	err := h.addresses.CheckAddress(ctx, name)
	if err == nil {
		return nil
	}

	h.guard.Record(ctx, r, p, refusal.Denial{
		Action: identity.ActionNamespaceRead, Object: identity.NamespaceObject(name),
		Reason: refusal.ReasonFor(err), ReasonWithin: nil, Window: 0,
	})

	return fmt.Errorf("check address: %w", err)
}
