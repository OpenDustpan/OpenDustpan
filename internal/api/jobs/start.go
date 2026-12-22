package jobs

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"opendustpan.org/opendustpan/internal/api/admit"
	"opendustpan.org/opendustpan/internal/api/apidesc"
	"opendustpan.org/opendustpan/internal/api/refusal"
	"opendustpan.org/opendustpan/internal/driftsvc"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/internal/requestfacts"
	"opendustpan.org/opendustpan/internal/sessionauth"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/idempotency"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/runner"
)

const (
	// maxStartBody bounds the body of a request to start a job. A start has a
	// unit, an operation, a pool, a location and a reason: far less.
	maxStartBody = 64 << 10
	// idempotencyHeader and replayedHeader are the headers of the key. The
	// job store holds the key, so the answer of a retry is the job.
	idempotencyHeader = "Idempotency-Key"
	replayedHeader    = "Idempotent-Replayed"
	// channelHeader declares where a request comes from.
	channelHeader = "Dustpan-Channel"
)

var (
	// errBody reports a request body that is not valid.
	errBody = errors.New("request body is not valid")
	// errRefProtectedField reports a start body that names refProtected, a
	// fact that the server sets at start.
	errRefProtectedField = errors.New("the request names refProtected, which the server sets")
	// errOtherNamespace reports a job of another namespace than the request.
	errOtherNamespace = errors.New("the job is in another namespace than the request")
)

// maxOperationEcho bounds the verdict in an approval refusal.
const maxOperationEcho = 32

// startBody is the body of the request that starts a job. The server fixes
// the source kind, the executor, the steps and the profile. A client never
// sends them, and a field that is not in this type fails the request.
type startBody struct {
	Unit      *unitRequest `json:"unit"`
	Operation string       `json:"operation"`
	Pool      string       `json:"pool"`
	// RequiredLabels is optional: the labels that a runner must hold to claim
	// a phase of the job. The server sets no default label. readStartBody
	// refuses a member that is null or is not an object of strings.
	RequiredLabels map[string]string `json:"requiredLabels,omitempty"`
	Location       *locationRequest  `json:"location"`
	Reason         string            `json:"reason"`
	// BreakFreezeReason, when it is present, asks for a break-glass start through
	// an active freeze. The reason must not be empty. An absent field is no
	// break-glass.
	BreakFreezeReason *string `json:"breakFreezeReason,omitempty"`
}

type unitRequest struct {
	Tool string `json:"tool"`
	Name string `json:"name"`
}

type locationRequest struct {
	Connection string `json:"connection"`
	Repository string `json:"repository"`
	Ref        string `json:"ref"`
	Directory  string `json:"directory"`
	Revision   string `json:"revision"`
}

// startJob answers POST /api/dustpan/v1/namespaces/{namespace}/jobs with the
// job that the request starts. The route wrapper allowed namespace:read on the
// namespace. The job service checks the start action on the unit of the body,
// fails closed, and applies the gates, the approval defaults, the freezes and
// the manual locks of the namespace. The source kind of the job is always
// api: no field of the body changes it.
func (h *Handler) startJob(w http.ResponseWriter, r *http.Request, p identity.Principal, t *target) {
	// Do not reuse the subjects and roles from the namespace check.
	// The service must read them again before each write attempt.
	ctx := access.WithoutRequestCache(r.Context())
	r = r.WithContext(ctx)

	key, err := idempotencyKey(r)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	body, err := readStartBody(w, r)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	req, err := h.startRequest(r, t, body, key)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	req, err = h.refusalsOf(r, p, req, body)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	// A start inserts a durable operation, and only a worker runs it.
	if err = admit.Start(ctx, h.workers); err != nil {
		h.writeError(ctx, w, err)

		return
	}

	actor := job.Actor{Principal: p, Agent: "", Mode: "", ConfirmAuth: "", AuthAt: time.Time{}}

	j, created, err := h.starter.StartOnce(ctx, actor, req)
	if err != nil {
		// Every refusal of the start writes an audit entry, not only the
		// refusal of the Authorizer: a policy, an agent mode, a freeze, a
		// limit and a gate refuse the person too.
		if reason, ok := refusalReason(err); ok && !denialRecorded(err) {
			action, object := deniedTarget(err, &req)
			h.guard.Record(ctx, r, p, refusal.Denial{
				Action: action, Object: object, Reason: reason, ReasonWithin: nil, Window: 0,
			})
		}

		h.writeError(ctx, w, err)

		return
	}

	// Defense in depth: the service starts the job on the unit of the request.
	// This check stays so that a job of another namespace never answers under
	// this one, whatever a port of the service gives back.
	if j.Spec.Unit.Namespace() != t.ns.Name {
		h.writeError(ctx, w, errOtherNamespace)

		return
	}

	setETag(w, &j)
	w.Header().Set("Location", "/api/dustpan/v1/namespaces/"+url.PathEscape(t.ns.Name.String())+"/jobs/"+
		url.PathEscape(string(j.ID)))

	if !created && key != "" {
		w.Header().Set(replayedHeader, "true")
	}

	h.answerStartedJob(ctx, w, http.StatusCreated, &j)
}

