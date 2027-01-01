package jobs

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"time"

	"opendustpan.org/opendustpan/internal/api/problem"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/internal/pagetoken"
	"opendustpan.org/opendustpan/internal/plansummary"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/secret"
)

const (
	// planSummaryPath is the path of the readable form of the stored plan.
	planSummaryPath = jobPath + "/plan/summary"
	// maxPlanDisplay is the largest readable plan that the server shows, in
	// bytes.
	maxPlanDisplay = 64 << 20
	// planReadsPerPrincipal and planReadsTotal are the largest numbers of plan
	// reads of one principal and of the server that run at one time. A read
	// holds the whole readable plan in memory.
	planReadsPerPrincipal = 2
	planReadsTotal        = 4
	// planAnswersPerPrincipal and planAnswersTotal are the largest numbers of
	// plan requests of one principal and of the server that are open at one
	// time. An answer that waits for its client holds only its page.
	planAnswersPerPrincipal = 4
	planAnswersTotal        = 32
	// maxPlanPage ends a page early, in bytes of its texts. A page always has
	// one change, and a change has a limit of its own.
	maxPlanPage = 4 << 20
	// planValueNames is about the length of the JSON names of one value, in
	// bytes.
	planValueNames = 128
	// planWriteTimeout is the longest time that the write of an answer takes. A
	// client that does not read must not hold the memory of a page.
	planWriteTimeout = 30 * time.Second
	// noStore is the Cache-Control of each answer of the plan routes.
	noStore = "no-store"
)

var (
	errPlanNotAvailable = errors.New("the job has no complete plan: if its plan phase still runs, " +
		"send the request again when the phase ends. If the phase failed, read its log")
	errPlanNoDisplay = errors.New("the runner stored no readable plan for the job, so nobody can see what it changes")
	errPlanRedacted  = errors.New("the plan was redacted or has expired: start a new job to get a new plan")
	errPlanTooLarge  = errors.New("the plan is too large to show: read the log of the plan phase")
	errPlanFormat    = errors.New("the server cannot read the stored plan: read the log of the plan phase")
	errPlanBusy      = errors.New("too many plan reads run: send the request again later")
)

// planSummaryResponse is one page of the summary of a stored plan.
type planSummaryResponse struct {
	// PlanBinding is the plan that this answer shows. An approval takes it
	// back as it is, and so binds to this plan.
	PlanBinding bindingBody `json:"planBinding"`
	Tool        string      `json:"tool"`
	// Revealed says that the values are not masked.
	Revealed  bool       `json:"revealed"`
	CreatedAt time.Time  `json:"createdAt"`
	ExpiresAt *time.Time `json:"expiresAt,omitempty"`
	// Counts, NeedsAttention and UnknownValues count the whole plan, and not
	// the page.
	Counts         planCounts           `json:"counts"`
	NeedsAttention int                  `json:"needsAttention"`
	UnknownValues  int                  `json:"unknownValues"`
	NotListed      planNotListed        `json:"notListed"`
	Changes        []planChangeResponse `json:"changes"`
	NextPageToken  string               `json:"nextPageToken,omitempty"`
}

// planCounts counts the changes of each kind.
type planCounts struct {
	Create  int `json:"create"`
	Update  int `json:"update"`
	Replace int `json:"replace"`
	Delete  int `json:"delete"`
	Read    int `json:"read"`
	Forget  int `json:"forget"`
	Move    int `json:"move"`
	Import  int `json:"import"`
	Unknown int `json:"unknown"`
}

// planNotListed counts what the plan holds and the changes do not show. A
// missing count means that the plan does not tell.
type planNotListed struct {
	Outputs *int `json:"outputs,omitempty"`
	Drift   *int `json:"drift,omitempty"`
}

