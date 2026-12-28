package runnerapi

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"opendustpan.org/opendustpan/internal/api/refusal"
	"opendustpan.org/opendustpan/internal/proxysessionsvc"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/jobproxy/proxyrecord"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/runner"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// actionProxyRecordsRefused is the action of the audit entry of a refused batch
// of proxy records.
const actionProxyRecordsRefused identity.Action = "runner.proxy-records.refused"

// The reasons of the audit entry of a refused batch of proxy records.
const (
	recordsRefusedNumber  = "batch-number"
	recordsRefusedSize    = "body-too-large"
	recordsRefusedDecode  = "body-decode"
	recordsRefusedContent = "record-invalid"
	recordsRefusedCap     = "log-cap"
	recordsRefusedOrder   = "out-of-order"
	recordsRefusedHash    = "hash-mismatch"
	recordsRefusedLog     = "log-refused"
	recordsRefusedLate    = "late"
	recordsRefusedMark    = "end-mark"
)

// digestPrefix is the prefix of the digest of the proxy rules in an answer.
const digestPrefix = "sha256:"

// recordsRefusalError is the refusal of a batch of proxy records: the reason
// of the audit entry and the answer. The message never holds a value of the
// batch.
type recordsRefusalError struct {
	reason  string
	status  int
	code    string
	message string
}

// Error implements error with the message of the answer.
func (e *recordsRefusalError) Error() string { return e.message }

// invalidRecords returns the refusal with the answer 400 invalid.
func invalidRecords(reason, message string) *recordsRefusalError {
	return &recordsRefusalError{
		reason: reason, status: http.StatusBadRequest, code: protocol.ErrorInvalid, message: message,
	}
}

// openLogForRules opens the proxy log of a claim with a proxy rule. A claim with no proxy
// rule starts no job proxy, so nothing would end its log.
func (h *Handler) openLogForRules(
	ctx context.Context, sp *sessionPhase, session string, assignment *proxysessionsvc.Assignment,
) error {
	if len(assignment.Rules) == 0 {
		return nil
	}

	return h.openProxyLog(ctx, sp, session, assignment.RulesDigest)
}

// openProxyLog opens the proxy log of the proxy session in the phase of sp.
func (h *Handler) openProxyLog(ctx context.Context, sp *sessionPhase, session, digest string) error {
	raw, ok := strings.CutPrefix(digest, digestPrefix)
	if !ok {
		return fmt.Errorf("%w: the digest of the proxy rules has no %s prefix", job.ErrInvalid, digestPrefix)
	}

	err := h.recorder.OpenProxyLog(ctx, sp.claim, job.ProxyLogOpen{Session: session, RulesDigest: raw})
	if err != nil {
		return fmt.Errorf("open the proxy log: %w", err)
	}

	return nil
}

// proxyRecords stores one batch of the records of the job proxy. The claim and
// the session come from the proof of the request, never from the body.
func (h *Handler) proxyRecords(w http.ResponseWriter, r *http.Request, c *call) {
	ctx := r.Context()

	// Fail closed: a server with no recorder stores no records.
	if h.recorder == nil {
		h.writeError(ctx, w, fmt.Errorf("%w: this server serves no job proxy", runner.ErrNotFound))

		return
	}

	// Defense in depth: the session check of the route refuses a session of the
	// other kind, and the recorder knows the session of the proxy log. This
	// check stays so that a new route cannot let a launcher session write
	// records. It relies on neither.
	if c.session.Kind != runner.SessionKindProxy {
		h.writeError(ctx, w, errWrongSessionKind)

		return
	}

	sp, late, err := h.recordsPhase(r, c)
	if err != nil {
		h.recordRestoredRecords(r, c, err)
		h.writeError(ctx, w, err)

		return
	}

	in, refused := readProxyRecords(r.PathValue("seq"), c.body)
	if refused != nil {
		h.refuseProxyRecords(w, r, c, &sp, refused)

		return
	}

	h.noteRunner(ctx, c.session.Runner, in.ignored)

	if in.mark != nil {
		err = h.recorder.MarkProxyLog(ctx, sp.claim, c.session.ID, *in.mark)
	} else {
		err = h.recorder.AppendProxyRecords(ctx, sp.claim, job.ProxyAppend{
			Session: c.session.ID, Seq: in.seq, Batch: in.batch,
			MaxChunks: protocol.MaxProxyRecordBatches, MaxBytes: protocol.MaxProxyRecordBytes,
		})
	}

	if err != nil {
		refusalOf := recordsRefusalOf
		if late {
			refusalOf = lateRefusalOf
		}

		if refused = refusalOf(err, in.seq); refused != nil {
			h.refuseProxyRecords(w, r, c, &sp, refused)

			return
		}

		h.writeError(ctx, w, err)

		return
	}

	w.WriteHeader(http.StatusNoContent)
}

