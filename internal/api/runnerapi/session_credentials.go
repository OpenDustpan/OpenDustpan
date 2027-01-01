package runnerapi

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/jobtoken"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/profile"
	"opendustpan.org/opendustpan/pkg/runner"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// eventCredentialsRefused names the event of the entry of a credentials
// request that the server refused after the session checks.
const eventCredentialsRefused = "credentials-refused"

// eventCredentialsFailed names the event of the entry of a credentials request
// that failed on the server after the session checks, for example because a
// store or the authorizer did not answer. The request got a 5xx answer.
const eventCredentialsFailed = "credentials-failed"

// Reason codes of the denial entries of the credentials path.
const (
	reasonClaimLost   = "claim-lost"
	reasonRetired     = "retired"
	reasonNoUnit      = "no-unit"
	reasonStarterGone = "starter-gone"
	reasonGrantLost   = "grant-lost"
	reasonSweep       = "sweep"
	reasonNotLive     = "not-live"
	reasonCanceled    = "canceled"
	reasonExpired     = "expired"
	reasonRefused     = "refused"

	reasonServerError = "server-error"
	reasonInvalidStep = "invalid-step"
	reasonUnknownStep = "unknown-step"
)

// stepNotValid stands in the denial entry for a step name that failed the
// name check. The entry never holds text that was not checked.
const stepNotValid = "(invalid)"

// errCanceledCredentials reports a credentials request of a job that a user
// canceled. The answer is 409 with protocol.ErrorCanceled.
var errCanceledCredentials = fmt.Errorf("%w: a canceled job gets no new credential", job.ErrCanceled)

// errGrantLost reports a starter of a job that keeps its record but no
// longer holds the grant to run the job, or is disabled. The answer is 403
// with grantLostMessage.
var errGrantLost = errors.New("grant lost")

// grantLostMessage is the text of the answer of errGrantLost. It names no
// principal and no grant.
const grantLostMessage = "Grant lost. The starter of the job does not hold the grant to run it now. " +
	"Read the grants of the starter."

// credentialsFailure is a refusal of the credentials path. Reason is the code
// of its entry, or empty when the failure is not a refusal (a store that does
// not answer): the entry then holds the reason server-error. Job is the job of
// the claim when it is known.
type credentialsFailure struct {
	err    error
	job    string
	reason string
}

// issuedToken is the answer of a successful issue. Git is the git credential
// of the step, or nil.
type issuedToken struct {
	secret  jobtoken.Secret
	expires time.Time
	git     *protocol.GitCredential
	// profiles are the values of the profiles of the job.
	profiles profile.JobValues
	// opened names the revisions that gave the values.
	opened []protocol.AssignmentProfile
}

// issueInput is what the issue of the token of one step reads.
type issueInput struct {
	sess    *runner.Session
	phase   *sessionPhase
	job     *job.Job
	starter *principal.Principal
	step    *job.Step
}

