package runnerapi

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"path"
	"slices"
	"time"

	"opendustpan.org/opendustpan/internal/api/faultlog"
	"opendustpan.org/opendustpan/internal/api/refusal"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/runner"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// The reasons of the audit entry of a late report: a restore ended the job, or
// the restored data does not hold it.
const (
	lateRestored = "restored"
	lateJobGone  = "job-gone"
)

// lateReportOnce is how long a second send of the same late report writes no
// second entry. It is far above the time that a launcher tries again.
const lateReportOnce = 30 * 24 * time.Hour

// lateSession is the session of a late report: its ID and its claim. It is no
// runner.Session, so no code can work under it.
type lateSession struct {
	id    string
	claim durable.Claim
	// job is the job of the claim, or empty when the claim can tell it.
	job string
}

func lateSessionOf(s *runner.Session) lateSession {
	return lateSession{id: s.ID, claim: claimOf(s), job: ""}
}

// lateReport is what a runner reports about a job that a restore ended or
// removed. It holds no text of the runner except the name of a step.
type lateReport struct {
	action identity.Action
	// step is the name of the step, or empty for a finish.
	step string
	// result is the exit code or the outcome, as text of the server.
	result string
}

func finishReport(succeeded bool) lateReport {
	return lateReport{action: actionFinishRefused, step: "", result: fmt.Sprintf("succeeded %t", succeeded)}
}

func stepEndReport(step string, exitCode int) lateReport {
	return lateReport{action: actionStepEndRefused, step: step, result: fmt.Sprintf("exit code %d", exitCode)}
}

// lateResult reports whether err refuses a result because a restore ended the
// job, or because the job does not exist.
func lateResult(err error) bool {
	return errors.Is(err, job.ErrRestored) || errors.Is(err, errJobGone)
}

// lateReason returns the code of the refusal err, which lateResult reports.
func lateReason(err error) string {
	if errors.Is(err, errJobGone) {
		return lateJobGone
	}

	return lateRestored
}

// lostPhase returns the refusal of the session id, whose claim is not the
// running claim of its operation. It wraps runner.ErrClaimLost, and it names the
// restore when a restore ended or removed the job of the claim. When the store does
// not answer, it returns that error, so that the runner sends the request again.
func (h *Handler) lostPhase(ctx context.Context, id string) error {
	ended, err := h.handoffs.EndedSession(ctx, id)
	if errors.Is(err, namespace.ErrUnavailable) {
		return fmt.Errorf("select ended session: %w", err)
	}

	if err != nil {
		return runner.ErrClaimLost
	}

	err = h.afterRestore(ctx, ended.Job)
	if errors.Is(err, runner.ErrClaimLost) || errors.Is(err, namespace.ErrUnavailable) {
		return err
	}

	return runner.ErrClaimLost
}

// afterRestore returns an error that wraps runner.ErrClaimLost when a restore
// ended or removed the job id: with job.ErrRestored for a job that it ended,
// and with errJobGone for a job that does not exist. It returns nil for each
// other job and for the claim of a sweep, which has no job.
func (h *Handler) afterRestore(ctx context.Context, id string) error {
	if h.jobs == nil || id == "" {
		return nil
	}

	j, err := h.jobs.Get(ctx, job.ID(id))
	if errors.Is(err, job.ErrNotFound) {
		return fmt.Errorf("%w: %w: job %s", errJobGone, runner.ErrClaimLost, id)
	}

	if err != nil {
		return fmt.Errorf("get job: %w", err)
	}

	if j.EndedByRestore() {
		return fmt.Errorf("%w: %w: job %s", job.ErrRestored, runner.ErrClaimLost, id)
	}

	return nil
}

// claimOf returns the claim that sess was opened for, with no expiry.
func claimOf(sess *runner.Session) durable.Claim {
	return durable.Claim{
		Operation: durable.ID(sess.Operation), Owner: sess.Runner, Token: sess.Token, ExpiresAt: time.Time{},
	}
}

// lateProof is the signed request of a late report.
type lateProof struct {
	body, sum []byte
	proof     runner.Proof
}