// recordsPhase returns the phase that the records of c belong to, and whether the phase
// ended before. The phase can also end between the check of the session and this call.
func (h *Handler) recordsPhase(r *http.Request, c *call) (sessionPhase, bool, error) {
	late := c.late

	if late == nil {
		sp, err := h.phaseOf(r, &c.session)
		// The refusal of a job that a restore ended is a lost claim too. It names
		// the restore, so it stays.
		if err == nil || !errors.Is(err, runner.ErrClaimLost) || lateResult(err) {
			return sp, false, err
		}

		found, lateErr := h.handoffs.LateProxySession(r.Context(), c.session.ID)
		if lateErr != nil {
			return sessionPhase{}, false, fmt.Errorf("select late session: %w", lateErr)
		}

		late = &found
	}

	sp, err := h.latePhaseOf(r, late)

	return sp, true, err
}

// latePhaseOf is phaseOf for a proxy session whose claim ended its operation. It
// checks no claim: the store checks who writes and how long after the end, in the
// transaction of the write.
func (h *Handler) latePhaseOf(r *http.Request, late *runner.LateSession) (sessionPhase, error) {
	var none sessionPhase

	// A sweep has no job, so it has no records.
	if late.Job == "" {
		return none, runner.ErrClaimLost
	}

	sess, ctx := &late.Session, r.Context()

	// Defense in depth: the store takes no late record for a job that a restore
	// ended or removed too. This check stays so that such a session writes nothing
	// and so that the refusal names the restore. It does not rely on the store.
	if err := h.afterRestore(ctx, late.Job); err != nil {
		return none, err
	}

	rn, err := h.members.Runner(ctx, sess.Runner)
	if err != nil {
		return none, fmt.Errorf("select runner: %w", err)
	}

	pool, err := h.pools.Pool(ctx, rn.Pool)
	if err != nil {
		return none, fmt.Errorf("select pool: %w", err)
	}

	fence, err := h.fenceOf(r, rn.Namespace)
	if err != nil {
		return none, err
	}

	// The session keeps no operation, because its claim ended.
	var op durable.Operation

	claim := durable.Claim{
		Operation: durable.ID(sess.Operation), Owner: sess.Runner, Token: sess.Token, ExpiresAt: time.Time{},
	}

	return sessionPhase{
		claim: job.PhaseClaim{Job: job.ID(late.Job), Phase: late.Phase, Claim: claim, Fence: fence},
		op:    op, pool: pool, sweep: false,
	}, nil
}

// proxyBatch is a request of a job proxy: a batch of records, or the end mark.
type proxyBatch struct {
	seq   int
	batch proxyrecord.RecordBatch
	mark  *job.ProxyLogMark
	// ignored is the number of the fields of the body that the server does not know.
	ignored int
}