// credentials hands the job token of one step to the launcher of a job
// session. The session checks (key proof, live claim) ran before. The path
// checks the claim again, loads the job, and asks the token service, whose
// store checks the world in its own transaction. Each refusal after the
// session checks writes one denial entry that holds the job, the step and a
// reason code, and never a token. A step name that is not valid appears as a
// fixed placeholder. A failure of the server (a store or authorizer that does
// not answer) writes one entry with the outcome failure and the reason
// server-error, and the answer is 5xx. When the entry cannot be written, the
// request writes a log record and still fails closed.
func (h *Handler) credentials(w http.ResponseWriter, r *http.Request, c *call) {
	ctx := r.Context()

	req := protocol.CredentialsRequest{Step: ""}
	ignored, err := decodeBody(c.body, &req)
	if err != nil {
		h.refuseBody(r, "runner.credentials.refused", c.session.Runner)
		h.writeError(ctx, w, err)

		return
	}

	h.noteRunner(ctx, c.session.Runner, ignored)

	// Defense in depth: the session layer checks the proof, and the issuer
	// checks the job and its steps. This check stays so that no later error,
	// entry or log line holds a step name that was not checked.
	if !job.ValidStepName(req.Step) {
		err := fmt.Errorf("%w: the step name is 1 to %d lowercase letters, digits and '-'",
			runner.ErrInvalid, job.MaxStepName)
		h.recordCredentialsRefusal(ctx, r, &c.session, stepNotValid,
			&credentialsFailure{err: err, job: "", reason: reasonInvalidStep})
		h.writeError(ctx, w, err)

		return
	}

	// Fail closed: a server with no issuer, no job reader, no operations or
	// no authorizer has no credentials path.
	if h.tokens == nil || h.jobs == nil || h.starters == nil || h.operations == nil || h.authorizer == nil {
		h.writeError(ctx, w, fmt.Errorf("%w: this server issues no job tokens", runner.ErrNotFound))

		return
	}

	got, failure := h.issueToken(r, &c.session, req.Step)
	if failure != nil {
		if failure.reason == "" {
			failure.reason = reasonServerError
		}

		h.recordCredentialsRefusal(ctx, r, &c.session, req.Step, failure)

		h.writeError(ctx, w, failure.err)

		return
	}

	h.logger.InfoContext(ctx, "launcher got a job token", slog.String("session", c.session.ID),
		slog.String("step", req.Step))

	out := protocol.CredentialsResponse{
		Token: got.secret.Reveal(), ExpiresAt: got.expires.UTC(), Files: nil, Git: got.git,
		Variables: nil, Values: nil, Secrets: nil, Profiles: got.opened, Withheld: nil,
	}
	addProfiles(&out, &got.profiles)
	h.writeJSON(ctx, w, http.StatusOK, out)
}

// tokenJob returns the job of the phase sp, which must still take new credentials.
func (h *Handler) tokenJob(ctx context.Context, sp *sessionPhase) (job.Job, *credentialsFailure) {
	var none job.Job

	jobID := string(sp.claim.Job)

	j, err := h.jobs.Get(ctx, sp.claim.Job)
	if err != nil {
		return none, &credentialsFailure{err: fmt.Errorf("get job: %w", err), job: jobID, reason: ""}
	}

	// Defense in depth: check the job ID before any forge call. Do not rely
	// on the job store or the later checks in the job token store.
	if j.ID != sp.claim.Job {
		return none, &credentialsFailure{err: runner.ErrClaimLost, job: jobID, reason: reasonClaimLost}
	}

	// Defense in depth: the operation holds the cancel too, and the token store
	// refuses a canceling job in its transaction. This check stays so that a
	// canceling job never reaches the forge for a git credential. It does not
	// rely on the operation or on the token store.
	if j.State == job.StateCanceling {
		return none, &credentialsFailure{err: errCanceledCredentials, job: jobID, reason: reasonCanceled}
	}

	return j, nil
}

// issueToken checks the phase of the session and issues the token of the step.
func (h *Handler) issueToken(
	r *http.Request, sess *runner.Session, step string,
) (issuedToken, *credentialsFailure) {
	var none issuedToken

	ctx := r.Context()

	sp, err := h.phaseOf(r, sess)
	if errors.Is(err, runner.ErrClaimLost) {
		return none, &credentialsFailure{err: err, job: h.claimJob(ctx, sess), reason: reasonClaimLost}
	}

	if err != nil {
		return none, &credentialsFailure{err: err, job: "", reason: ""}
	}

	if sp.sweep {
		err = fmt.Errorf("%w: the claim of a sweep gets no job token", runner.ErrInvalid)

		return none, &credentialsFailure{err: err, job: "", reason: reasonSweep}
	}

	jobID := string(sp.claim.Job)

	if sp.op.CancelRequested {
		return none, &credentialsFailure{err: errCanceledCredentials, job: jobID, reason: reasonCanceled}
	}

	j, failure := h.tokenJob(ctx, &sp)
	if failure != nil {
		return none, failure
	}

	st, stepFailure := toolStepOf(&j, sp.claim.Phase, step)
	if stepFailure != nil {
		return none, stepFailure
	}

	// Defense in depth: the store checks the live unit row too. This check
	// stays so that a job with no stable unit ID never reaches the issuer.
	if j.Spec.Unit.UnitID() == "" {
		err = fmt.Errorf("%w: the job has no stable unit ID", runner.ErrInvalid)

		return none, &credentialsFailure{err: err, job: jobID, reason: reasonNoUnit}
	}

	starter, failure := h.starterOf(ctx, &j)
	if failure != nil {
		return none, failure
	}

	if grantFailure := h.checkStarterGrant(ctx, &j, &starter); grantFailure != nil {
		return none, grantFailure
	}

	return h.issueWithGit(r, &issueInput{sess: sess, phase: &sp, job: &j, starter: &starter, step: st})
}

