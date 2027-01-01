package jobs

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"time"

	"opendustpan.org/opendustpan/internal/api/approvalinfo"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/jobtoken"
	"opendustpan.org/opendustpan/pkg/runner"
)

// jobResponse is the answered document of a job read. A step answers its
// name, role and phase, and never its arguments or its variables. The name of
// the unit is the name at the start of the job; the unit ID stays the same
// after a rename. Pool is the name of the runner pool, the value that a start
// request takes. PoolID is the ID of the pool. A pool that no longer exists, or
// that belongs to another namespace, has no name in the answer.
type jobResponse struct {
	ID          string       `json:"id"`
	Namespace   string       `json:"namespace"`
	Unit        unitResponse `json:"unit"`
	Operation   string       `json:"operation"`
	Purpose     string       `json:"purpose,omitempty"`
	Executor    string       `json:"executor"`
	State       string       `json:"state"`
	Outcome     string       `json:"outcome,omitempty"`
	OutcomeCode string       `json:"outcomeCode,omitempty"`
	// ChangeHold is absent on lists and mutations, null on a read with no
	// open hold, and an object on a read with a recorded opening.
	ChangeHold **changeHoldResponse `json:"changeHold,omitempty"`
	// UnstoredState lists the recovery files of the changing steps of the
	// job, newest first. It is absent on lists and mutations.
	UnstoredState []unstoredStateResponse `json:"unstoredState,omitempty"`
	Wait          string                  `json:"wait,omitempty"`
	// WaitsFor is the ID of the job or of the change freeze that holds a queued
	// job, or the kind of the object with the manual lock that holds it.
	WaitsFor     string            `json:"waitsFor,omitempty"`
	Reason       string            `json:"reason,omitempty"`
	Location     locationResponse  `json:"location"`
	Pool         string            `json:"pool,omitempty"`
	PoolID       string            `json:"poolID,omitempty"`
	Profiles     []profileResponse `json:"profiles,omitempty"`
	Defaulted    []string          `json:"defaulted,omitempty"`
	RefProtected bool              `json:"refProtected"`
	// Execution tells where the steps and the time limits of a runner job came
	// from. A write-back job has none.
	Execution *executionResponse `json:"execution,omitempty"`
	// RequiredLabels are the labels that a runner must hold to claim a phase
	// of the job. It is always present, and the empty object for a job that
	// requires no label, so that the answer shows the effective value.
	RequiredLabels map[string]string `json:"requiredLabels"`
	// MissingLabels are the required labels that no runner of the pool of a
	// queued or dispatched job reports. The read of one job fills it.
	MissingLabels map[string]string `json:"missingLabels,omitempty"`
	// LabelWait tells why the job waits when MissingLabels is not empty.
	LabelWait  *labelWaitResponse `json:"labelWait,omitempty"`
	Steps      []stepResponse     `json:"steps"`
	Phases     []phaseResponse    `json:"phases"`
	Current    int                `json:"current"`
	StartedBy  string             `json:"startedBy,omitempty"`
	Source     string             `json:"source,omitempty"`
	Agent      string             `json:"agent,omitempty"`
	AgentMode  string             `json:"agentMode,omitempty"`
	BreakGlass *breakGlassBody    `json:"breakGlass,omitempty"`
	Trigger    *triggerResponse   `json:"trigger,omitempty"`
	// WriteBack is present for a write-back job. Notice is in the answer to its
	// start only.
	WriteBack *writeBackResponse `json:"writeBack,omitempty"`
	Notice    string             `json:"notice,omitempty"`
	Delivery  *deliveryResponse  `json:"delivery,omitempty"`
	Push      *pushResponse      `json:"push,omitempty"`
	Cleanup   *cleanupResponse   `json:"cleanup,omitempty"`
	Closed    *closedResponse    `json:"closed,omitempty"`
	// Restored is the mark of the restore that rolled the job back.
	Restored *restoredResponse `json:"restored,omitempty"`
	// TokenLimit is what the job token can do in the current phase. A job that
	// can have no live job token has none.
	TokenLimit   *tokenLimitResponse `json:"tokenLimit,omitempty"`
	Verification string              `json:"verification,omitempty"`
	// VerifiedBy is the rule that showed that the commit of the state has the change.
	VerifiedBy string `json:"verifiedBy,omitempty"`
	// VerificationReason tells why the job is not verified.
	VerificationReason string    `json:"verificationReason,omitempty"`
	Version            int64     `json:"version"`
	CreatedAt          time.Time `json:"createdAt"`
	UpdatedAt          time.Time `json:"updatedAt"`
}

// restoredResponse is the mark of a restore on a job: the job had not ended in
// the backup.
type restoredResponse struct {
	// Restore is the ID of the restore, empty for a restore with no record.
	Restore string    `json:"restore,omitempty"`
	At      time.Time `json:"at"`
	// StateInBackup is the state of the job in the backup.
	StateInBackup string `json:"stateInBackup"`
	// Live is what the job did when the restore replaced the data. It is absent
	// when no change of the job ran or had begun at that time.
	Live *liveJobResponse `json:"live,omitempty"`
}