// planChangeResponse is what the plan does to one resource.
type planChangeResponse struct {
	Address string `json:"address"`
	// Deposed is the key of an old copy of the resource that a failed
	// replacement left behind. The change is then about that copy.
	Deposed        string                    `json:"deposed,omitempty"`
	Type           string                    `json:"type"`
	Kind           string                    `json:"kind"`
	ReplaceOrder   string                    `json:"replaceOrder,omitempty"`
	MovedFrom      string                    `json:"movedFrom,omitempty"`
	Importing      bool                      `json:"importing"`
	ToolAction     string                    `json:"toolAction,omitempty"`
	NeedsAttention bool                      `json:"needsAttention"`
	Values         []planValueChangeResponse `json:"values"`
	UnknownValues  int                       `json:"unknownValues"`
	ValuesOmitted  int                       `json:"valuesOmitted"`
}

// planValueChangeResponse is one value that changes.
type planValueChangeResponse struct {
	Path   string            `json:"path"`
	Before planValueResponse `json:"before"`
	After  planValueResponse `json:"after"`
}

// planValueResponse is one side of a value. Value is set only when State is
// "value", and Size only when it is "omitted". Reason is set when State is
// "masked", and when it is "unknown" and the server masks the value too.
type planValueResponse struct {
	State  string          `json:"state"`
	Value  json.RawMessage `json:"value,omitempty"`
	Reason string          `json:"reason,omitempty"`
	Size   int             `json:"size,omitempty"`
	// HiddenPart is true when State is "unknown" and the plan holds a part of
	// the value that this answer does not show.
	HiddenPart bool `json:"hiddenPart,omitempty"`
}

// planPage is the part of a summary that a request asks for.
type planPage struct {
	// plan is the ID of the plan that the page token names, or empty for the
	// first page.
	plan string
	from int
	size int
}

// planTokenWire is the content of a page token of a plan summary.
type planTokenWire struct {
	Plan string `json:"p"`
	From int    `json:"f"`
}

// getPlanSummary answers GET .../jobs/{job_id}/plan/summary with one page of
// the masked summary of the stored plan. The route wrapper allowed job:read
// and job:read-plans on the unit of the job.
func (h *Handler) getPlanSummary(w http.ResponseWriter, r *http.Request, p identity.Principal, t *target) {
	ctx := r.Context()

	// Each answer is no-store, the errors too.
	w.Header().Set("Cache-Control", noStore)

	if h.refuseDamaged(ctx, w, t) {
		return
	}

	page, err := parsePlanQuery(r)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	plan, err := storedPlan(&t.job)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	reader, ok := h.planReaders[t.obj.Tool()]
	if !ok {
		h.writeError(ctx, w, errPlanFormat)

		return
	}

	release, ok := h.planAnswers.acquire(p.Subject)
	if !ok {
		h.writeError(ctx, w, errPlanBusy)

		return
	}

	defer release()

	answer, err := h.encodePlan(p.Subject, func() (*planSummaryResponse, error) {
		return h.readPlanPage(ctx, t, plan, page, reader.Summarize)
	})
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	// Defense in depth: the route checks access before it opens the plan.
	// A grant can lapse while the server reads and encodes the page.
	rt := h.planSummaryRoute()
	if err = h.authorizeRow(r.WithContext(access.WithoutRequestCache(ctx)), p, t, &rt); err != nil {
		h.writeError(ctx, w, err)

		return
	}

	h.writePlan(ctx, w, answer)
}

// encodePlan reads a page of a plan with read and returns it as JSON. It holds
// a slot of the plan reads only until the page is encoded, so a client that
// does not read its answer never holds the plan or the slot.
func (h *Handler) encodePlan(subject string, read func() (*planSummaryResponse, error)) ([]byte, error) {
	release, ok := h.planReads.acquire(subject)
	if !ok {
		return nil, errPlanBusy
	}

	defer release()

	answer, err := read()
	if err != nil {
		return nil, err
	}

	var out bytes.Buffer

	// The answer is JSON and never a part of a page, so it needs no escapes of
	// HTML. Such an escape takes six bytes for one.
	enc := json.NewEncoder(&out)
	enc.SetEscapeHTML(false)

	if err = enc.Encode(answer); err != nil {
		return nil, fmt.Errorf("encode the page of a plan: %w", err)
	}

	return out.Bytes(), nil
}