// issueWithGit opens the profiles of the job, gets the git credential of the
// step, and then issues its job token. The token comes last: a refused open, or
// a forge that does not answer, fails the request with no job token issued. The
// issue checks the claim and the job again, so a claim that ended during the open
// fails the request too, and no value leaves the server.
func (h *Handler) issueWithGit(r *http.Request, in *issueInput) (issuedToken, *credentialsFailure) {
	var none issuedToken

	profiles, failure := h.openProfiles(r, in)
	if failure != nil {
		return none, failure
	}

	git, failure := h.gitCredential(r, in)
	if failure != nil {
		return none, failure
	}

	got, failure := h.issue(r, in)
	if failure != nil {
		return none, failure
	}

	got.git, got.profiles, got.opened = git, profiles, assignmentProfiles(in.job.Spec.Profiles)

	return got, nil
}

// starterOf reads the principal record of the starter of the job. The job
// names its starter by the stable ID of the principal record. A job with no
// ID, or an ID that no live principal has, is a job whose starter is gone: a
// new principal with the same subject is another principal and gets no token
// for this job.
func (h *Handler) starterOf(ctx context.Context, j *job.Job) (principal.Principal, *credentialsFailure) {
	var none principal.Principal

	jobID := string(j.ID)

	if j.StartedByID == "" {
		err := fmt.Errorf("%w: the job records no starter ID", runner.ErrNotFound)

		return none, &credentialsFailure{err: err, job: jobID, reason: reasonStarterGone}
	}

	starter, err := h.starters.GetPrincipal(ctx, j.StartedByID)
	if errors.Is(err, principal.ErrNotFound) {
		err = fmt.Errorf("%w: the starter of the job has no record", runner.ErrNotFound)

		return none, &credentialsFailure{err: err, job: jobID, reason: reasonStarterGone}
	}

	if err != nil {
		return none, &credentialsFailure{err: fmt.Errorf("get starter: %w", err), job: jobID, reason: ""}
	}

	// Defense in depth: the store read the principal by the ID of the job. This
	// check stays so that a store that returns another record cannot give a
	// token to a principal that did not start the job. It does not rely on the
	// store or on the token store.
	if starter.ID != j.StartedByID {
		err = fmt.Errorf("%w: the starter record is not the starter of the job", runner.ErrNotFound)

		return none, &credentialsFailure{err: err, job: jobID, reason: reasonStarterGone}
	}

	return starter, nil
}

// checkStarterGrant refuses the token of a starter that is disabled or that no
// longer holds the action that starts the job on its unit. The token acts as
// the starter, so a starter without the grant gets no token.
//
// Defense in depth: the token store refuses a disabled starter in its own
// transaction, and the authorizer checks the grants of the starter at each use
// of the token. This check stays so that a store that does not read the
// disabled flag, or a token that is never used, cannot give a token to a
// starter without the grant.
func (h *Handler) checkStarterGrant(
	ctx context.Context, j *job.Job, starter *principal.Principal,
) *credentialsFailure {
	jobID := string(j.ID)

	if !starter.DisabledAt.IsZero() {
		err := fmt.Errorf("%w: the starter of the job is disabled", errGrantLost)

		return &credentialsFailure{err: err, job: jobID, reason: reasonGrantLost}
	}

	reqs, err := job.StartRequirements(j.Spec, nil)
	if err != nil {
		// Fail closed: a job whose start action is unknown gets no token.
		err = fmt.Errorf("%w: the start action of the job is unknown: %w", errGrantLost, err)

		return &credentialsFailure{err: err, job: jobID, reason: reasonGrantLost}
	}

	p := identity.Principal{
		Subject: starter.Subject, DisplayName: starter.DisplayName, Admin: false, TokenID: "",
		TokenExpiresAt: time.Time{}, TemporaryAdministrator: false, TemporaryExpiresAt: time.Time{},
		Kind: identity.Kind(starter.Kind), Credential: "", JobID: "",
	}

	for i := range reqs {
		err = h.authorizer.Authorize(ctx, p, reqs[i].Action, reqs[i].Object)
		if errors.Is(err, identity.ErrDenied) {
			err = fmt.Errorf("%w: the starter may not %s on the unit of the job", errGrantLost, reqs[i].Action)

			return &credentialsFailure{err: err, job: jobID, reason: reasonGrantLost}
		}

		if err != nil {
			// Fail closed: an authorizer that does not answer gives no token.
			// It is not a refusal: the entry says failure, and the answer is 5xx.
			err = fmt.Errorf("check the grant of the starter: %w", err)

			return &credentialsFailure{err: err, job: jobID, reason: ""}
		}
	}

	return nil
}