// denialRecorded reports whether the service already wrote the denial entry
// of the refusal err. The handler then writes no second entry. An error
// without this mark gets its entry from the handler.
func denialRecorded(err error) bool {
	_, ok := errors.AsType[*job.DenialRecordedError](err)

	return ok
}

// deniedTarget returns the action and the object of the audit entry of the
// refusal err of the start req: the action and the object that the authorizer
// refused, for a *job.DeniedError, the start action of the planned job on its
// unit, for a *job.StartRefusalError, and else the start action of the
// requested operation on the unit.
func deniedTarget(err error, req *job.StartRequest) (identity.Action, identity.Object) {
	action, object := refusedTarget(err)

	// Defense in depth: the service checks the actions on the unit of the
	// request and on its namespace only, and plans the job on that unit. This
	// check stays so that a refusal that names an object of another namespace
	// never writes its entry into the audit log of that namespace.
	if action == "" || object.Namespace() != req.Unit.Namespace() {
		return requestedAction(req), req.Unit
	}

	return action, object
}

// requestedAction returns the action that starts the requested operation on a
// runner, and the start of a plan for an operation that has none.
func requestedAction(req *job.StartRequest) identity.Action {
	var spec job.Spec

	spec.Unit, spec.Operation, spec.Executor = req.Unit, req.Operation, job.ExecutorRunner

	needs, err := job.StartRequirements(spec, nil)
	if err != nil || len(needs) == 0 {
		return identity.ActionUnitRunPlan
	}

	return needs[0].Action
}

// refusedTarget returns the action and the object that the typed refusal in
// err names, and an empty action when err holds none.
func refusedTarget(err error) (identity.Action, identity.Object) {
	if denied, ok := errors.AsType[*job.DeniedError](err); ok {
		return denied.Action, denied.Object
	}

	if refused, ok := errors.AsType[*job.StartRefusalError](err); ok {
		return refused.Action, refused.Object
	}

	return "", identity.Object{}
}

// Reasons of the audit entries of the refusals of a start. The entry never
// holds the text of the error.
const (
	reasonPolicyDenied = "policy denied the job"
	reasonAgentDenied  = "an agent cannot do this"
	reasonFrozen       = "a change freeze is active"
	reasonNoFreeze     = "the server cannot read the freezes"
	// reasonBreakGlassReason is the reason of the entry of a break-glass start
	// whose reason is not valid.
	reasonBreakGlassReason = "the break-glass reason is not valid"
	reasonLimit            = "too many open jobs"
	reasonGate             = "an enforced gate covers the unit"
	reasonUnsupported      = "the server cannot start this job"
	reasonNoSource         = "the server cannot give the code of the job to a runner"
	reasonNoResourceClaim  = "the server cannot check the claim on the resources of the job"
	reasonUnavailable      = "the approval defaults need more than a job enforces"
	reasonNoSourceFilter   = "the server cannot read the source filter"
	// reasonLocation is the reason of the entry of a start whose code location
	// names a repository that the server refuses.
	reasonLocation = "the repository of the code location is not valid"
)