// writePlan writes the answer with a time limit. It then removes the limit,
// because the connection can serve another request.
func (h *Handler) writePlan(ctx context.Context, w http.ResponseWriter, answer []byte) {
	rc := http.NewResponseController(w)

	// The network compares the limit with the real time, and not with the clock
	// that the caller of the handler can set.
	err := rc.SetWriteDeadline(time.Now().Add(planWriteTimeout))
	if err != nil && !errors.Is(err, http.ErrNotSupported) {
		h.writeError(ctx, w, fmt.Errorf("set the time limit of the answer: %w", err))

		return
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)

	_, err = w.Write(answer)

	err = errors.Join(err, rc.Flush(), rc.SetWriteDeadline(time.Time{}))
	if err != nil && !errors.Is(err, http.ErrNotSupported) {
		h.logger.DebugContext(ctx, "end the answer of a plan failed", slog.String("error", err.Error()))
	}
}

// planRoutes returns the routes that show a stored plan. Without an artifact
// reader the server shows no plan. A route without its readers is not served.
func (h *Handler) planRoutes() []Route {
	if h.artifacts == nil {
		return nil
	}

	var routes []Route

	if len(h.planReaders) > 0 {
		routes = append(routes, h.planSummaryRoute())
	}

	if len(h.planRevealers) > 0 {
		routes = append(routes, h.planRevealRoute())
	}

	return routes
}

func (h *Handler) planSummaryRoute() Route {
	return Route{
		Method: http.MethodGet, Path: planSummaryPath,
		Scope: ScopeAuthorized, Reads: []identity.Action{identity.ActionJobRead},
		Actions: []identity.Action{identity.ActionJobReadPlans}, Filters: nil, Writes: nil,
		IdempotencyKey: false, ETag: false, ServesDamaged: false, Resolve: h.resolveJob, Serve: h.getPlanSummary,
	}
}

// parsePlanQuery reads the query of the summary.
func parsePlanQuery(r *http.Request) (planPage, error) {
	query := queryOf(r)
	if query.Err() != nil {
		return planPage{}, fmt.Errorf("%w: the query cannot be read", errInvalidQuery)
	}

	size, err := parsePageSize(query.Get("pageSize"))
	if err != nil {
		return planPage{}, err
	}

	return parsePlanToken(query.Get("pageToken"), size)
}

// parsePlanToken returns the page that the token names.
func parsePlanToken(raw string, size int) (planPage, error) {
	if raw == "" {
		return planPage{plan: "", from: 0, size: size}, nil
	}

	var wire planTokenWire
	if err := pagetoken.Decode(raw, &wire); err != nil || wire.Plan == "" || wire.From < 1 {
		return planPage{}, errPageToken
	}

	return planPage{plan: wire.Plan, from: wire.From, size: size}, nil
}

// storedPlan returns the plan that the newest plan phase of j stored. It never
// returns an older plan in its place. A phase before the current one succeeded.
// The plan of any other phase can be incomplete: a tool can write a part of its
// plan and then fail.
func storedPlan(j *job.Job) (*job.PlanRef, error) {
	for i := range slices.Backward(j.Phases) {
		if j.Phases[i].Kind != job.PhasePlan {
			continue
		}

		plan := j.Phases[i].Plan

		switch part := plan.Part(job.OutputPlanDisplay); {
		case i >= j.Current:
			return nil, errPlanNotAvailable
		case plan != nil && !plan.RedactedAt.IsZero():
			return nil, errPlanRedacted
		case plan != nil && part == nil:
			return nil, errPlanNoDisplay
		case part == nil:
			return nil, errPlanNotAvailable
		case part.Size > maxPlanDisplay:
			return nil, errPlanTooLarge
		}

		return plan, nil
	}

	return nil, errPlanNotAvailable
}

// planRead is the read of a summary from the readable part of a plan.
type planRead func(context.Context, io.Reader) (plansummary.UnitSummary, error)

// readPlanPage reads the plan with read and returns one page of its summary.
func (h *Handler) readPlanPage(
	ctx context.Context, t *target, plan *job.PlanRef, page planPage, read planRead,
) (*planSummaryResponse, error) {
	summary, err := h.readPlan(ctx, t, plan, read)
	if err != nil {
		return nil, err
	}

	answer, err := planAnswer(plan, page, &summary)
	if err != nil {
		return nil, err
	}

	answer.Tool = toolLabel(t.obj.Tool())

	return answer, nil
}