// liveStateUnknown is the state of a job whose stored record did not decode when
// the restore replaced the data.
const liveStateUnknown = "unknown"

// liveJobResponse is what a job did when a restore replaced the data. The result of its
// change is not known.
type liveJobResponse struct {
	// State is the state of the job, or "unknown".
	State string `json:"state"`
	// Step is the step that had begun and that makes a change. It is absent when
	// the job had recorded no such step in the phase of the change.
	Step string `json:"step,omitempty"`
	// Branch is the branch of a write-back whose commit had begun. The commit can
	// exist there.
	Branch string `json:"branch,omitempty"`
}

// restoredOf returns the mark of the restore m, or nil for none.
func restoredOf(m *job.RestoreMark) *restoredResponse {
	if m == nil {
		return nil
	}

	out := &restoredResponse{Restore: m.Restore, At: m.At, StateInBackup: string(m.State), Live: nil}

	if m.Live != nil {
		out.Live = &liveJobResponse{
			State: cmp.Or(string(m.Live.State), liveStateUnknown), Step: m.Live.Step, Branch: m.Live.Branch,
		}
	}

	return out
}

// executionResponse is the evidence of the execution settings of a job.
type executionResponse struct {
	StepsOrigin originResponse `json:"stepsOrigin"`
	// Timeouts are the time limits of the phases, as Go durations such as
	// 1h0m0s. A phase that is not in the object has no limit of its own.
	Timeouts       map[string]string `json:"timeouts"`
	TimeoutsOrigin originResponse    `json:"timeoutsOrigin"`
}

// originResponse tells where a value of the execution settings came from.
type originResponse struct {
	Source string `json:"source"`
	// Profile is the ID of a profile. Revision and Digest name its block.
	Profile  string `json:"profile,omitempty"`
	Revision int    `json:"revision,omitempty"`
	Digest   string `json:"digest,omitempty"`
}

// tokenLimitResponse is the limit of the job token of a job. Actions are the
// actions on the unit of the job, and StartupReads are the reads that the tool
// makes at its start for the organization of the job.
type tokenLimitResponse struct {
	Actions      []string `json:"actions"`
	StartupReads []string `json:"startupReads"`
}

// tokenLimitOf returns what the rule of job tokens allows the job token of j in
// its current phase. The grants of the starter and the access limits can still
// refuse one of these actions. It returns nil when no job token of j can be live, for
// example while the job waits for an approval: the phase that waits has no token
// yet, and the answer must not show rights that nothing has.
func tokenLimitOf(j *job.Job) *tokenLimitResponse {
	if j.Spec.Executor != job.ExecutorRunner || !jobtoken.JobStateLive(j.State) {
		return nil
	}

	allowed := identity.JobTokenPlanActions()
	if j.PassedApply() {
		allowed = identity.JobTokenApplyActions()
	}

	out := &tokenLimitResponse{
		Actions: make([]string, 0, len(allowed)), StartupReads: identity.JobTokenStartupReads(),
	}

	for _, action := range allowed {
		out.Actions = append(out.Actions, string(action))
	}

	return out
}

type unitResponse struct {
	ID   string `json:"id"`
	Tool string `json:"tool"`
	Name string `json:"name"`
	// Deleted is true when the stack or the workspace of a damaged job is
	// deleted. Tool and Name are then empty.
	Deleted bool `json:"deleted,omitempty"`
}

// toUnitResponse maps the object of a job to its wire shape. deleted is the ID
// of the unit when it is deleted, else empty.
func toUnitResponse(obj identity.Object, deleted string) unitResponse {
	if deleted != "" {
		return unitResponse{ID: deleted, Tool: "", Name: "", Deleted: true}
	}

	return unitOf(obj)
}

type locationResponse struct {
	Connection string `json:"connection,omitempty"`
	Repository string `json:"repository,omitempty"`
	Ref        string `json:"ref,omitempty"`
	Directory  string `json:"directory,omitempty"`
	Revision   string `json:"revision,omitempty"`
	// RevisionSource tells how the server got Revision: request for a commit of
	// the request, server for a commit that the server chose for the job, for
	// example the base commit of edits, branch for the head of the branch that Ref
	// names, and ref for another ref.
	RevisionSource string `json:"revisionSource,omitempty"`
	Source         string `json:"source,omitempty"`
}

// The sources of the effective code location of a job.
const (
	locationSourceRequest   = "request"
	locationSourceUnit      = "unit"
	locationSourceNamespace = "namespace"
)

type stepResponse struct {
	Name             string `json:"name"`
	Role             string `json:"role"`
	Phase            string `json:"phase"`
	ChangesResources bool   `json:"changesResources"`
}

