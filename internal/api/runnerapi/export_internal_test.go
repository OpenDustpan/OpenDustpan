package runnerapi

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/runner"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// WriteError answers err as a protocol route does, with logger.
func WriteError(ctx context.Context, w http.ResponseWriter, logger *slog.Logger, err error) {
	var h Handler

	h.logger = logger
	h.writeError(ctx, w, err)
}

// CheckRegisterBody calls the decode and the bounds of a register body, with no
// registry behind it, and returns its error.
func CheckRegisterBody(raw []byte) error {
	var req claimRegisterRequest

	_, err := decodeRegisterBody(raw, &req)

	return err
}

// JobPhaseOf calls the check that every step route makes first, on the
// handler h and the session sess. It returns the error of the check.
func JobPhaseOf(ctx context.Context, h *Handler, sess runner.Session) error {
	var c call

	c.session = sess

	_, err := h.jobPhaseOf(httptest.NewRequestWithContext(ctx, http.MethodPost, "/", http.NoBody), &c)

	return err
}

// CheckSessionEmptySubject calls the session check of h for a step-end report
// whose proof header has a well-formed form and no sub= field, so that the
// parse of the header passes and the subject is empty. It returns the error of
// the check.
func CheckSessionEmptySubject(ctx context.Context, h *Handler) error {
	r := httptest.NewRequestWithContext(ctx, http.MethodPost, "/", strings.NewReader("{}"))
	r.Header.Set(protocol.HeaderRelease, "0.4.0")
	r.Header.Set(protocol.HeaderProof, "v1 x=a t=1 n=b sig=AA")

	var c call

	rt := Route{Method: http.MethodPost, Path: protocol.PathSessionStepEnd, Scope: Scope(0), Actions: nil, Serve: nil}

	return h.checkSession(r, rt, &c)
}

// SignedHashOfStepEnd calls the hash step of the proof check of h for a
// step-end report with a valid release header and the body body. It returns
// the error of the step.
func SignedHashOfStepEnd(ctx context.Context, h *Handler, body io.Reader) error {
	r := httptest.NewRequestWithContext(ctx, http.MethodPost, "/", body)
	r.Header.Set(protocol.HeaderRelease, "0.4.0")

	var c call

	rt := Route{Method: http.MethodPost, Path: protocol.PathSessionStepEnd, Scope: Scope(0), Actions: nil, Serve: nil}

	_, err := h.signedHash(r, rt, &c)

	return err
}

// SweepPoll names the runner and the pool of a poll for a sweep.
type SweepPoll struct {
	Runner    string
	Pool      string
	Namespace namespace.Name
}

// ClaimSweepWith calls the sweep claim of the poll on h with sweeps in place of
// the sweep claimer of h, for the runner and the pool of p. It returns the
// error of the claim.
func ClaimSweepWith(ctx context.Context, h *Handler, sweeps runner.SweepClaimer, p SweepPoll) error {
	var (
		rn   runner.Runner
		pool runner.Pool
	)

	rn.ID, pool.ID, pool.Namespace = p.Runner, p.Pool, p.Namespace
	h.sweeps = sweeps

	_, _, err := h.claimSweep(httptest.NewRequestWithContext(ctx, http.MethodPost, "/", http.NoBody), &rn, &pool,
		[]durable.Kind{runner.SweepKind(p.Pool)}, nil)

	return err
}

// LogPut is a log chunk request: the path values Step and Seq, the hash that
// the proof signed and the reader of the body.
type LogPut struct {
	Step, Seq string
	Signed    []byte
	Body      io.Reader
}

// PutLog calls the handler of a log chunk on h, for the session sess, with the
// request p. It skips the proof check, so that a test reaches each check of
// the handler alone. It returns the status and the body of the answer.
func PutLog(ctx context.Context, h *Handler, sess runner.Session, p LogPut) (int, []byte) {
	var c call

	c.session, c.contentSHA256 = sess, p.Signed

	r := httptest.NewRequestWithContext(ctx, http.MethodPut, "/", p.Body)
	r.SetPathValue("step", p.Step)
	r.SetPathValue("seq", p.Seq)

	w := httptest.NewRecorder()
	h.putLog(w, r, &c)

	return w.Code, w.Body.Bytes()
}

// SweepReportCall is a sweep report upload: the hash that the proof signed,
// the reader of the body and its declared size, or -1 for an unknown size.
type SweepReportCall struct {
	Signed []byte
	Body   io.Reader
	// Length is the declared size of the body, or -1 for an unknown size.
	Length int64
}