// readProxyRecords checks the number and the body of a batch.
func readProxyRecords(number string, body []byte) (proxyBatch, *recordsRefusalError) {
	var none proxyBatch

	// The canonical form only: "+1" and "01" are not other names of batch 1.
	seq, err := strconv.Atoi(number)
	if err != nil || seq < 0 || seq > protocol.MaxProxyRecordBatches || strconv.Itoa(seq) != number {
		return none, invalidRecords(recordsRefusedNumber,
			fmt.Sprintf("the number of a batch of proxy records is 0 to %d", protocol.MaxProxyRecordBatches-1))
	}

	if len(body) > protocol.MaxProxyRecordsBody {
		return none, invalidRecords(recordsRefusedSize,
			fmt.Sprintf("a batch of proxy records has at most %d bytes", protocol.MaxProxyRecordsBody))
	}

	req := recordsBody{Records: nil, Last: nil}
	// A field that the server does not know is not in req, so no record and no log gets it.
	ignored, err := decodeBody(body, &req)
	if err != nil {
		// The text of a decode error can hold a part of the body.
		return none, invalidRecords(recordsRefusedDecode, "the batch of proxy records is not valid JSON of its form")
	}

	if req.Last != nil {
		return readProxyMark(seq, &req, ignored)
	}

	// The end mark of a full log is the only request with this number.
	if seq == protocol.MaxProxyRecordBatches {
		return none, invalidRecords(recordsRefusedNumber,
			fmt.Sprintf("the number of a batch of proxy records is 0 to %d", protocol.MaxProxyRecordBatches-1))
	}

	// Defense in depth: NewRecordBatch has the same limit. This check stays so
	// that the handler converts no long list.
	if len(req.Records) > protocol.MaxProxyRecords {
		return none, invalidRecords(recordsRefusedContent,
			fmt.Sprintf("a batch has 1 to %d proxy records", protocol.MaxProxyRecords))
	}

	records, ok := recordsOf(req.Records)
	if !ok {
		return none, invalidRecords(recordsRefusedContent, "a proxy record needs each of its fields")
	}

	batch, err := proxyrecord.NewRecordBatch(records)
	if err != nil {
		// The text names the record and the field, and never the value.
		return none, invalidRecords(recordsRefusedContent, err.Error())
	}

	return proxyBatch{seq: seq, batch: batch, mark: nil, ignored: ignored}, nil
}

// readProxyMark checks the end mark of req, a request with the number seq.
func readProxyMark(seq int, req *recordsBody, ignored int) (proxyBatch, *recordsRefusalError) {
	var none proxyBatch

	// An absent list can be a list under a misspelled name, so its records would be lost.
	if req.Records == nil || len(req.Records) != 0 {
		return none, invalidRecords(recordsRefusedMark, "an end mark needs an empty list of proxy records")
	}

	// A missing or misspelled number must not read as 0, which says that the records
	// are complete.
	if req.Last.Missing == nil {
		return none, invalidRecords(recordsRefusedMark, "an end mark needs the number of the missing records")
	}

	// The number of the mark is the number of the batches before it. The recorder
	// checks the two numbers.
	return proxyBatch{
		seq: seq, batch: none.batch, mark: &job.ProxyLogMark{Batches: seq, Missing: *req.Last.Missing},
		ignored: ignored,
	}, nil
}

// recordsBody is protocol.ProxyRecordsRequest as the server reads it.
type recordsBody struct {
	Records []recordBody               `json:"records"`
	Last    *protocol.ProxyRecordsLast `json:"last"`
}

// recordBody is protocol.ProxyRecord as the server reads it. The server ignores a field that
// it does not know, so a misspelled field must not read as empty or as 0: a record with no
// reason says that the request had no failure. A nil field is an absent one.
//
// A field that a later release adds must be optional here: a job proxy of an earlier
// release does not send it, and the refusal of a batch is final.
type recordBody struct {
	ID        *int64     `json:"id"`
	Part      *string    `json:"part"`
	Time      *time.Time `json:"time"`
	Operation *string    `json:"operation"`
	Mode      *string    `json:"mode"`
	Method    *string    `json:"method"`
	Host      *string    `json:"host"`
	Path      *string    `json:"path"`
	Rule      *string    `json:"rule"`
	Reason    *string    `json:"reason"`
	Status    *int       `json:"status"`
	Bytes     *int64     `json:"bytes"`
}

// complete reports whether r has each field.
func (r *recordBody) complete() bool {
	return !slices.Contains([]bool{
		r.ID != nil, r.Part != nil, r.Time != nil, r.Operation != nil, r.Mode != nil, r.Method != nil,
		r.Host != nil, r.Path != nil, r.Rule != nil, r.Reason != nil, r.Status != nil, r.Bytes != nil,
	}, false)
}

// recordsOf returns the domain form of the records of a request, or false when a record
// does not have each field. It does not check the values: NewRecordBatch does.
func recordsOf(in []recordBody) ([]proxyrecord.Record, bool) {
	out := make([]proxyrecord.Record, len(in))

	for i := range in {
		r := &in[i]
		if !r.complete() {
			return nil, false
		}

		out[i] = proxyrecord.Record{
			ID: *r.ID, Part: proxyrecord.RecordPart(*r.Part), Time: *r.Time,
			Operation: proxyrecord.Operation(*r.Operation), Mode: proxyrecord.Mode(*r.Mode),
			Method: *r.Method, Host: *r.Host, Path: *r.Path, Rule: *r.Rule,
			Reason: proxyrecord.RecordReason(*r.Reason), Status: *r.Status, Bytes: *r.Bytes,
		}
	}

	return out, true
}