// issue builds the request of the token and calls the service.
func (h *Handler) issue(r *http.Request, in *issueInput) (issuedToken, *credentialsFailure) {
	var none issuedToken

	now := h.now()
	jobID := string(in.job.ID)

	timeout := in.step.Timeout
	if timeout == 0 {
		timeout = job.DefaultStepTimeout
	}

	// The record keeps the step deadline of this request as its hard expiry.
	// A renewal of the lease does not move it. A new credentials request for
	// the same step computes a new deadline from its own time. The response
	// names the expiry at issue: the earlier of the current lease end and the
	// step deadline. Authentication checks the current lease and the claim
	// token of this claim on every use.
	stepDeadline := jobtoken.StepDeadline(now, timeout, runner.GraceFor(in.step))
	expires := jobtoken.Expiry(in.phase.claim.Claim.ExpiresAt, stepDeadline)
	if !expires.After(now) {
		err := fmt.Errorf("%w: the claim ended", runner.ErrClaimLost)

		return none, &credentialsFailure{err: err, job: jobID, reason: reasonExpired}
	}

	rule := runner.AuditRules()[runner.EventCredentialsIssued]
	e := h.entry(r, in.phase.claim.Fence.Namespace, in.sess.ID, rule, now)
	e.Object = in.job.Spec.Unit.String()
	e.JobID = jobID
	e.Changes = []audit.Change{
		{Key: changeEvent, Old: nil, New: string(runner.EventCredentialsIssued), Layer: "", TakesEffect: ""},
		{Key: changeStep, Old: nil, New: in.step.Name, Layer: "", TakesEffect: ""},
		{Key: "expiresAt", Old: nil, New: expires.UTC().Format(time.RFC3339), Layer: "", TakesEffect: ""},
		{Key: "stepDeadline", Old: nil, New: stepDeadline.UTC().Format(time.RFC3339), Layer: "", TakesEffect: ""},
	}

	secret, err := h.tokens.Issue(r.Context(), &jobtoken.IssueRequest{
		StarterID: in.starter.ID, StarterSubject: in.starter.Subject, Job: *in.job, Claim: in.phase.claim.Claim,
		ExpiresAt: stepDeadline, Fence: in.phase.claim.Fence, Entry: e,
	})
	if err == nil {
		return issuedToken{secret: secret, expires: expires, git: nil, profiles: none.profiles, opened: nil}, nil
	}

	switch {
	case errors.Is(err, jobtoken.ErrNotLive), errors.Is(err, jobtoken.ErrNotFound):
		// The store found the claim, the job or the starter not live.
		err = fmt.Errorf("%w: the job token is not live: %w", runner.ErrClaimLost, err)

		return none, &credentialsFailure{err: err, job: jobID, reason: reasonNotLive}
	case errors.Is(err, jobtoken.ErrInvalid):
		err = fmt.Errorf("%w: %w", runner.ErrInvalid, err)

		return none, &credentialsFailure{err: err, job: jobID, reason: reasonRefused}
	default:
		// A store failure is not a refusal: the entry says failure, and the
		// answer is 5xx.
		return none, &credentialsFailure{err: err, job: jobID, reason: ""}
	}
}

// stepOfPhase returns the step of the phase with the name name.
func stepOfPhase(j *job.Job, phase int, name string) (*job.Step, bool) {
	kind := j.Phases[phase].Kind

	for i := range j.Spec.Steps {
		s := &j.Spec.Steps[i]
		if s.Name == name && s.Phase == kind {
			return s, true
		}
	}

	return nil, false
}