// refusalReason returns the reason for the audit entry of err, and false for
// an error that is not a refusal of the server: a request that is not valid,
// a failure of the server and a replay conflict write no denial entry. The one
// exception is a server that cannot read the freezes: the start fails closed
// with status 500, and the entry records that the start was refused.
func refusalReason(err error) (string, bool) {
	if reason, ok := enforcedGateReason(err); ok {
		return reason, true
	}

	if reason, ok := missingPartsReason(err); ok {
		return reason, true
	}

	switch {
	case errors.Is(err, identity.ErrDenied):
		return refusal.ReasonPolicy, true
	case errors.Is(err, job.ErrGateEnforced):
		return reasonGate, true
	case errors.Is(err, job.ErrPolicyDenied):
		return reasonPolicyDenied, true
	case errors.Is(err, job.ErrAgentDenied):
		return reasonAgentDenied, true
	case errors.Is(err, job.ErrFrozen):
		return reasonFrozen, true
	case errors.Is(err, job.ErrLimit):
		return reasonLimit, true
	case errors.Is(err, runner.ErrPoolRequired):
		return errcode.RunnerPoolRequired, true
	case errors.Is(err, job.ErrUnsupported):
		return reasonUnsupported, true
	default:
		return failClosedReason(err)
	}
}

// failClosedReason returns the reason for the audit entry of a start that
// fails closed because the server cannot read or decide a rule, and false for
// any other error.
func failClosedReason(err error) (string, bool) {
	switch {
	case errors.Is(err, job.ErrNoFreezeStore):
		// The gate fails closed, so the refusal of the start is in the audit
		// log.
		return reasonNoFreeze, true
	case errors.Is(err, gate.ErrUnavailable):
		// The start fails closed, so the denial is in the audit log.
		return reasonUnavailable, true
	case errors.Is(err, job.ErrSourceFilterUnavailable):
		// The start fails closed, so the denial is in the audit log.
		return reasonNoSourceFilter, true
	default:
		return "", false
	}
}

// missingPartsReason returns the reason for the audit entry of a job that needs
// a part that the server does not have. It names each part. It returns false for
// any other error.
func missingPartsReason(err error) (string, bool) {
	var parts []string

	if errors.Is(err, job.ErrNoSource) {
		parts = append(parts, reasonNoSource)
	}

	if errors.Is(err, job.ErrNoResourceClaim) {
		parts = append(parts, reasonNoResourceClaim)
	}

	return strings.Join(parts, "; "), len(parts) > 0
}

// enforcedGateReason returns the reason for the audit entry of an enforced
// gate, with the IDs of its gates, and false for an error that names none.
func enforcedGateReason(err error) (string, bool) {
	var gates *job.GateError
	if !errors.As(err, &gates) {
		return "", false
	}

	ids := make([]string, 0, len(gates.Gates))
	for _, g := range gates.Gates {
		ids = append(ids, g.ID)
	}

	return reasonGate + ": " + strings.Join(ids, ", "), true
}

// idempotencyKey returns the key of the request, or "" for a request with no
// key. A key that is not valid, or a second key, is an error.
func idempotencyKey(r *http.Request) (string, error) {
	values := apidesc.HeaderValues(r, idempotencyHeader)

	switch len(values) {
	case 0:
		return "", nil
	case 1:
		k, err := idempotency.ParseKey(values[0])
		if err != nil {
			return "", fmt.Errorf("%w: send 1 to %d printable ASCII characters", err, idempotency.MaxKeyLength)
		}

		// The keys of drift checks share the key space of the jobs. The server
		// makes them, so a caller key with the prefix is refused.
		if driftsvc.ReservedKey(string(k)) {
			return "", fmt.Errorf(
				"%w: the prefix %q is reserved for the server",
				idempotency.ErrInvalidKey,
				driftsvc.CheckKeyPrefix,
			)
		}

		return string(k), nil
	default:
		return "", fmt.Errorf("%w: send one Idempotency-Key header", idempotency.ErrInvalidKey)
	}
}

// readStartBody reads and decodes the body. It refuses a body above
// maxStartBody bytes, an unknown field, and data after the document.
func readStartBody(w http.ResponseWriter, r *http.Request) (*startBody, error) {
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxStartBody))
	if err != nil {
		return nil, fmt.Errorf("%w: send at most %d bytes of JSON", errBody, maxStartBody)
	}

	if err := checkLabelsShape(raw); err != nil {
		return nil, err
	}

	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()

	var body startBody
	if err := dec.Decode(&body); err != nil {
		if namesRefProtected(raw) {
			return nil, errRefProtectedField
		}

		return nil, fmt.Errorf("%w: send one JSON object with a known field set", errBody)
	}

	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("%w: send one JSON object only", errBody)
	}

	return &body, nil
}