// readPlan reads the readable part of the plan to its end with read. The store
// checks the hash of the part at its end, so an answer always shows the plan of
// the binding.
func (h *Handler) readPlan(
	ctx context.Context, t *target, plan *job.PlanRef, read planRead,
) (plansummary.UnitSummary, error) {
	var none plansummary.UnitSummary

	part, err := h.artifacts.OpenPlanPart(ctx, t.ns.Name, plan.ID, job.OutputPlanDisplay)
	if err != nil {
		return none, planPartError(err)
	}

	summary, err := read(ctx, part)

	err = errors.Join(planReadError(err), part.Close())
	if err != nil {
		return none, err
	}

	return summary, nil
}

// planPartError maps the errors of the open of a part. The job names the plan,
// so a plan that the store no longer has is deleted content.
func planPartError(err error) error {
	if errors.Is(err, job.ErrNotFound) || errors.Is(err, secret.ErrShredded) {
		return errPlanRedacted
	}

	return fmt.Errorf("open the stored plan: %w", err)
}

// planReadError maps the errors of a reader. It drops the text of a refusal,
// so that no text of a plan can reach an answer.
//
// Defense in depth: the readers put no text of a plan in an error. This mapping
// stays so that the answer does not rely on them.
func planReadError(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, secret.ErrShredded):
		return errPlanRedacted
	case errors.Is(err, plansummary.ErrPlanTooLarge):
		return errPlanTooLarge
	case errors.Is(err, plansummary.ErrPlanFormat):
		return errPlanFormat
	default:
		return fmt.Errorf("read the stored plan: %w", err)
	}
}

// classifyPlan maps the refusals of a read of a stored plan.
func classifyPlan(err error) (problem.Problem, bool) {
	switch {
	case errors.Is(err, errPlanNotAvailable):
		return problem.New(http.StatusNotFound, errcode.JobPlanNotAvailable, errPlanNotAvailable.Error()), true
	case errors.Is(err, errPlanNoDisplay):
		return problem.New(http.StatusNotFound, errcode.JobPlanNotAvailable, errPlanNoDisplay.Error()), true
	case errors.Is(err, errPlanRedacted):
		return problem.New(http.StatusGone, errcode.JobPlanRedacted, errPlanRedacted.Error()), true
	case errors.Is(err, errPlanTooLarge):
		return problem.New(http.StatusUnprocessableEntity, errcode.JobPlanTooLarge, errPlanTooLarge.Error()), true
	case errors.Is(err, errPlanFormat):
		return problem.New(http.StatusUnprocessableEntity, errcode.JobPlanUnreadable, errPlanFormat.Error()), true
	case errors.Is(err, errPlanBusy):
		return problem.New(http.StatusTooManyRequests, errcode.JobLimit, errPlanBusy.Error()), true
	case errors.Is(err, errPlanReplaced):
		return problem.New(http.StatusConflict, errcode.JobPlanChanged, errPlanReplaced.Error()), true
	case errors.Is(err, errRevealSlow):
		return problem.New(http.StatusBadRequest, errcode.RequestBodyInvalid, errRevealSlow.Error()), true
	case errors.Is(err, errRevealStale):
		return problem.New(http.StatusForbidden, errcode.MFAFreshStepRequired, errRevealStale.Error()), true
	default:
		return classifyStart(err)
	}
}