// lateReport returns the refusal of a step end or a finish of a session whose
// claim ended and whose job a restore ended or removed, and nil for each other
// request. cause is the refusal of the session lookup. A restore can take
// longer than the lease of a claim, so the claim can be lost when the runner
// reports.
//
// The audit entry keeps the reported result, so lateReport checks the proof
// first: only the holder of the session key writes that entry. The answer is
// the refusal of a lost claim, and the request changes nothing. The rate of the
// session applies, as for a session with a live claim.
//
// When the store does not answer, lateReport returns that error: the runner sends the
// report again, and the audit log can still keep the result.
func (h *Handler) lateReport(r *http.Request, rt Route, in lateProof, cause error) error {
	if !errors.Is(cause, runner.ErrClaimLost) {
		return nil
	}

	if rt.Path != protocol.PathSessionStepEnd && rt.Path != protocol.PathSessionFinish {
		return nil
	}

	ended, ok, err := h.provenSession(r, in)
	if err != nil {
		return err
	}

	if !ok {
		return nil
	}

	markVerified(r.Context())

	if !h.sessionRate.allow(ended.ID, h.now()) {
		return h.refuseRate(r, ended.Claim.Owner, actionSessionRefused)
	}

	lost := h.afterRestore(r.Context(), ended.Job)
	if errors.Is(lost, namespace.ErrUnavailable) {
		return lost
	}

	if !lateResult(lost) {
		return nil
	}

	rep, ok := readLateReport(r, rt, in.body)
	if !ok {
		return nil
	}

	h.recordLate(r, lateSession{id: ended.ID, claim: ended.Claim, job: ended.Job}, rep, lost)

	return lost
}

// provenSession returns the ended launcher session whose key signed the request
// in, and false for each other request. It returns an error only when the store does
// not answer.
func (h *Handler) provenSession(r *http.Request, in lateProof) (runner.EndedSession, bool, error) {
	ended, err := h.handoffs.EndedSession(r.Context(), in.proof.Subject)
	if err == nil && ended.Kind == runner.SessionKindLauncher {
		signed := runner.Signed{Method: r.Method, PathQuery: r.URL.RequestURI(), BodySHA256: in.sum}

		return ended, runner.CheckProof(ended.Key, in.proof, signed, h.now()) == nil, nil
	}

	if errors.Is(err, namespace.ErrUnavailable) {
		return ended, false, fmt.Errorf("select ended session: %w", err)
	}

	return ended, false, nil
}

// readLateReport reads the report from the body of a step end or a finish, with
// the checks of its handler. It returns false for a body that they refuse.
func readLateReport(r *http.Request, rt Route, body []byte) (lateReport, bool) {
	var none lateReport

	if rt.Path == protocol.PathSessionFinish {
		var req protocol.Finish
		if _, err := decodeBody(body, &req); err != nil || checkFinishMessage(req.Message) != nil {
			return none, false
		}

		return finishReport(req.Succeeded), true
	}

	// A body with no exit code is no report: the entry would name the exit code 0,
	// which is a success.
	var req protocol.StepEnd
	if _, err := decodeStepEnd(body, &req); err != nil || checkStepEnd(&req) != nil {
		return none, false
	}

	step, err := stepOf(r)
	if err != nil {
		return none, false
	}

	return stepEndReport(step, req.ExitCode), true
}

// refuseLateEnd answers a step end that err refuses because a restore ended or
// removed the job, and records the exit code. It reports whether it answered.
func (h *Handler) refuseLateEnd(w http.ResponseWriter, r *http.Request, c *call, exitCode int, err error) bool {
	step, stepErr := stepOf(r)
	if stepErr != nil || !lateResult(err) {
		return false
	}

	h.recordLate(r, lateSessionOf(&c.session), stepEndReport(step, exitCode), err)
	h.writeError(r.Context(), w, err)

	return true
}