// SweepReportPut calls the handler of a sweep report on h, for the session
// sess, with the upload p. It skips the proof check, so that a test reaches
// each check of the handler alone. It returns the status and the body of the
// answer.
func SweepReportPut(ctx context.Context, h *Handler, sess runner.Session, p SweepReportCall) (int, []byte) {
	var c call

	c.session, c.contentSHA256 = sess, p.Signed

	r := httptest.NewRequestWithContext(ctx, http.MethodPut, "/", p.Body)
	r.ContentLength = p.Length

	w := httptest.NewRecorder()
	h.sweepReport(w, r, &c)

	return w.Code, w.Body.Bytes()
}

// HandoffCheckOf calls the check of NewHandler that the session store s has
// the handoff token check, without validate, and returns its error.
func HandoffCheckOf(s runner.SessionStore) error {
	var h Handler

	return h.setHandoffCheck(s)
}

// Denials calls the check of cfg that builds the refusal recorder, without the
// check of validate first. It returns the error of the check.
func Denials(cfg Config) error {
	_, _, err := cfg.denials()

	return err
}

// RecorderLogRefusal maps err, the error of the recorder for chunk seq of step,
// with logRefusalOf, as putLog does. It returns the audit reason (empty when
// err is no refusal) and the error that the answer uses (nil when the refusal
// has its own answer).
func RecorderLogRefusal(err error, step string, seq int) (string, error) {
	refused, ok := logRefusalOf(err, step, seq)
	if !ok {
		return "", nil
	}

	return refused.reason, refused.cause
}

// JobPhaseWithoutReader is JobPhaseOf with the job reader of h cleared for the
// call and put back after it.
func JobPhaseWithoutReader(ctx context.Context, h *Handler, sess runner.Session) error {
	reader := h.jobs
	h.jobs = nil

	defer func() { h.jobs = reader }()

	return JobPhaseOf(ctx, h, sess)
}

// OutputStepsOf returns the steps of one phase kind of a job in the wire
// form of the assignment, so that a test checks the outputs that a later
// phase needs.
func OutputStepsOf(steps []job.Step, kind job.PhaseKind, phases []job.Phase, current int) []protocol.Step {
	return stepsOf(steps, kind, phases, current)
}

// CountedSteps returns the names of the steps that countAfterDestroy marks.
func CountedSteps(steps []protocol.Step, op job.Operation, kind job.PhaseKind) []string {
	var names []string

	marked := countAfterDestroy(steps, op, kind)
	for i := range marked {
		if marked[i].CountResources {
			names = append(names, marked[i].Name)
		}
	}

	return names
}

// RunHelperDenialsCheck calls the check of the helper denials of a step end and
// returns its error.
func RunHelperDenialsCheck(ds []protocol.HelperDenial) error {
	return checkHelperDenials(ds)
}

// RunGitRefusalsCheck calls the check of the refused git requests of a step end
// and returns its error.
func RunGitRefusalsCheck(refusals []protocol.GitRefusal) error {
	return checkGitRefusals(refusals)
}

// GitRefusalChangesOf returns the changes of the entry of a refused git request
// with the repository and the connection, with no check before it.
func GitRefusalChangesOf(repository, connection string) []audit.Change {
	return gitRefusalChanges(
		&gitRefusalReport{step: "init", refusals: nil, suppressed: 0},
		&protocol.GitRefusal{Reason: protocol.GitRefusedRepository, Repository: repository, Count: 1}, connection,
	)
}

// GitCredentialOfSweep calls the git credential of a step on h for the phase
// of a sweep whose pool has the git credential mode forge, with the job j as
// the job of the phase. It reports whether h gave a credential, and returns
// the error of a failure. A sweep never reaches this call through a route, so
// the test of the sweep check calls it here.
func GitCredentialOfSweep(ctx context.Context, h *Handler, j *job.Job) (bool, error) {
	var (
		sess runner.Session
		sp   sessionPhase
	)

	sess.ID = "ses-sweep"
	sp.sweep = true
	sp.pool.GitCredentials.Mode = runner.GitCredentialsForge
	sp.claim.Fence.Namespace = "acme"

	in := &issueInput{sess: &sess, phase: &sp, job: j, starter: nil, step: &j.Spec.Steps[0]}

	cred, failure := h.gitCredential(httptest.NewRequestWithContext(ctx, http.MethodPost, "/", http.NoBody), in)
	if failure != nil {
		return false, failure.err
	}

	return cred != nil, nil
}

// DropAudit removes the audit store of h, as a handler that was built with no
// check of its dependencies. A test calls it before a request, to prove the
// checks that do not rely on NewHandler.
func DropAudit(h *Handler) {
	h.audit = nil
}

// RecordClaimRelease writes the claim-released entry of h for the runner rn,
// the operation op and the reason, with no check of the request before it.
func RecordClaimRelease(ctx context.Context, h *Handler, rn *runner.Runner, op, reason string) error {
	var c durable.Claim

	c.Operation = durable.ID(op)

	return h.recordClaimRelease(httptest.NewRequestWithContext(ctx, http.MethodPost, "/", http.NoBody), rn, c, reason)
}