// refusalResponse is one claim of the phase that a runner refused. It holds the ID of the
// runner, as the executor of a phase does. The name, the host, the labels and the pool of
// a runner need namespace:read-runners, so they are not here.
type refusalResponse struct {
	Runner string    `json:"runner"`
	Reason string    `json:"reason"`
	At     time.Time `json:"at"`
	// OthersFirstUntil is the time until which each runner that refused the
	// phase leaves it to another runner. It is not there when no other runner
	// could take the phase.
	OthersFirstUntil *time.Time `json:"othersFirstUntil,omitempty"`
}

type phaseResponse struct {
	Kind         string               `json:"kind"`
	Claims       int                  `json:"claims"`
	Executor     string               `json:"executor,omitempty"`
	Refusals     []refusalResponse    `json:"refusals"`
	StateVersion string               `json:"stateVersion,omitempty"`
	Steps        []stepRecordResponse `json:"steps"`
	Plan         *planResponse        `json:"plan,omitempty"`
	Gates        []gateResponse       `json:"gates"`
	Approvals    []approvalResponse   `json:"approvals"`
	// Decision is the decision of the gates for the plan of the phase before. It
	// is there for an apply phase whose plan has one.
	Decision   *decisionResponse `json:"decision,omitempty"`
	StartedAt  *time.Time        `json:"startedAt,omitempty"`
	FinishedAt *time.Time        `json:"finishedAt,omitempty"`
	// EarlierAttempts are the attempts of the phase whose plan became stale, the
	// oldest first. The other fields describe the attempt that goes on, except
	// Claims, Steps and ProxyRecords, which cover all attempts, and Executor, which
	// names the runner of the last claim until the next one.
	EarlierAttempts []phaseAttemptResponse `json:"earlierAttempts,omitempty"`
	// ProxyRecords says if the connection records of the phase are complete. It is
	// absent for a phase with no job proxy.
	ProxyRecords *recordsCompleteness `json:"proxyRecords,omitempty"`
}

// phaseAttemptResponse is one attempt of a plan phase that a replan ended. Claims
// and Steps count from the first attempt to the end of this one.
type phaseAttemptResponse struct {
	Claims       int        `json:"claims"`
	Steps        int        `json:"steps"`
	Executor     string     `json:"executor,omitempty"`
	StateVersion string     `json:"stateVersion,omitempty"`
	Plan         string     `json:"plan,omitempty"`
	Reason       string     `json:"reason"`
	StartedAt    *time.Time `json:"startedAt,omitempty"`
	FinishedAt   *time.Time `json:"finishedAt,omitempty"`
	ReplacedAt   time.Time  `json:"replacedAt"`
}

// recordsCompleteness says if the server has each connection record of a phase.
type recordsCompleteness struct {
	// State is pending, complete or not-complete.
	State string `json:"state"`
	// Missing is the number of the missing records, or null when it is not known.
	Missing *int64 `json:"missing"`
}

type stepRecordResponse struct {
	Name string `json:"name"`
	// ExitCode is the exit code of the step. It is null while the step has no
	// result: it runs, or its runner stopped before it reported the end.
	ExitCode   *int       `json:"exitCode"`
	StartedAt  *time.Time `json:"startedAt,omitempty"`
	FinishedAt *time.Time `json:"finishedAt,omitempty"`
	Log        *logRef    `json:"log,omitempty"`
	// CleanupMode is how the launcher ended the processes that the step left:
	// pid1, subreaper or process-group. A step that no launcher ran, or that
	// has not ended, has no mode.
	CleanupMode string `json:"cleanupMode,omitempty"`
	// RunAs is the user and the group that the launcher ran the step as. It is
	// null for a step with no record of it.
	RunAs *runAsResponse `json:"runAs"`
}

// runAsResponse is the user and the group that a step ran as.
type runAsResponse struct {
	UID uint32 `json:"uid"`
	GID uint32 `json:"gid"`
}

type logRef struct {
	ID       string `json:"id"`
	Version  int    `json:"version"`
	Size     int64  `json:"size"`
	Closed   bool   `json:"closed"`
	Redacted bool   `json:"redacted"`
}

type planResponse struct {
	ID           string             `json:"id"`
	StateVersion string             `json:"stateVersion"`
	Parts        []planPartResponse `json:"parts"`
	CreatedAt    time.Time          `json:"createdAt"`
	ExpiresAt    *time.Time         `json:"expiresAt,omitempty"`
	RedactedAt   *time.Time         `json:"redactedAt,omitempty"`
}