// planAnswer returns one page of the summary, with no tool.
func planAnswer(
	plan *job.PlanRef, page planPage, summary *plansummary.UnitSummary,
) (*planSummaryResponse, error) {
	// A token of another plan, or of no page of this one, does not belong to
	// this query. The same answer covers both.
	if (page.plan != "" && page.plan != plan.ID) || (page.from > 0 && page.from >= len(summary.Changes)) {
		return nil, errPageToken
	}

	out := &planSummaryResponse{
		PlanBinding: bindingOf(plan.Binding()), Tool: "", Revealed: false,
		CreatedAt: plan.CreatedAt, ExpiresAt: timeOrNil(plan.ExpiresAt),
		Counts: countKinds(summary.Changes), NeedsAttention: 0, UnknownValues: 0,
		NotListed: planNotListed{Outputs: summary.Outputs, Drift: summary.Drift},
		Changes:   []planChangeResponse{}, NextPageToken: "",
	}

	for i := range summary.Changes {
		change := &summary.Changes[i]
		out.UnknownValues += change.UnknownValues

		if change.NeedsAttention() {
			out.NeedsAttention++
		}
	}

	last := min(page.from+page.size, len(summary.Changes))
	end := page.from

	for size := 0; end < last && size < maxPlanPage; end++ {
		change := &summary.Changes[end]
		size += textSize(change)

		out.Changes = append(out.Changes, planChangeOf(change))
	}

	if end < len(summary.Changes) {
		token, err := pagetoken.Encode(planTokenWire{Plan: plan.ID, From: end})
		if err != nil {
			return nil, fmt.Errorf("page token of a plan: %w", err)
		}

		out.NextPageToken = token
	}

	return out, nil
}

// textSize returns about the length in bytes of the texts of c in the answer.
func textSize(c *plansummary.ResourceChange) int {
	size := jsonSize(c.Address) + jsonSize(c.Type) + jsonSize(c.MovedFrom) + jsonSize(c.Deposed)

	for i := range c.Values {
		v := &c.Values[i]
		size += planValueNames + jsonSize(v.Path) + v.Before.Len() + v.After.Len()
	}

	return size
}

// jsonSize returns the length in bytes of s in a JSON text. A control character
// takes six bytes there, so a plan could make a page six times too large.
func jsonSize(s string) int {
	const escape = len(`\u0000`)

	size := len(s)

	for i := range len(s) {
		if s[i] < ' ' {
			size += escape - 1
		}
	}

	return size
}

// bindingOf returns the wire form of b.
func bindingOf(b job.PlanBinding) bindingBody {
	return bindingBody{
		Plan: b.Plan, DisplaySHA256: b.DisplaySHA256, ApplySHA256: b.ApplySHA256, StateVersion: b.StateVersion,
	}
}

// countKinds counts the changes of each kind. A kind that it does not know
// counts as unknown.
func countKinds(changes []plansummary.ResourceChange) planCounts {
	by := map[plansummary.ChangeKind]int{}

	for i := range changes {
		by[changes[i].Kind]++
	}

	out := planCounts{
		Create: by[plansummary.ChangeCreate], Update: by[plansummary.ChangeUpdate],
		Replace: by[plansummary.ChangeReplace], Delete: by[plansummary.ChangeDelete],
		Read: by[plansummary.ChangeRead], Forget: by[plansummary.ChangeForget],
		Move: by[plansummary.ChangeMove], Import: by[plansummary.ChangeImport], Unknown: 0,
	}

	known := out.Create + out.Update + out.Replace + out.Delete + out.Read + out.Forget + out.Move + out.Import
	out.Unknown = len(changes) - known

	return out
}

// planChangeOf returns the wire form of c.
func planChangeOf(c *plansummary.ResourceChange) planChangeResponse {
	out := planChangeResponse{
		Address: c.Address, Deposed: c.Deposed, Type: c.Type, Kind: string(c.Kind), ReplaceOrder: string(c.Order),
		MovedFrom: c.MovedFrom, Importing: c.Importing, ToolAction: c.ToolAction,
		NeedsAttention: c.NeedsAttention(), Values: make([]planValueChangeResponse, 0, len(c.Values)),
		UnknownValues: c.UnknownValues, ValuesOmitted: c.ValuesOmitted,
	}

	for i := range c.Values {
		v := &c.Values[i]
		out.Values = append(out.Values, planValueChangeResponse{
			Path: v.Path, Before: planValueOf(v.Before), After: planValueOf(v.After),
		})
	}

	return out
}

// planValueOf returns the wire form of v.
func planValueOf(v plansummary.PlanValue) planValueResponse {
	return planValueResponse{
		State: string(v.State()), Value: v.JSON(), Reason: string(v.Reason()), Size: v.Size(),
		HiddenPart: v.HiddenPart(),
	}
}