// lateRefusalOf is recordsRefusalOf for a batch after the end of the phase. A lost claim
// is a refusal there: the time for the last records passed.
func lateRefusalOf(err error, seq int) *recordsRefusalError {
	if errors.Is(err, job.ErrClaimLost) {
		return &recordsRefusalError{
			reason: recordsRefusedLate, status: http.StatusConflict, code: protocol.ErrorClaimLost,
			message: "the phase ended, and the time for its last proxy records passed",
		}
	}

	return recordsRefusalOf(err, seq)
}

// recordsRefusalOf returns the refusal of the batch seq by the recorder, or nil
// for an error that is not a refusal of the batch, for example a lost claim.
func recordsRefusalOf(err error, seq int) *recordsRefusalError {
	if _, ok := errors.AsType[*job.LogCapError](err); ok {
		return invalidRecords(recordsRefusedCap, "the proxy log is at its cap")
	}

	if chunkErr, ok := errors.AsType[*job.ChunkError](err); ok && chunkErr.Rule == job.ChunkOutOfOrder {
		return invalidRecords(recordsRefusedOrder,
			fmt.Sprintf("batch %d is not the next one, which is %d", seq, chunkErr.Next))
	}

	if errors.Is(err, job.ErrConflict) {
		return &recordsRefusalError{
			reason: recordsRefusedHash, status: http.StatusConflict, code: protocol.ErrorConflict,
			message: fmt.Sprintf("batch %d has other records", seq),
		}
	}

	if errors.Is(err, job.ErrLateRequest) {
		return &recordsRefusalError{
			reason: recordsRefusedLate, status: http.StatusBadRequest, code: protocol.ErrorRequestAfterEnd,
			message: "a request of the batch started after the end of the phase",
		}
	}

	if errors.Is(err, job.ErrInvalid) {
		return invalidRecords(recordsRefusedLog, "the proxy log of the session does not take this batch")
	}

	return nil
}

// refuseProxyRecords writes the audit entry of a refused batch, through the
// shared denial limiter, and answers it. The entry holds the reason, the claim
// and the job, and no value of the batch.
func (h *Handler) refuseProxyRecords(
	w http.ResponseWriter, r *http.Request, c *call, sp *sessionPhase, refused *recordsRefusalError,
) {
	h.recordRefusedRecords(r, c, sp.pool.Namespace, string(sp.claim.Job), refused.reason)

	h.writeRefusal(r.Context(), w, refusedRequest{
		err: refused, status: refused.status, reason: refused.reason,
		body: protocol.Error{Code: refused.code, Message: refused.message, Supported: ""},
	})
}

// recordRefusedRecords writes the denied entry of a refused batch of c for the job
// of its claim in ns. The entry never holds a value of the batch.
func (h *Handler) recordRefusedRecords(r *http.Request, c *call, ns namespace.Name, jobID, why string) {
	p := identity.Principal{
		Subject: c.session.Runner, DisplayName: "", Admin: false, TokenID: "", TokenExpiresAt: time.Time{},
		TemporaryAdministrator: false, TemporaryExpiresAt: time.Time{}, Kind: "", Credential: "", JobID: jobID,
	}

	h.refusals.Record(r.Context(), r, p, refusal.Denial{
		Action: actionProxyRecordsRefused, Object: identity.NamespaceObject(ns),
		Reason: fmt.Sprintf("proxy records refused: reason %s; claim %s token %d; job %s",
			why, c.session.Operation, c.session.Token, jobID),
		ReasonWithin: nil, Window: 0,
	})
}

// recordRestoredRecords writes the denied entry of the records of c, which err
// refuses because a restore ended or removed the job. It writes none for another
// refusal: that one has no phase, so it has no entry.
func (h *Handler) recordRestoredRecords(r *http.Request, c *call, err error) {
	if !lateResult(err) {
		return
	}

	s := lateSessionOf(&c.session)

	if c.late != nil {
		s.job = c.late.Job
	} else if ended, endedErr := h.handoffs.EndedSession(r.Context(), s.id); endedErr == nil {
		s.job = ended.Job
	}

	ns, jobID := h.unphasedEndRefusalFacts(r.Context(), s)
	h.recordRefusedRecords(r, c, ns, jobID, lateReason(err))
}