// claimJob returns the job of the claim of the session for the denial entry
// of a claim that ended, or "" when the records do not say. It is a best
// effort read: the refusal stands in each case.
func (h *Handler) claimJob(ctx context.Context, sess *runner.Session) string {
	op, err := h.operations.Get(ctx, durable.ID(sess.Operation))
	if err != nil {
		return ""
	}

	rec, err := h.handoffs.LookupClaim(ctx, op.Claim)
	if err != nil {
		return ""
	}

	return rec.Job
}

// sessionLogHash is the number of hex digits of the SHA-256 of a session ID
// that a log record holds in place of the ID.
const sessionLogHash = 16

// logCredentialsSessionRefusal writes one log record for a credentials request
// that the session layer refused before the proof check, because the claim of
// the session is lost or its runner is retired. No proof authenticated the
// request, so it writes no audit entry. The record holds the reason and a
// short hash of the session ID, never the ID, the proof or a token. It is at
// Debug, because a caller with no key can cause it. Other errors write no record here.
func (h *Handler) logCredentialsSessionRefusal(ctx context.Context, sessionID string, err error) {
	var reason string

	switch {
	case errors.Is(err, runner.ErrClaimLost):
		reason = reasonClaimLost
	case errors.Is(err, runner.ErrRetired):
		reason = reasonRetired
	default:
		return
	}

	h.logger.DebugContext(ctx, "credentials request refused by the session layer",
		slog.String("session", sha256Hex(sessionID)[:sessionLogHash]), slog.String("reason", reason))
}

// recordCredentialsRefusal writes the entry of a refused or failed credentials
// request, in the namespace of the runner of the session. It returns nothing:
// the refusal stays when the append fails (fail closed), and the failure is
// logged and counted. The entry holds the session, the job, the step and the
// reason code, never a token or the text of an error.
func (h *Handler) recordCredentialsRefusal(
	ctx context.Context, r *http.Request, sess *runner.Session, step string, failure *credentialsFailure,
) {
	event, outcome := eventCredentialsRefused, audit.OutcomeDenied
	if failure.reason == reasonServerError {
		event, outcome = eventCredentialsFailed, audit.OutcomeFailure
	}

	h.appendCredentialsEntry(ctx, r, sess, &credentialsEntry{
		event: event, outcome: outcome, step: step, job: failure.job, reason: failure.reason,
	})
}

// credentialsEntry is what the entry of a refusal or a failure of the
// credentials path names.
type credentialsEntry struct {
	event   string
	outcome audit.Outcome
	step    string
	job     string
	reason  string
}

// appendCredentialsEntry appends the entry in, in the namespace of the runner
// of the session. A failed append is logged and counted, and the caller keeps
// its refusal.
func (h *Handler) appendCredentialsEntry(
	ctx context.Context, r *http.Request, sess *runner.Session, in *credentialsEntry,
) {
	if h.audit == nil {
		return
	}

	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), handoffAuditTimeout)
	defer cancel()

	rn, err := h.members.Runner(ctx, sess.Runner)
	if err != nil {
		h.handoffAppendFailed(ctx, fmt.Errorf("select runner: %w", err))

		return
	}

	fence, err := h.fenceOf(r, rn.Namespace)
	if err != nil {
		h.handoffAppendFailed(ctx, err)

		return
	}

	rule := runner.AuditRule{Action: runner.AuditRules()[runner.EventCredentialsIssued].Action, Kind: audit.KindChange}
	e := h.entry(r, rn.Namespace, sess.ID, rule, h.now())
	e.Outcome = in.outcome
	e.Reason = in.reason
	e.JobID = in.job
	e.Changes = []audit.Change{
		{Key: changeEvent, Old: nil, New: in.event, Layer: "", TakesEffect: ""},
		{Key: changeStep, Old: nil, New: in.step, Layer: "", TakesEffect: ""},
		{Key: changeReason, Old: nil, New: in.reason, Layer: "", TakesEffect: ""},
	}

	if _, err = h.audit.Append(ctx, fence, e); err != nil {
		h.handoffAppendFailed(ctx, fmt.Errorf("append entry: %w", err))
	}
}