// namesRefProtected reports whether the JSON object raw names the field
// refProtected, which the server sets and a request cannot. It only picks the
// text of a refused body: startBody has no such field, so the strict decode
// refuses the body in any case.
func namesRefProtected(raw []byte) bool {
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil {
		return false
	}

	_, ok := fields["refProtected"]

	return ok
}

// errLabelsShape is the one text of a requiredLabels member that is not an
// object of strings. It never repeats the member.
const errLabelsShape = "requiredLabels must be a JSON object of string values"

// checkLabelsShape refuses a body whose member requiredLabels is null, is not
// a JSON object, or holds a value that is not a string, with an error that
// wraps job.ErrInvalid. The strict decode of the body would read null as no
// labels, and would answer the other forms as a body that is not valid. A body
// that is not a JSON object passes, so that the strict decode refuses it.
func checkLabelsShape(raw []byte) error {
	var probe struct {
		RequiredLabels json.RawMessage `json:"requiredLabels"`
	}

	// A body that is not a valid JSON object passes: the strict decode of the
	// body refuses it, so this check has nothing to say.
	body := bytes.TrimSpace(raw)
	if len(body) == 0 || body[0] != '{' || !json.Valid(body) {
		return nil
	}

	// A valid object always decodes into the probe. A failure fails closed.
	if err := json.Unmarshal(body, &probe); err != nil {
		return fmt.Errorf("%w: %s", job.ErrInvalid, errLabelsShape)
	}

	if probe.RequiredLabels == nil {
		return nil
	}

	var members map[string]json.RawMessage

	labels := bytes.TrimSpace(probe.RequiredLabels)
	if len(labels) == 0 || labels[0] != '{' || json.Unmarshal(labels, &members) != nil {
		return fmt.Errorf("%w: %s", job.ErrInvalid, errLabelsShape)
	}

	for _, v := range members {
		if v = bytes.TrimSpace(v); len(v) == 0 || v[0] != '"' {
			return fmt.Errorf("%w: %s", job.ErrInvalid, errLabelsShape)
		}
	}

	return nil
}

// startLabels refuses required labels that break the label syntax, and returns
// a copy of them for the request. An empty object is no labels.
//
// Defense in depth: the job service checks the required labels too. This check
// stays so that labels that break the syntax are refused at the boundary,
// before the service sees them, and it does not rely on the service. The
// request gets its own copy, so that it never shares memory with the body.
func startLabels(in map[string]string) (map[string]string, error) {
	if err := job.ValidateRequiredLabels(in); err != nil {
		return nil, err
	}

	var out map[string]string
	if len(in) > 0 {
		out = maps.Clone(in)
	}

	return out, nil
}

// startRequest builds the request to the job service from the body. It checks
// each field against an allowlist and refuses a value without changing it.
func (h *Handler) startRequest(r *http.Request, t *target, b *startBody, key string) (job.StartRequest, error) {
	facts := requestfacts.Read(r, sessionauth.AuditChannel(r, channelHeader))

	if b.Unit == nil || b.Unit.Tool == "" || b.Unit.Name == "" {
		return job.StartRequest{}, fmt.Errorf("%w: name the unit with its tool and its name", errBody)
	}

	// The wire form of the tool is its lowercase code, as in the document of
	// a job. The label of the glossary reads as well: OpenTofu.
	unit, err := identity.UnitObject(strings.ToLower(b.Unit.Tool), t.ns.Name, b.Unit.Name)
	if err != nil || ident.HasHidden(b.Unit.Name) || !utf8.ValidString(b.Unit.Name) {
		return job.StartRequest{}, fmt.Errorf("%w: %s", job.ErrInvalid, "the tool or the name of the unit is not valid")
	}

	op := job.Operation(b.Operation)
	if !op.Valid() {
		return job.StartRequest{}, fmt.Errorf("%w: use plan, apply, destroy or refresh", job.ErrInvalid)
	}

	labels, err := startLabels(b.RequiredLabels)
	if err != nil {
		return job.StartRequest{}, err
	}

	// The pool and the code location decide which hosts run which code. The
	// body may name them, and the service then checks the extra actions:
	// namespace:manage-runners for a pool and unit:define-steps for a
	// location. Without them the server takes the only job pool of the
	// namespace, and refuses a unit with no code location.
	var loc job.Location
	if l := b.Location; l != nil {
		loc = job.Location{
			Connection: l.Connection, Repository: l.Repository, Ref: l.Ref, Directory: l.Directory,
			Revision: l.Revision,
		}
	}

	return job.StartRequest{
		Unit: unit, Operation: op, Purpose: "", Executor: "", Location: loc, Pool: b.Pool, RequiredLabels: labels,
		Edits: nil, Delivery: "",
		Source: job.SourceAPI, IdempotencyKey: key, Reason: b.Reason, BreakGlass: nil, Trigger: nil,
		Channel:  facts.Channel(),
		SourceIP: facts.SourceIP(), UserAgent: facts.UserAgent(),
		RequestID: facts.RequestID(),
	}, nil
}

