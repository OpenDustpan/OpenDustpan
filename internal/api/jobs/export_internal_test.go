package jobs

import (
	"context"
	"log/slog"
	"net/http"
	"time"

	"opendustpan.org/opendustpan/internal/api/problem"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// CheckAddress runs the address check of h on r for p.
func CheckAddress(ctx context.Context, h *Handler, r *http.Request, p identity.Principal) error {
	return h.checkAddress(ctx, r, p, jobPath)
}

// CheckOwnJob runs the check of the own job for p on r, a request of the route with
// the pattern path.
func CheckOwnJob(h *Handler, r *http.Request, p identity.Principal, path string) error {
	var rt Route

	rt.Method, rt.Path = r.Method, path

	return h.checkOwnJob(r.Context(), r, p, &rt)
}

// ServeJob answers p with the job j, as if the checks before the handler let the
// request pass.
func ServeJob(w http.ResponseWriter, r *http.Request, h *Handler, p identity.Principal, j *job.Job) {
	var t target

	t.job = *j
	h.getJob(w, r, p, &t)
}

// AuthorizeJobRead runs the check of job:read for p on obj.
func AuthorizeJobRead(h *Handler, r *http.Request, p identity.Principal, obj identity.Object) error {
	var (
		t  target
		rt Route
	)

	t.ns.Name, t.obj = obj.Namespace(), obj
	rt.Method, rt.Path, rt.Actions = http.MethodGet, jobPath, []identity.Action{identity.ActionJobRead}

	return h.authorizeRow(r, p, &t, &rt)
}

// WriteError answers err as a handler does, with a logger that discards
// every line.
func WriteError(ctx context.Context, w http.ResponseWriter, err error) {
	WriteErrorTo(ctx, w, slog.New(slog.DiscardHandler), nil, err)
}

// WriteErrorTo answers err as a handler does, with logger. A non-nil classify
// stands in for the classifier of the handler, so a test can answer an error
// with a code that the catalog refuses.
func WriteErrorTo(
	ctx context.Context,
	w http.ResponseWriter,
	logger *slog.Logger,
	classify problem.Classifier,
	err error,
) {
	var h Handler

	h.logger = logger
	if classify != nil {
		problem.Writer{Logger: logger, KeepDenied: nil, Classify: classify}.Write(ctx, w, err)

		return
	}

	h.writeError(ctx, w, err)
}

// CheckRequester runs the requester check of the confirmation route, for a
// hostile test of the check alone.
func CheckRequester(p identity.Principal, j *job.Job) error {
	return matchRequester(p, "prn-1", j)
}

// CheckRequesterWith runs the requester check of the confirmation route of a
// handler with the principal reader ids, for a hostile test of the check
// alone. A nil ids is a handler with no principal reader.
func CheckRequesterWith(r *http.Request, ids job.PrincipalIDs, p identity.Principal, j *job.Job) error {
	var h Handler

	h.principals = ids

	var t target

	t.job = *j

	return h.refuseNotRequester(r, p, &t)
}

// VerdictActorOf runs the step mapping of an approve verdict for p, with an
// MFA step of the session of owner at the time at, and a step requirement.
// The clock of the handler reads now.
func VerdictActorOf(ctx context.Context, now time.Time, p identity.Principal, owner string, at time.Time) job.Actor {
	var h Handler

	h.clock = func() time.Time { return now }

	var proof verdictProof

	proof.owner, proof.at, proof.auth, proof.window = owner, at, job.ConfirmAuthMFA, job.ConfirmFreshness

	var t target

	t.proof = &proof

	return h.verdictActor(ctx, p, &t, job.VerdictApprove, true)
}

// StepOwnedBy reports whether the session step of owner may confirm j. An empty
// owner is a request with no session step.
func StepOwnedBy(owner string, j *job.Job) bool {
	var t target

	t.job = *j
	if owner != "" {
		var proof verdictProof

		proof.owner = owner
		t.proof = &proof
	}

	return ownsStep(&t)
}

// ErrNotFound is the not-found answer of the jobs API, for a test of its
// precedence.
var ErrNotFound = errNotFound

// ErrBody is the error of a request body that is not valid, for a test of its
// precedence.
var ErrBody = errBody

// MaxScanned is the largest number of jobs that one request reads from the
// store, for a test of the scan limit.
const MaxScanned = maxScanned

// ScanBatch is the number of jobs that one read of the store gives, for a
// test of the scan limit.
const ScanBatch = scanBatch

// ServeHandlerOnly serves r with the handler of the route that has the method
// and the path pattern of r, for a damaged job of the unit unit. It skips the
// wrapper: no sign-in, no check, no resolver. So a test of it proves that the
// handler refuses a damaged job when the wrapper did not. It reports whether
// the route exists.
func ServeHandlerOnly(h *Handler, w http.ResponseWriter, r *http.Request, pattern string, unit identity.Object) bool {
	routes := h.buildRoutes()

	for i := range routes {
		rt := &routes[i]
		if rt.Method != r.Method || rt.Path != pattern {
			continue
		}

		var (
			stub job.Job
			ns   namespace.Namespace
			p    identity.Principal
		)

		stub.ID, stub.Spec.Unit = "job-abcdefghijklmnopqrst", unit

		t := target{
			sessionOwner: nil,
			signIn:       nil,
			proof:        nil,
			ns:           ns,
			job:          stub,
			obj:          unit,
			damaged:      true,
			damagedState: job.StateRunning,
			deletedUnit:  "",
		}

		rt.Serve(w, r, p, &t)

		return true
	}

	return false
}

// DamagedRow is what the resolver found for a damaged job: the object that authorizes a
// request, the ID of the unit when it is deleted, and the state column.
type DamagedRow struct {
	Object  identity.Object
	Deleted string
	State   job.State
}

// WriteDamagedRefusal writes the answer of the wrapper for a damaged job
// of row. It skips the sign-in, the checks of the
// route and the resolver, so a test of it proves what the answer checks alone.
func WriteDamagedRefusal(
	ctx context.Context, h *Handler, w http.ResponseWriter, row DamagedRow,
) {
	var (
		stub job.Job
		ns   namespace.Namespace
		p    identity.Principal
	)

	h.writeError(ctx, w, h.damagedRefusal(ctx, p, &target{
		sessionOwner: nil,
		signIn:       nil,
		proof:        nil,
		ns:           ns,
		job:          stub,
		obj:          row.Object,
		damaged:      true,
		damagedState: row.State,
		deletedUnit:  row.Deleted,
	}))
}

// DamagedRoutesAnswer is the answer of DamagedRoutes.
type DamagedRoutesAnswer struct {
	// Refusing holds the method and the path of each route that resolves a job
	// by its ID and refuses a damaged job.
	Refusing [][2]string
	// Serving holds the same for each route that serves a damaged job.
	Serving [][2]string
}

// DamagedRoutes lists the routes that resolve a job by its ID, split by what
// they do with a damaged job.
func DamagedRoutes(h *Handler) DamagedRoutesAnswer {
	var out DamagedRoutesAnswer

	routes := h.buildRoutes()

	for i := range routes {
		rt := &routes[i]
		if rt.Path == jobsPath {
			continue
		}

		row := [2]string{rt.Method, rt.Path}
		if rt.ServesDamaged {
			out.Serving = append(out.Serving, row)
		} else {
			out.Refusing = append(out.Refusing, row)
		}
	}

	return out
}

// ProbeWrapper returns the wrapper of a route that resolves a job with the
// resolver of the job routes and whose handler writes 200 with "served". The
// route serves a damaged job when servesDamaged is true. A test of it proves
// the order of the wrapper: the checks first, then the 409, and never the
// handler.
func ProbeWrapper(h *Handler, servesDamaged bool) http.HandlerFunc {
	return h.enforce(Route{
		Method: http.MethodGet, Path: jobPath, Scope: ScopeAuthorized,
		Reads:   []identity.Action{identity.ActionJobRead},
		Actions: nil, Filters: nil, Writes: nil, IdempotencyKey: false, ETag: false,
		ServesDamaged: servesDamaged, Resolve: h.resolveJob,
		Serve: func(w http.ResponseWriter, _ *http.Request, _ identity.Principal, _ *target) {
			w.WriteHeader(http.StatusOK)

			if _, err := w.Write([]byte("served")); err != nil {
				return
			}
		},
	})
}

// ProbePattern is the ServeMux pattern for ProbeWrapper.
const ProbePattern = "GET " + jobPath

// MaxRedactBody is the bound of the body of a redaction.
const MaxRedactBody = int(maxRedactBody)

// CheckDestroyNoStep runs the handler check of the approval of a destroy alone,
// for an installation that requires no fresh step.
func CheckDestroyNoStep(p identity.Principal) error {
	var (
		h Handler
		t target
		a job.Actor
	)

	t.job.Spec.Operation = job.OperationDestroy
	a.Principal = p

	return h.checkDestroyFresh(a, &t, job.VerdictApprove, false)
}