// recordLate writes the audit entry of the late report rep, which lost
// refuses. It writes nothing when lost is another refusal, and nothing for a
// second send of the same report. A person reads the entry to find how far an
// apply came: it keeps the result, the claim, the job and the step.
func (h *Handler) recordLate(r *http.Request, s lateSession, rep lateReport, lost error) {
	if !lateResult(lost) {
		return
	}

	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), endRefusalReadTimeout)
	defer cancel()

	ns, jobID := h.unphasedEndRefusalFacts(ctx, s)
	known := h.reportsOnJob(ctx, rep, jobID)

	// Only a report that the job can have gets a mark. So a runner cannot add a
	// row for each step name that it makes up.
	if known && !h.firstLate(ctx, s.id, rep) {
		return
	}

	// The restore ended each lease and each job token of the job, so the server
	// stored no state of the job after the restore.
	reason := fmt.Sprintf("late report refused: reason %s; claim %s token %d; job %s; ",
		lateReason(lost), s.claim.Operation, s.claim.Token, jobID)
	if rep.step != "" {
		reason += "step " + rep.step + "; "
	}

	reason += rep.result + "; after the restore the server stored no state of this job"

	if known && h.appendLate(ctx, r, lateEntry{ns: ns, runner: s.claim.Owner, job: jobID, reason: reason, rep: rep}) {
		return
	}

	p := identity.Principal{
		Subject: s.claim.Owner, DisplayName: "", Admin: false, TokenID: "", TokenExpiresAt: time.Time{},
		TemporaryAdministrator: false, TemporaryExpiresAt: time.Time{}, Kind: "", Credential: "", JobID: jobID,
	}

	h.refusals.Record(ctx, r, p, refusal.Denial{
		Action: rep.action, Object: identity.NamespaceObject(ns), Reason: reason, ReasonWithin: nil, Window: 0,
	})
}

// firstLate marks the report rep of the session id, and reports whether it is
// the first send. When the mark fails, a second send writes a second entry.
// This is better than no entry.
func (h *Handler) firstLate(ctx context.Context, id string, rep lateReport) bool {
	now := h.now()

	// The nonces of the proofs are in the same table. A proof signs its nonce,
	// so only the session itself could use this text for one.
	err := h.handoffs.UseNonce(ctx, id, "late:"+path.Join(string(rep.action), rep.step), now.Add(lateReportOnce), now)
	if errors.Is(err, runner.ErrReplay) {
		return false
	}

	if err != nil {
		h.logger.WarnContext(ctx, "mark a late report failed", slog.String("error", err.Error()))
	}

	return true
}

// reportsOnJob reports whether the job id can have the report rep: a finish, or
// the end of a step that the job has. Nobody knows the steps of a job that does
// not exist.
func (h *Handler) reportsOnJob(ctx context.Context, rep lateReport, id string) bool {
	if rep.step == "" {
		return true
	}

	j, err := h.jobs.Get(ctx, job.ID(id))

	return err == nil && slices.ContainsFunc(j.Spec.Steps, func(s job.Step) bool { return s.Name == rep.step })
}

// lateEntry holds the parts of the audit entry of a late report.
type lateEntry struct {
	ns     namespace.Name
	runner string
	job    string
	reason string
	rep    lateReport
}

// appendLate appends the entry e with no limit on the rate, so that the ends of
// two steps in one minute both keep their exit code. It reports whether it
// did. The caller appends only a report that reportsOnJob allows, so the number of
// the entries is bounded: one for each finish and one for each step of the job.
// Each other report uses the limiter of the denials.
func (h *Handler) appendLate(ctx context.Context, r *http.Request, e lateEntry) bool {
	fence, err := h.fenceOf(r, e.ns)
	if err != nil {
		return false
	}

	entry := h.entry(r, e.ns, e.runner, runner.AuditRule{Action: e.rep.action, Kind: audit.KindChange}, h.now())
	entry.Outcome, entry.JobID, entry.Reason = audit.OutcomeDenied, e.job, e.reason

	if _, err = h.audit.Append(ctx, fence, entry); err != nil {
		faultlog.LogFault(ctx, h.logger, "audit append failed for a late report", faultlog.Cause(err),
			"runnerapi.late-report")

		return false
	}

	return true
}