type planPartResponse struct {
	Kind   string `json:"kind"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
	Secret bool   `json:"secret"`
}

type gateResponse struct {
	Type string `json:"type"`
	// Name is the name of the requirement of the gate, for example "default"
	// or "default/namespace/acme". It is empty for a gate with no name.
	Name string `json:"name"`
	// Filled is the number of slots of the gate that the approvals fill, after
	// each approver has been assigned to one slot of one gate.
	Filled    int      `json:"filled"`
	Approvals int      `json:"approvals"`
	Groups    []string `json:"groups,omitempty"`
	Users     []string `json:"users,omitempty"`
	// MachineIDs holds the stable principal IDs of the service principals and
	// the persons that may approve with an access token.
	MachineIDs []string `json:"machineIds,omitempty"`
	// HumansOnly keeps access tokens out of this requirement, even for a principal in MachineIDs.
	HumansOnly bool `json:"humansOnly,omitempty"`
	// MachineEligibility describes the named IDs in order. The server sets it.
	MachineEligibility *approvalinfo.MachineEligibility `json:"machineEligibility,omitempty"`
	UnitOwners         bool                             `json:"unitOwners"`
	AllowSelf          bool                             `json:"allowSelf"`
	BindPlan           bool                             `json:"bindPlan"`
	// FreshAuthSeconds is the longest age of the fresh step of an approval of
	// the gate. It is null for a gate that asks for none.
	FreshAuthSeconds *int `json:"freshAuthSeconds"`
	// FreshAuthEnforced is false for a gate with no window, and while the
	// installation setting freshAuthEnabled is off.
	FreshAuthEnforced bool `json:"freshAuthEnforced"`
}

type approvalResponse struct {
	Gate string `json:"gate"`
	// For holds the names of the gates that the approval can fill: the gates
	// whose groups held the approver when the approver signed.
	For     []string `json:"for,omitempty"`
	Subject string   `json:"subject"`
	// Machine is true when the verdict came with an access token.
	Machine bool      `json:"machine"`
	Agent   string    `json:"agent,omitempty"`
	Verdict string    `json:"verdict"`
	Comment string    `json:"comment,omitempty"`
	At      time.Time `json:"at"`
}

// triggerResponse names the run trigger that started the job, and the subject
// of its last saver at the start.
type triggerResponse struct {
	ID    string `json:"id"`
	Saver string `json:"saver"`
}

type breakGlassBody struct {
	Reason string `json:"reason"`
	Freeze string `json:"freeze"`
}

type deliveryResponse struct {
	Delivery      string     `json:"delivery"`
	Commit        string     `json:"commit,omitempty"`
	Branch        string     `json:"branch,omitempty"`
	ReviewRequest string     `json:"reviewRequest,omitempty"`
	MergedAt      *time.Time `json:"mergedAt,omitempty"`
	DeliveredAt   *time.Time `json:"deliveredAt,omitempty"`
}

// cleanupResponse is what the server did with the branch of a write-back job
// that ended without success. Reason tells why a branch stays.
type cleanupResponse struct {
	State  string    `json:"state"`
	Branch string    `json:"branch"`
	Reason string    `json:"reason,omitempty"`
	At     time.Time `json:"at"`
}

// pushResponse is what the server knows about the direct push of an ended job that has no
// delivery. Cause and At are there only for a push that made no commit.
type pushResponse struct {
	Result string     `json:"result"`
	Cause  string     `json:"cause,omitempty"`
	Reason string     `json:"reason"`
	At     *time.Time `json:"at,omitempty"`
}

type closedResponse struct {
	VersionID string    `json:"versionID"`
	Commit    string    `json:"commit,omitempty"`
	At        time.Time `json:"at"`
}

// getJob answers GET /api/dustpan/v1/namespaces/{namespace}/jobs/{job_id}
// with the job. The route wrapper already allowed namespace:read on the
// namespace and job:read on the unit of the job.
//
// A job token gets the document of its own job with no name of a person.
func (h *Handler) getJob(w http.ResponseWriter, r *http.Request, p identity.Principal, t *target) {
	if h.refuseDamaged(r.Context(), w, t) {
		return
	}

	if !p.ClaimsJob() {
		setETag(w, &t.job)
		h.answerJob(r.Context(), w, p, &t.job)

		return
	}

	// Defense in depth: the route wrapper compares the job in the path with the job
	// of the token before the lookup. This check compares the job that the lookup
	// found, and does not rely on the wrapper.
	if string(t.job.ID) != p.JobTokenID() {
		h.writeError(r.Context(), w, errNotFound)

		return
	}

	setETag(w, &t.job)
	h.answerOwnJob(r.Context(), w, &t.job)
}

// answerJob writes the document of j for p. Only a reader of the gates gets
// the gates of each plan decision. A job token takes the separate path in
// answerOwnJob without a read of the decision records.
func (h *Handler) answerJob(ctx context.Context, w http.ResponseWriter, p identity.Principal, j *job.Job) {
	out, err := h.document(ctx, j)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	h.fillDecisions(ctx, p, j, &out)
	h.writeJSON(ctx, w, http.StatusOK, out)
}

// answerOwnJob writes the document of j for the job token of j. The document names
// no person.
func (h *Handler) answerOwnJob(ctx context.Context, w http.ResponseWriter, j *job.Job) {
	out, err := h.document(ctx, j)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	h.writeJSON(ctx, w, http.StatusOK, withoutPersons(&out))
}

// document returns the document of j with the name of its pool and its missing
// labels.
func (h *Handler) document(ctx context.Context, j *job.Job) (jobResponse, error) {
	out := h.jobResponse(j, h.freshGuard.Required(ctx))

	name, err := h.poolName(ctx, j)
	if err != nil {
		return jobResponse{}, err
	}

	out.Pool = name

	if err := h.fillChangeHold(ctx, j, &out); err != nil {
		return jobResponse{}, err
	}
	if err := h.fillUnstoredState(ctx, j, &out); err != nil {
		return jobResponse{}, err
	}

	// A failed list of the runners answers 500, and never a document that
	// says that no label is missing.
	if err := h.fillMissingLabels(ctx, j, &out); err != nil {
		return jobResponse{}, err
	}

	return out, nil
}

// answerStartedJob writes the document of a job that the start stored. A
// failed read of the pool is logged at Warn with the job ID, and the answer
// keeps the status, with poolID and without pool: a write that committed never
// gets a failure answer.
func (h *Handler) answerStartedJob(ctx context.Context, w http.ResponseWriter, status int, j *job.Job) {
	h.writeStartedJob(ctx, w, status, j, h.freshGuard.Required(ctx))
}

// answerStart is answerStartedJob for the start itself, with the notice of a
// write-back.
func (h *Handler) answerStart(ctx context.Context, w http.ResponseWriter, j *job.Job) {
	out := h.startedJob(ctx, j, h.freshGuard.Required(ctx))
	if out.WriteBack != nil {
		out.Notice = plainTextNotice
	}

	h.writeJSON(ctx, w, http.StatusCreated, out)
}

// writeStartedJob is answerStartedJob with the answer of the setting that the
// caller already read.
func (h *Handler) writeStartedJob(
	ctx context.Context, w http.ResponseWriter, status int, j *job.Job, freshRequired bool,
) {
	h.writeJSON(ctx, w, status, h.startedJob(ctx, j, freshRequired))
}

// startedJob returns the answer of a job that a request changed. A part that the
// server cannot read stays out, because the change is done.
func (h *Handler) startedJob(ctx context.Context, j *job.Job, freshRequired bool) jobResponse {
	out := h.jobResponse(j, freshRequired)

	name, err := h.poolName(ctx, j)
	if err != nil {
		h.logger.WarnContext(ctx, "the pool of a started job has no name in the answer",
			slog.String("job", string(j.ID)), slog.String("error", err.Error()))
	}

	out.Pool = name

	if err := h.fillMissingLabels(ctx, j, &out); err != nil {
		h.logger.WarnContext(ctx, "the started job has no missing labels in the answer",
			slog.String("job", string(j.ID)), slog.String("error", err.Error()))
	}

	return out
}

// poolName returns the name of the runner pool of j, or an empty name when the
// job has no pool, the pool is gone, or the pool is not in the namespace of
// the job. The server without a pool reader names no pool.
func (h *Handler) poolName(ctx context.Context, j *job.Job) (string, error) {
	if j.Spec.Pool == "" || h.pools == nil {
		return "", nil
	}

	pool, err := h.pools.Pool(ctx, j.Spec.Pool)
	if errors.Is(err, runner.ErrNotFound) {
		return "", nil
	}

	if err != nil {
		return "", fmt.Errorf("pool %s of job %s: %w", j.Spec.Pool, j.ID, err)
	}

	// Defense in depth: the store reads a pool by its ID, and the start checks
	// the namespace of the pool. This check stays so that a pool of another
	// namespace never gives its name to the answer of a job.
	if pool.Namespace != j.Spec.Unit.Namespace() {
		return "", nil
	}

	return pool.Name, nil
}

// setETag sets the ETag header of j: its version, in quotes. The version grows
// at each change of the job record.
func setETag(w http.ResponseWriter, j *job.Job) {
	w.Header().Set("ETag", etagOf(j))
}

// etagOf returns the ETag of j: its version, in quotes.
func etagOf(j *job.Job) string { return `"v` + strconv.FormatInt(j.Version, 10) + `"` }

// answerLocation maps the effective code location of s to its wire shape. It
// names the source of the location. A repository that job.CheckRepository
// refuses is answered empty.
//
// Defense in depth: the job service and the planner refuse such a repository
// at the start, so no new job holds one. This check stays so that a record
// from before that check, or from another writer of the store, never gives a
// caller the password or the user name that a repository URL can hold.
// requiredLabelsOf returns the required labels of s for the answer: a copy,
// and an empty map, not nil, for a spec that requires no label, so that the
// document always holds the member.
func requiredLabelsOf(s *job.Spec) map[string]string {
	labels := s.RequiredLabels()
	if labels == nil {
		return map[string]string{}
	}

	return labels
}

func answerLocation(s *job.Spec) locationResponse {
	l := s.Location
	out := locationResponse{
		Connection: l.Connection, Repository: l.Repository, Ref: l.Ref, Directory: l.Directory,
		Revision: l.Revision, RevisionSource: string(s.RevisionSource()), Source: "",
	}

	if !l.IsZero() {
		out.Source = locationSourceOf(s)
	}

	if job.CheckRepository(l.Repository) != nil {
		out.Repository = ""
	}

	return out
}

// locationSourceOf returns the source of the effective code location of s. A
// job that a server did not record a source for gets the source that its list
// of defaulted values gives.
func locationSourceOf(s *job.Spec) string {
	if s.LocationSource == "" {
		if slices.Contains(s.Defaulted, job.DefaultedLocation) {
			return locationSourceUnit
		}

		return locationSourceRequest
	}

	switch s.LocationSource {
	case job.LocationSourceUnit:
		return locationSourceUnit
	case job.LocationSourceNamespace:
		return locationSourceNamespace
	case job.LocationSourceRequest:
		return locationSourceRequest
	default:
		// A source that this server does not know names no source.
		return ""
	}
}

// jobResponse maps a job to its wire shape, with the values that need the clock.
func (h *Handler) jobResponse(j *job.Job, freshRequired bool) jobResponse {
	out := toJobResponse(j, h.approvers, freshRequired)

	for i := range out.Phases {
		out.Phases[i].ProxyRecords = proxyRecordsCompleteness(j, &j.Phases[i], h.clock())
	}

	return out
}

// executionOf returns the evidence of a runner job, or nil for another job.
func executionOf(s *job.Spec) *executionResponse {
	if s.Executor != job.ExecutorRunner {
		return nil
	}

	e := s.Execution()
	out := &executionResponse{
		StepsOrigin: originOf(e.StepsOrigin()), Timeouts: map[string]string{},
		TimeoutsOrigin: originOf(e.TimeoutsOrigin()),
	}

	for phase, d := range e.Timeouts() {
		out.Timeouts[string(phase)] = d.String()
	}

	return out
}

func originOf(o job.Origin) originResponse {
	return originResponse{Source: string(o.Source), Profile: o.ProfileID, Revision: o.Revision, Digest: o.Digest}
}

// toStepResponses maps the steps of a job to their wire shape.
func toStepResponses(steps []job.Step) []stepResponse {
	out := make([]stepResponse, 0, len(steps))

	for i := range steps {
		s := &steps[i]
		out = append(out, stepResponse{
			Name: s.Name, Role: string(s.Role), Phase: string(s.Phase), ChangesResources: s.ChangesResources,
		})
	}

	return out
}

// unitOf maps a unit to its wire shape.
func unitOf(u identity.Object) unitResponse {
	return unitResponse{ID: u.UnitID(), Tool: toolLabel(u.Tool()), Name: u.UnitName(), Deleted: false}
}

// toJobResponse maps a job to its wire shape.
func toJobResponse(j *job.Job, policy gate.ApproverPolicy, freshRequired bool) jobResponse {
	note := verificationNoteOf(j)
	out := jobResponse{
		ID:                 string(j.ID),
		Namespace:          j.Spec.Unit.Namespace().String(),
		Unit:               unitOf(j.Spec.Unit),
		Operation:          string(j.Spec.Operation),
		Purpose:            string(j.Spec.Purpose),
		Executor:           string(j.Spec.Executor),
		State:              string(j.State),
		Outcome:            "",
		OutcomeCode:        "",
		ChangeHold:         nil,
		UnstoredState:      nil,
		Wait:               string(j.Wait),
		WaitsFor:           j.WaitsFor,
		Reason:             j.Reason,
		Location:           answerLocation(&j.Spec),
		Pool:               "",
		PoolID:             j.Spec.Pool,
		Profiles:           profilesOf(&j.Spec),
		Defaulted:          slices.Clone(j.Spec.Defaulted),
		RefProtected:       j.Spec.RefProtected,
		RequiredLabels:     requiredLabelsOf(&j.Spec),
		MissingLabels:      nil,
		LabelWait:          nil,
		Steps:              toStepResponses(j.Spec.Steps),
		Phases:             make([]phaseResponse, 0, len(j.Phases)),
		Current:            j.Current,
		StartedBy:          j.StartedBy,
		Source:             string(j.Source),
		Agent:              j.Agent,
		AgentMode:          string(j.AgentMode),
		BreakGlass:         nil,
		Trigger:            nil,
		WriteBack:          writeBackOf(j),
		Notice:             "",
		Delivery:           deliveryOf(j.Delivery),
		Push:               pushOf(j),
		Cleanup:            cleanupOf(j),
		Closed:             closedOf(j),
		Verification:       string(j.Verification),
		VerifiedBy:         string(note.Rule),
		VerificationReason: note.Reason,
		Version:            j.Version,
		CreatedAt:          j.CreatedAt,
		UpdatedAt:          j.UpdatedAt,
		TokenLimit:         tokenLimitOf(j),
		Restored:           restoredOf(j.Restored),
		Execution:          executionOf(&j.Spec),
	}

	for i := range j.Phases {
		out.Phases = append(out.Phases, toPhaseResponse(&j.Phases[i], j, policy, freshRequired))
	}

	fillStartAction(j, &out)

	if j.BreakGlass != nil {
		bg := breakGlassBody(*j.BreakGlass)
		out.BreakGlass = &bg
	}

	if j.Trigger != nil {
		out.Trigger = &triggerResponse{ID: j.Trigger.ID, Saver: j.Trigger.Saver}
	}

	return out
}

// closedOf returns the version and commit that closed the job, if any.
func closedOf(j *job.Job) *closedResponse {
	if j.Closed == nil {
		return nil
	}

	return &closedResponse{VersionID: j.Closed.VersionID, Commit: j.Closed.Commit, At: j.Closed.At}
}

// toRefusals returns the refusals of a phase, and an empty list for none.
func toRefusals(refusals []job.Refusal) []refusalResponse {
	out := make([]refusalResponse, 0, len(refusals))

	for _, r := range refusals {
		out = append(out, refusalResponse{
			Runner:           r.Runner,
			Reason:           refusalReasonOf(r.Reason),
			At:               r.At,
			OthersFirstUntil: timeOrNil(r.OthersFirstUntil),
		})
	}

	return out
}

func deliveryOf(d *job.DeliveryResult) *deliveryResponse {
	if d == nil {
		return nil
	}

	return &deliveryResponse{
		Delivery: string(d.Delivery), Commit: d.Commit, Branch: d.Branch, ReviewRequest: d.ReviewRequest,
		MergedAt: timeOrNil(d.MergedAt), DeliveredAt: timeOrNil(d.DeliveredAt),
	}
}

// reasonPending tells why a job has no result yet, and what to do when it gets none.
const reasonPending = "the server has no result yet; after 1 day without a result, " +
	"look for a denial of job:reconcile in the audit log and check that the commit that you applied has the change"

// verificationNoteOf returns the note of the verification of j. A job with no result has
// a reason too, so that a person can see why.
func verificationNoteOf(j *job.Job) job.VerificationNote {
	if j.Verification == job.VerificationPending {
		return job.VerificationNote{Rule: "", Reason: reasonPending}
	}

	if j.VerificationNote == nil {
		return job.VerificationNote{Rule: "", Reason: ""}
	}

	return *j.VerificationNote
}

func pushOf(j *job.Job) *pushResponse {
	result, reason, ok := j.PushResult()
	if !ok {
		return nil
	}

	out := pushResponse{Result: string(result), Cause: "", Reason: reason, At: nil}
	if n := j.NoPush; n != nil {
		out.Cause, out.At = string(n.Cause), timeOrNil(n.At)
	}

	return &out
}

func cleanupOf(j *job.Job) *cleanupResponse {
	c := j.Cleanup
	if c == nil || j.Intent == nil {
		return nil
	}

	return &cleanupResponse{State: string(c.State), Branch: j.Intent.Branch, Reason: c.Reason, At: c.At}
}

// attemptsOf maps the earlier attempts of a phase to their wire shape.
func attemptsOf(earlier []job.PhaseAttempt) []phaseAttemptResponse {
	out := make([]phaseAttemptResponse, 0, len(earlier))

	for i := range earlier {
		a := &earlier[i]
		out = append(out, phaseAttemptResponse{
			Claims: a.Claims, Steps: a.Steps, Executor: a.Executor, StateVersion: a.StateVersion, Plan: a.Plan,
			Reason: a.Reason, StartedAt: timeOrNil(a.StartedAt), FinishedAt: timeOrNil(a.FinishedAt),
			ReplacedAt: a.ReplacedAt,
		})
	}

	return out
}

func toPhaseResponse(p *job.Phase, j *job.Job, policy gate.ApproverPolicy, freshRequired bool) phaseResponse {
	out := phaseResponse{
		Kind: string(p.Kind), Claims: p.Claims, Executor: p.Executor, StateVersion: p.StateVersion,
		Refusals: toRefusals(p.Refusals),
		Steps:    make([]stepRecordResponse, 0, len(p.Steps)), Plan: nil, Gates: make([]gateResponse, 0, len(p.Gates)),
		Approvals: make([]approvalResponse, 0, len(p.Approvals)), Decision: decisionOf(p.Decision),
		StartedAt: timeOrNil(p.StartedAt), FinishedAt: timeOrNil(p.FinishedAt),
		EarlierAttempts: attemptsOf(p.Earlier), ProxyRecords: nil,
	}

	for i := range p.Steps {
		out.Steps = append(out.Steps, toStepRecordResponse(&p.Steps[i]))
	}

	if pl := p.Plan; pl != nil {
		plan := &planResponse{
			ID: pl.ID, StateVersion: pl.StateVersion, Parts: make([]planPartResponse, 0, len(pl.Parts)),
			CreatedAt: pl.CreatedAt, ExpiresAt: timeOrNil(pl.ExpiresAt), RedactedAt: timeOrNil(pl.RedactedAt),
		}

		for _, part := range pl.Parts {
			plan.Parts = append(plan.Parts, planPartResponse{
				Kind: string(part.Kind), Size: part.Size, SHA256: part.SHA256, Secret: part.Secret,
			})
		}

		out.Plan = plan
	}

	_, filled := job.GatesProgress(p.Gates, p.Approvals, j.StartedBy, policy, freshRequired)

	for i := range p.Gates {
		g := &p.Gates[i]

		slots := filled[g.Name]
		status := g.Status(p.Approvals, j.StartedBy, policy, freshRequired)
		if g.Type == job.GateConfirmation && status == job.GateOpen {
			slots = 1
		}

		conditions := approvalinfo.Conditions{
			HumansOnly: g.HumansOnly, Window: g.FreshAuth.Set,
			StarterID: j.StartedByID, DestroyStep: freshRequired && j.Spec.Operation == job.OperationDestroy,
		}
		out.Gates = append(out.Gates, gateResponse{
			MachineEligibility: conditions.Describe(g.MachineIDs, g.Approvals),
			Type:               string(g.Type), Name: g.Name, Filled: slots, Approvals: g.Approvals,
			Groups: g.Groups, Users: g.Users,
			MachineIDs: g.MachineIDs, HumansOnly: g.HumansOnly,
			UnitOwners: g.UnitOwners, AllowSelf: g.AllowSelf, BindPlan: g.BindPlan,
			FreshAuthSeconds: windowOf(g.FreshAuth), FreshAuthEnforced: g.FreshAuth.Set && freshRequired,
		})
	}

	for i := range p.Approvals {
		out.Approvals = append(out.Approvals, toApprovalResponse(&p.Approvals[i]))
	}

	return out
}

// toApprovalResponse returns the wire form of a verdict.
func toApprovalResponse(a *job.Approval) approvalResponse {
	return approvalResponse{
		Gate: string(a.Gate), For: a.For, Subject: a.Subject, Machine: a.Machine(), Agent: a.Agent,
		Verdict: string(a.Verdict), Comment: a.Comment, At: a.At,
	}
}

// windowOf returns the seconds of the window f, or nil for none.
func windowOf(f gate.FreshAuth) *int {
	if !f.Set {
		return nil
	}

	return &f.Seconds
}

// toStepRecordResponse returns the response form of the record of one step.
func toStepRecordResponse(s *job.StepRecord) stepRecordResponse {
	rec := stepRecordResponse{
		Name:        s.Name,
		ExitCode:    exitCodeOf(s),
		StartedAt:   timeOrNil(s.StartedAt),
		FinishedAt:  timeOrNil(s.FinishedAt),
		Log:         nil,
		CleanupMode: cleanupModeOf(s.CleanupMode),
		RunAs:       runAsOf(s.RunAs),
	}

	if l := s.Log; l != nil {
		rec.Log = &logRef{
			ID: l.ID, Version: l.Version, Size: l.Size, Closed: !l.ClosedAt.IsZero(),
			Redacted: !l.RedactedAt.IsZero(),
		}
	}

	return rec
}

// timeOrNil returns nil for the zero time, so that a field that was never
// set is not in the answer.
func timeOrNil(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}

	return &t
}

// toolLabel maps a stored lowercase tool code to the tool label of the
// glossary ("Pulumi" or "OpenTofu"). A code without a label answers
// unchanged, so that a new tool still reads.
func toolLabel(code string) string {
	switch code {
	case "pulumi":
		return "Pulumi"
	case "opentofu":
		return "OpenTofu"
	default:
		return code
	}
}

// cleanupModeOf returns the cleanup mode of a step record for the answer. A
// stored value that is not a mode that a launcher sends, for example a row of
// another version, shows as no mode.
func cleanupModeOf(m job.CleanupMode) string {
	mode, err := job.ParseCleanupMode(string(m))
	if err != nil {
		return ""
	}

	return string(mode)
}

// refusalReasonOf returns the reason of a refused claim for the answer. A value that is
// not a refusal reason shows as no reason: a text of a runner could hold a path, a host
// name or a secret.
//
// Defense in depth: this check stays so that no other text reaches a reader of a job. It
// does not rely on the check of the release request, on the check of the change in the
// store, or on the check of the stored row.
func refusalReasonOf(r job.ReleaseReason) string {
	if !r.Counts() {
		return ""
	}

	return string(r)
}

// exitCodeOf returns the exit code of s, or nil for a step that has no result. A
// stored step with no end holds the code 0, which is not a result.
func exitCodeOf(s *job.StepRecord) *int {
	if s.FinishedAt.IsZero() {
		return nil
	}

	return &s.ExitCode
}

// runAsOf returns the response form of r, or nil for none.
func runAsOf(r *job.RunAs) *runAsResponse {
	if r == nil {
		return nil
	}

	return &runAsResponse{UID: r.UID, GID: r.GID}
}