// refusalsOf runs the checks of the body whose refusal writes an audit
// entry: the code location, the break-glass reason and the operation.
func (h *Handler) refusalsOf(
	r *http.Request, p identity.Principal, req job.StartRequest, b *startBody,
) (job.StartRequest, error) {
	if err := h.checkLocation(r, p, &req, b); err != nil {
		return job.StartRequest{}, err
	}

	req, err := h.breakGlassOf(r, p, req, b)
	if err != nil {
		return job.StartRequest{}, err
	}
	err = h.authorizeStart(r, p, &req)

	return req, err
}

// authorizeStart checks the runner operation before admission or a call to
// the starter. Defense in depth: the service checks the resolved unit and
// the planned executor again. The recorder writes one entry on failure.
func (h *Handler) authorizeStart(r *http.Request, p identity.Principal, req *job.StartRequest) error {
	var spec job.Spec
	spec.Unit, spec.Operation, spec.Executor = req.Unit, req.Operation, job.ExecutorRunner
	needs, err := job.StartRequirements(spec, nil)
	if err != nil {
		return err
	}
	return h.guard.Authorize(r.Context(), r, p, needs[0].Action, req.Unit)
}

// checkLocation refuses a code location whose repository job.CheckRepository
// refuses, for example a URL with credentials or with an address as its host.
// The refusal writes an audit entry, like each other refusal of the start. The
// entry holds a fixed reason and never the repository.
//
// Defense in depth: the planner of the job service checks the whole code
// location. This check stays so that a repository with credentials is refused
// at the boundary, before any other layer holds it.
func (h *Handler) checkLocation(
	r *http.Request, p identity.Principal, req *job.StartRequest, b *startBody,
) error {
	if b.Location == nil {
		return nil
	}

	if err := job.CheckRepository(b.Location.Repository); err != nil {
		h.guard.Record(r.Context(), r, p, refusal.Denial{
			Action: requestedAction(req), Object: req.Unit, Reason: reasonLocation, ReasonWithin: nil, Window: 0,
		})

		return fmt.Errorf("location: %w", err)
	}

	return nil
}

// breakGlassOf applies withBreakGlass. A refused break-glass reason writes an
// audit entry, like each other refusal of the start.
func (h *Handler) breakGlassOf(
	r *http.Request, p identity.Principal, req job.StartRequest, b *startBody,
) (job.StartRequest, error) {
	out, err := withBreakGlass(req, b)
	if err != nil {
		action, object := deniedTarget(err, &req)
		h.guard.Record(r.Context(), r, p, refusal.Denial{
			Action: action, Object: object, Reason: reasonBreakGlassReason, ReasonWithin: nil, Window: 0,
		})
	}

	return out, err
}

// withBreakGlass sets the break-glass of req when the body holds
// breakFreezeReason. The job service checks the action, the reason and the
// active freeze again. A body without the field starts no break-glass.
func withBreakGlass(req job.StartRequest, b *startBody) (job.StartRequest, error) {
	if b.BreakFreezeReason == nil {
		return req, nil
	}

	err := job.CheckReason(*b.BreakFreezeReason)
	if err != nil {
		// The refused request stays whole: the caller names its unit in the audit entry.
		return req, err
	}

	req.BreakGlass = &job.BreakGlass{Reason: *b.BreakFreezeReason, Freeze: ""}

	return req, nil
}
