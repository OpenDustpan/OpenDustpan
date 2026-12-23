package job

import (
	"bytes"
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/history"
	"opendustpan.org/opendustpan/pkg/jobproxy/proxyrecord"
)

// ProxyLogStep is the step name that the store gives to the chunks of a proxy
// log. No step can have it, because the name of a step is never empty.
const ProxyLogStep = ""

// proxyLogReason is the reason of the audit entry of the proxy logs of a phase.
const proxyLogReason = "proxy-phase-ended"

// lateProxyReason is the reason of the audit entry of records or of an end mark that
// came after the end of the phase.
const lateProxyReason = "proxy-records-late"

// maxProxySession is the longest ID of a proxy session in a proxy log.
const maxProxySession = 128

// proxySessionBytes are the bytes of the ID of a proxy session.
const proxySessionBytes = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-_"

// LateProxyRecords is the time after the end of a phase in which the server still
// takes the records of its proxy session. A job proxy sends the last records after
// the call that ends the phase, because that call goes through the job proxy too.
const LateProxyRecords = 30 * time.Second

// maxMissingRecords is the most missing records that a mark can name.
const maxMissingRecords = int64(1) << 40

// ProxyLogMark is the end mark of a proxy log: the job proxy sent all that it can
// send. No batch comes after it.
type ProxyLogMark struct {
	// Batches is the number of the batches of the log.
	Batches int
	// Missing is the number of the records that the job proxy could not send.
	Missing int64
}

// validate returns ErrInvalid for a number that no job proxy sends.
func (m ProxyLogMark) validate() error {
	if m.Batches < 0 || m.Batches > MaxLogChunks {
		return fmt.Errorf("%w: a proxy log has 0 to %d batches", ErrInvalid, MaxLogChunks)
	}

	if m.Missing < 0 || m.Missing > maxMissingRecords {
		return fmt.Errorf("%w: the number of missing proxy records is not 0 to %d", ErrInvalid, maxMissingRecords)
	}

	return nil
}

// ProxyLog is the log of the requests that the job proxy of one claim handled.
type ProxyLog struct {
	// Token is the token of the claim, and Owner is the subject that held it.
	Token int64
	Owner string
	// Session is the ID of the proxy session.
	Session string
	// RulesDigest is the digest of the proxy rules that the job proxy applied.
	RulesDigest string
	OpenedAt    time.Time
	// EndedAt is the time that the phase ended, or the zero time. The audit
	// entry of the phase counts the log at this time, and only then.
	EndedAt time.Time
	// Counts are the requests in the stored chunks.
	Counts proxyrecord.RecordCounts
	// Log is the log version that holds the chunks, or nil before the first
	// one.
	Log *LogRef
	// Mark is the end mark, or nil when the job proxy sent none.
	Mark *ProxyLogMark
}

// ProxyLogOpen is what the open of a proxy log records.
type ProxyLogOpen struct {
	Session     string
	RulesDigest string
}

// validate returns ErrInvalid for a session or a digest that is not valid. The
// two values go to an audit entry.
func (o ProxyLogOpen) validate() error {
	if o.Session == "" || len(o.Session) > maxProxySession {
		return fmt.Errorf("%w: a proxy session ID has 1 to %d bytes", ErrInvalid, maxProxySession)
	}

	if strings.ContainsFunc(o.Session, func(r rune) bool { return !strings.ContainsRune(proxySessionBytes, r) }) {
		return fmt.Errorf("%w: a proxy session ID has letters, digits, '-' and '_'", ErrInvalid)
	}

	if !ValidHash(o.RulesDigest) {
		return fmt.Errorf("%w: the digest of the proxy rules is not a SHA-256", ErrInvalid)
	}

	return nil
}

// maxProxyRequests is the most requests that one proxy log counts: each chunk
// holds one batch.
const maxProxyRequests = int64(MaxLogChunks) * proxyrecord.MaxBatchRecords

// maxPhaseOperation bounds the ID of the durable operation of a phase.
const maxPhaseOperation = 128

// CheckStoredProxyLogs returns ErrInvalid for the proxy logs of a stored phase
// that no open and no append writes. A stored row can come from a restore or
// from another version, and the end of the phase puts the kind, the operation
// and these values in an audit entry. The error names the field and never the
// value. A phase with no proxy log passes.
func CheckStoredProxyLogs(p *Phase) error {
	if len(p.ProxyLogs) == 0 {
		return nil
	}

	switch p.Kind {
	case PhasePlan, PhaseApply, PhaseDeliver:
	default:
		return fmt.Errorf("%w: the kind of a phase with a proxy log is not known", ErrInvalid)
	}

	// A new plan clears the operation of its phase.
	if p.Operation != "" && !ident.Valid(p.Operation, maxPhaseOperation) {
		return fmt.Errorf("%w: the operation of a phase with a proxy log is not an ID", ErrInvalid)
	}

	for i := range p.ProxyLogs {
		if err := checkStoredProxyLog(&p.ProxyLogs[i]); err != nil {
			return err
		}
	}

	return nil
}

// checkStoredProxyLog checks one log for CheckStoredProxyLogs.
func checkStoredProxyLog(l *ProxyLog) error {
	// Defense in depth: OpenProxyLog checks the two values too. This check
	// does not rely on it.
	if err := (ProxyLogOpen{Session: l.Session, RulesDigest: l.RulesDigest}).validate(); err != nil {
		return err
	}

	if l.Token < 0 {
		return fmt.Errorf("%w: the claim token of a proxy log is below 0", ErrInvalid)
	}

	// Defense in depth: MarkProxyLogRecord checks the mark too. This check does
	// not rely on it.
	if l.Mark != nil {
		if err := l.Mark.validate(); err != nil {
			return err
		}
	}

	return checkRequestCounts(l.Counts)
}

// checkRequestCounts returns ErrInvalid for a count that no proxy log reaches.
// The bound also keeps the sum of the logs of a phase in its range.
func checkRequestCounts(n proxyrecord.RecordCounts) error {
	if n.Allowed < 0 || n.Refused < 0 || n.Allowed > maxProxyRequests || n.Refused > maxProxyRequests {
		return fmt.Errorf("%w: a request count of a proxy log is not 0 to %d", ErrInvalid, maxProxyRequests)
	}

	return nil
}

// ProxyAppend is one batch of records that a proxy session appends.
type ProxyAppend struct {
	Session string
	// Seq is the number of the batch, from 0.
	Seq   int
	Batch proxyrecord.RecordBatch
	// MaxChunks and MaxBytes are the limits of the proxy log.
	MaxChunks int
	MaxBytes  int64
}

// ProxyRecorder is the port that stores the records of a job proxy. Each call
// checks the claim, as a call of Recorder does: a claim that is not live is
// ErrClaimLost.
type ProxyRecorder interface {
	// OpenProxyLog records that the proxy session of o runs under the claim c.
	// A second call with the same values changes nothing. Another session under
	// the same claim is ErrConflict, and a value that is not valid is
	// ErrInvalid.
	OpenProxyLog(ctx context.Context, c PhaseClaim, o ProxyLogOpen) error
	// AppendProxyRecords stores the batch a.Seq. The same number with the same
	// records changes nothing, and with other records it is ErrConflict. It
	// returns ErrInvalid for a number that is not the next one, for an empty
	// batch, for records of another operation, and for a session with no open
	// proxy log under c. A batch above a limit is a LogCapError.
	//
	// The claim that ended the phase can append until LateProxyRecords after the
	// end, on the clock of the store. A late batch with a request that started after
	// the end is ErrInvalid. After that time, and for each other claim that is not
	// live, it returns ErrClaimLost. A new batch after the end mark is ErrInvalid.
	AppendProxyRecords(ctx context.Context, c PhaseClaim, a ProxyAppend) error
	// MarkProxyLog stores the end mark m of the proxy log of session, with the time
	// rules of AppendProxyRecords. The same mark again changes nothing, and another
	// one is ErrConflict. It returns ErrInvalid when m does not name the number of
	// the stored batches, and for a session with no proxy log under c.
	MarkProxyLog(ctx context.Context, c PhaseClaim, session string, m ProxyLogMark) error
}

var _ ProxyRecorder = (*DurableRecorder)(nil)

// openProxyLog returns the proxy log of the claim token in p that did not end,
// or nil. A log with an end mark is not open.
func openProxyLog(p *Phase, token int64) *ProxyLog {
	for i := range p.ProxyLogs {
		if l := &p.ProxyLogs[i]; l.Token == token && l.EndedAt.IsZero() && l.Mark == nil {
			return l
		}
	}

	return nil
}

// proxyLogFor returns the proxy log that a write with the key k may change, or nil:
// the open log of the claim, or for a late key the log that ended.
func proxyLogFor(p *Phase, k StepKey) *ProxyLog {
	if k.LateAt.IsZero() {
		return openProxyLog(p, k.Token)
	}

	if l := lateProxyLog(p, k); l != nil && l.Mark == nil {
		return l
	}

	return nil
}

// lateProxyLog returns the proxy log of the late key k in p, or nil. The log ended
// at most LateProxyRecords before the time of k, and no later claim of the phase has a
// proxy log: only the claim that ended the phase writes late.
func lateProxyLog(p *Phase, k StepKey) *ProxyLog {
	var found *ProxyLog

	for i := range p.ProxyLogs {
		l := &p.ProxyLogs[i]

		switch {
		case l.Token > k.Token:
			return nil
		case l.Token == k.Token:
			found = l
		}
	}

	if found == nil || found.EndedAt.IsZero() {
		return nil
	}

	// A time before the end is a clock that moved back: refuse it too.
	if late := k.LateAt.Sub(found.EndedAt); late < 0 || late > LateProxyRecords {
		return nil
	}

	return found
}

// LateProxyKey returns the key of a write to the proxy log of the claim c in j after
// the end of the phase, at the time now. It returns ErrClaimLost when the claim may not
// write late. A store calls it in the transaction of the write, after the check of
// the live claim refused.
func LateProxyKey(j *Job, c *PhaseClaim, now time.Time) (StepKey, error) {
	lost := fmt.Errorf("%w: claim %d of job %s takes no late proxy records", ErrClaimLost, c.Claim.Token, j.ID)

	if c.Phase < 0 || c.Phase >= len(j.Phases) || now.IsZero() {
		return StepKey{}, lost
	}

	p := &j.Phases[c.Phase]
	k := StepKey{Phase: c.Phase, Token: c.Claim.Token, Name: ProxyLogStep, LateAt: now}

	l := lateProxyLog(p, k)
	if l == nil || l.Owner != c.Claim.Owner || p.Operation != string(c.Claim.Operation) {
		return StepKey{}, lost
	}

	return k, nil
}

// CheckLateRecords returns ErrInvalid when the key k is late and the newest request
// of a batch started after the end of the phase.
func CheckLateRecords(j *Job, k StepKey, newest time.Time) error {
	if k.LateAt.IsZero() {
		return nil
	}

	if k.Phase < 0 || k.Phase >= len(j.Phases) {
		return fmt.Errorf("%w: job %s has no phase %d", ErrInvalid, j.ID, k.Phase)
	}

	l := lateProxyLog(&j.Phases[k.Phase], k)
	if l == nil {
		return fmt.Errorf("%w: claim %d takes no late proxy records", ErrClaimLost, k.Token)
	}

	if newest.After(l.EndedAt) {
		return fmt.Errorf("%w: a late batch has a request that started after the end of the phase", ErrInvalid)
	}

	return nil
}

// newestRequest returns the latest start of a request in b, or the zero time. The end
// of a request can come after the end of the phase: the call that ends the phase goes
// through the job proxy too.
func newestRequest(b *proxyrecord.RecordBatch) time.Time {
	var newest time.Time

	for _, r := range b.Records() {
		if r.Part != proxyrecord.PartEnd && r.Time.After(newest) {
			newest = r.Time
		}
	}

	return newest
}

// RecordsState says if the server has each connection record of a phase.
type RecordsState string

const (
	// RecordsPending is the state while a job proxy can still send records.
	RecordsPending RecordsState = "pending"
	// RecordsComplete is the state when each job proxy said that no record is missing.
	RecordsComplete RecordsState = "complete"
	// RecordsNotComplete is the state when records are missing, or when a job proxy did
	// not say that it sent them all.
	RecordsNotComplete RecordsState = "not-complete"
)

// RecordsCompleteness is the answer to the question if the connection records of a
// phase are complete. Missing is the number of the missing records, or nil when it is
// not known.
type RecordsCompleteness struct {
	State   RecordsState
	Missing *int64
}

// ProxyRecordsCompleteness returns the completeness of the records of the phase p at the
// time now, or nil for a phase with no job proxy. The worst log of the phase decides.
func ProxyRecordsCompleteness(p *Phase, now time.Time) *RecordsCompleteness {
	if len(p.ProxyLogs) == 0 {
		return nil
	}

	var (
		missing          int64
		pending, unknown bool
	)

	for i := range p.ProxyLogs {
		l := &p.ProxyLogs[i]

		switch {
		case l.Mark != nil:
			missing += l.Mark.Missing
		case i < len(p.ProxyLogs)-1:
			// A later claim replaced this one, so nothing more comes.
			unknown = true
		case l.EndedAt.IsZero() || !now.After(l.EndedAt.Add(LateProxyRecords)):
			pending = true
		default:
			unknown = true
		}
	}

	switch {
	case unknown:
		return &RecordsCompleteness{State: RecordsNotComplete, Missing: nil}
	case missing > 0 && pending:
		// More can be missing at the end, so the number is not known yet.
		return &RecordsCompleteness{State: RecordsNotComplete, Missing: nil}
	case missing > 0:
		return &RecordsCompleteness{State: RecordsNotComplete, Missing: &missing}
	case pending:
		return &RecordsCompleteness{State: RecordsPending, Missing: nil}
	default:
		return &RecordsCompleteness{State: RecordsComplete, Missing: &missing}
	}
}

// MarkProxyLogRecord stores the end mark m in the proxy log of k in j, with the rules
// of ProxyRecorder.MarkProxyLog. It reports whether j changed.
func MarkProxyLogRecord(j *Job, k StepKey, session string, m ProxyLogMark) (bool, error) {
	// Defense in depth: the recorder checks the values too. This check stays so
	// that another caller of the store cannot skip it.
	if err := m.validate(); err != nil {
		return false, err
	}

	if k.Phase < 0 || k.Phase >= len(j.Phases) {
		return false, fmt.Errorf("%w: job %s has no phase %d", ErrInvalid, j.ID, k.Phase)
	}

	l := markedProxyLog(&j.Phases[k.Phase], k)

	switch {
	// Defense in depth: the recorder checks the session too. This check stays so
	// that a mark never lands in the log of another session.
	case l == nil || l.Session != session:
		return false, fmt.Errorf("%w: the proxy session has no proxy log under claim %d", ErrInvalid, k.Token)
	case l.Mark != nil && *l.Mark == m:
		return false, nil
	case l.Mark != nil:
		return false, fmt.Errorf("%w: the proxy log of claim %d has another end mark", ErrConflict, k.Token)
	}

	stored := 0
	if l.Log != nil {
		stored = l.Log.Chunks
	}

	if m.Batches != stored {
		return false, &ChunkError{
			Rule: ChunkOutOfOrder, Next: stored,
			err: fmt.Errorf("%w: the end mark names %d batches, the proxy log has %d", ErrInvalid, m.Batches, stored),
		}
	}

	l.Mark = &m

	return true, nil
}

// markedProxyLog is proxyLogFor for a mark: a log that has a mark is found too, so that
// the same mark can come again.
func markedProxyLog(p *Phase, k StepKey) *ProxyLog {
	if !k.LateAt.IsZero() {
		return lateProxyLog(p, k)
	}

	for i := range p.ProxyLogs {
		if l := &p.ProxyLogs[i]; l.Token == k.Token && l.EndedAt.IsZero() {
			return l
		}
	}

	return nil
}

// proxyLogVersion returns the log version with the ID version of a proxy log of
// p, or nil.
func proxyLogVersion(p *Phase, version string) *LogRef {
	for i := range p.ProxyLogs {
		if l := p.ProxyLogs[i].Log; l != nil && l.ID == version {
			return l
		}
	}

	return nil
}

// isProxyLog reports whether the log version id is a proxy log of j.
func isProxyLog(j *Job, id string) bool {
	for i := range j.Phases {
		if proxyLogVersion(&j.Phases[i], id) != nil {
			return true
		}
	}

	return false
}

// OpenProxyLogRecord applies the open o under the claim pc to j, at the time
// now. It reports whether j changed. The rules are the ones of
// ProxyRecorder.OpenProxyLog.
func OpenProxyLogRecord(j *Job, pc *PhaseClaim, o ProxyLogOpen, now time.Time) (bool, error) {
	// Defense in depth: the recorder checks the values too. This check stays so
	// that another caller of the store cannot skip it.
	if err := o.validate(); err != nil {
		return false, err
	}

	if pc.Phase < 0 || pc.Phase >= len(j.Phases) {
		return false, fmt.Errorf("%w: job %s has no phase %d", ErrInvalid, j.ID, pc.Phase)
	}

	p := &j.Phases[pc.Phase]

	if l := openProxyLog(p, pc.Claim.Token); l != nil {
		if l.Session == o.Session && l.RulesDigest == o.RulesDigest {
			return false, nil
		}

		return false, fmt.Errorf("%w: claim %d has the proxy session %s", ErrConflict, pc.Claim.Token, l.Session)
	}

	p.ProxyLogs = append(p.ProxyLogs, ProxyLog{
		Token: pc.Claim.Token, Owner: pc.Claim.Owner, Session: o.Session, RulesDigest: o.RulesDigest, OpenedAt: now,
		EndedAt: time.Time{}, Counts: proxyrecord.RecordCounts{Allowed: 0, Refused: 0}, Log: nil, Mark: nil,
	})

	return true, nil
}

// CountProxyRecords adds the counts n of a confirmed chunk to the proxy log of
// the claim in k. It does nothing for a chunk of a step log. It returns
// ErrInvalid when the claim has no open proxy log, so no chunk goes uncounted.
func CountProxyRecords(j *Job, k StepKey, n proxyrecord.RecordCounts) error {
	if k.Name != ProxyLogStep {
		return nil
	}

	if k.Phase < 0 || k.Phase >= len(j.Phases) {
		return fmt.Errorf("%w: job %s has no phase %d", ErrInvalid, j.ID, k.Phase)
	}

	l := proxyLogFor(&j.Phases[k.Phase], k)
	if l == nil {
		return fmt.Errorf("%w: claim %d has no open proxy log", ErrInvalid, k.Token)
	}

	// Each value is in the range first, so the addition cannot overflow.
	if err := checkRequestCounts(n); err != nil {
		return err
	}

	sum := proxyrecord.RecordCounts{Allowed: l.Counts.Allowed + n.Allowed, Refused: l.Counts.Refused + n.Refused}
	if err := checkRequestCounts(sum); err != nil {
		return err
	}

	l.Counts = sum

	return nil
}

// EndProxyLogs ends the open proxy logs of the phase at index phase of j, at
// the time now, and returns the audit entry of the phase. It returns nil when
// the phase has no open proxy log, so each proxy log is in one entry only. A
// phase that runs again after a new plan has new proxy logs, and their own entry.
func EndProxyLogs(j *Job, phase int, now time.Time) *audit.Entry {
	if phase < 0 || phase >= len(j.Phases) {
		return nil
	}

	var (
		total proxyrecord.RecordCounts
		last  *ProxyLog
		ended int
	)

	for i := range j.Phases[phase].ProxyLogs {
		l := &j.Phases[phase].ProxyLogs[i]
		if !l.EndedAt.IsZero() {
			continue
		}

		l.EndedAt = now
		if l.Log != nil {
			l.Log.ClosedAt = now
		}

		total.Allowed += l.Counts.Allowed
		total.Refused += l.Counts.Refused
		last = l
		ended++
	}

	if last == nil {
		return nil
	}

	entry := proxyEntry(j, phase, now, []audit.Change{
		textChange("phase", string(j.Phases[phase].Kind)),
		textChange("allowed", strconv.FormatInt(total.Allowed, 10)),
		textChange("refused", strconv.FormatInt(total.Refused, 10)),
		textChange("rulesDigest", "sha256:"+last.RulesDigest),
		textChange("sessions", strconv.Itoa(ended)),
		textChange("lastSession", last.Session),
	})

	return &entry
}

// textChange returns the change of an entry that records a value.
func textChange(key, value string) audit.Change {
	return audit.Change{Key: key, Old: nil, New: value, Layer: "", TakesEffect: ""}
}

// LateProxyEntry returns the audit entry of a late write to the proxy log of k in j, or
// nil when k is not late: the end of the phase wrote its entry before these records. The
// counts n are the requests of a late batch, and m is a late end mark, or nil.
func LateProxyEntry(j *Job, k StepKey, n proxyrecord.RecordCounts, m *ProxyLogMark) *audit.Entry {
	if k.LateAt.IsZero() || k.Phase < 0 || k.Phase >= len(j.Phases) {
		return nil
	}

	l := lateProxyLog(&j.Phases[k.Phase], k)
	if l == nil {
		return nil
	}

	changes := []audit.Change{
		textChange("phase", string(j.Phases[k.Phase].Kind)),
		textChange("session", l.Session),
		textChange("allowed", strconv.FormatInt(n.Allowed, 10)),
		textChange("refused", strconv.FormatInt(n.Refused, 10)),
	}

	if m != nil {
		changes = append(changes, textChange("missing", strconv.FormatInt(m.Missing, 10)))
	}

	entry := proxyEntry(j, k.Phase, k.LateAt, changes)
	entry.Reason = lateProxyReason

	return &entry
}

// proxyEntry returns the audit entry of the proxy logs of a phase. The server
// writes it, because a phase can end with no live claim. It holds no host and
// no path.
func proxyEntry(j *Job, phase int, now time.Time, changes []audit.Change) audit.Entry {
	unit := j.Spec.Unit

	return audit.Entry{
		At: now.UTC(), Namespace: unit.Namespace(), Subject: history.ServerSubject, IDPSubject: "", TokenID: "",
		Action: string(ActionRunnerClaim), Object: unit.String(), Version: j.Phases[phase].Operation, ValuePath: "",
		ValueCount: nil, Changes: changes, SourceIP: "", UserAgent: "", Channel: audit.ChannelAPI,
		Kind: audit.KindChange, Outcome: audit.OutcomeSuccess, RequestID: "", ObjectID: unit.UnitID(), PrevHash: "",
		Hash: "", Sequence: 0, FenceVersion: 0, PrincipalKind: audit.PrincipalKindService, JobID: string(j.ID),
		Reason: proxyLogReason, Origin: nil,
	}
}

// OpenProxyLog implements ProxyRecorder.
func (r *DurableRecorder) OpenProxyLog(ctx context.Context, c PhaseClaim, o ProxyLogOpen) error {
	if err := o.validate(); err != nil {
		return err
	}

	kind, err := r.kindOf(ctx, c)
	if err != nil {
		return err
	}

	if gateErr := r.requireApplyClaim(ctx, c, kind); gateErr != nil {
		return gateErr
	}

	return r.store.OpenProxyLog(ctx, c, o)
}

// AppendProxyRecords implements ProxyRecorder.
func (r *DurableRecorder) AppendProxyRecords(ctx context.Context, c PhaseClaim, a ProxyAppend) error {
	if a.Seq < 0 || a.Seq >= MaxLogChunks {
		return fmt.Errorf("%w: batch number %d is not 0 to %d", ErrInvalid, a.Seq, MaxLogChunks-1)
	}

	lines := a.Batch.Lines()
	if len(lines) == 0 {
		return fmt.Errorf("%w: a batch of proxy records is empty", ErrInvalid)
	}

	read, err := readAppend(&chunkAppend{
		step: ProxyLogStep, seq: a.Seq, chunk: bytes.NewReader(lines), caps: proxyCaps(&a), counts: a.Batch.Counts(),
		newest: newestRequest(&a.Batch),
	})
	if err != nil {
		return err
	}

	j, err := r.jobOf(ctx, c)
	if err != nil {
		return err
	}

	if c.Phase < 0 || c.Phase >= len(j.Phases) {
		return fmt.Errorf("%w: job %s has no phase %d", ErrNotFound, j.ID, c.Phase)
	}

	if err := checkProxySession(&j, &c, a.Session); err != nil {
		return err
	}

	if string(a.Batch.Operation()) != string(j.Spec.Operation) {
		return fmt.Errorf("%w: the records are not of the operation of job %s", ErrInvalid, j.ID)
	}

	return r.storeChunkOf(ctx, c, &j, read)
}

// MarkProxyLog implements ProxyRecorder.
func (r *DurableRecorder) MarkProxyLog(ctx context.Context, c PhaseClaim, session string, m ProxyLogMark) error {
	if err := m.validate(); err != nil {
		return err
	}

	j, err := r.jobOf(ctx, c)
	if err != nil {
		return err
	}

	if c.Phase < 0 || c.Phase >= len(j.Phases) {
		return fmt.Errorf("%w: job %s has no phase %d", ErrNotFound, j.ID, c.Phase)
	}

	if err := checkProxySession(&j, &c, session); err != nil {
		return err
	}

	return r.store.MarkProxyLog(ctx, c, session, m)
}

// checkProxySession checks that the claim c in j has a proxy log of session.
//
// Defense in depth: the handler takes the session from the credential, and the
// store finds the log by the token of the claim. This check stays so that a
// session of another claim never writes to this log.
func checkProxySession(j *Job, c *PhaseClaim, session string) error {
	logs, token := j.Phases[c.Phase].ProxyLogs, c.Claim.Token

	own := func(l ProxyLog) bool { return l.Token == token && l.Session == session }
	if !slices.ContainsFunc(logs, own) {
		return fmt.Errorf("%w: the proxy session has no proxy log under claim %d", ErrInvalid, token)
	}

	return nil
}

// writeKey returns the key of a write to the log of step under the claim c. The key is
// late for a proxy log that ended. Its time is the end of the log: the recorder does
// not decide if the write is in time, the store does that on its own clock.
func writeKey(j *Job, c *PhaseClaim, step string) StepKey {
	k := StepKey{Phase: c.Phase, Token: c.Claim.Token, Name: step, LateAt: time.Time{}}
	if step != ProxyLogStep {
		return k
	}

	for i := range j.Phases[c.Phase].ProxyLogs {
		if l := &j.Phases[c.Phase].ProxyLogs[i]; l.Token == k.Token {
			k.LateAt = l.EndedAt
		}
	}

	return k
}

// proxyCaps returns the caps of a proxy log. The caps of the phase are for the
// step logs only, so a step with a long log does not stop the records.
func proxyCaps(a *ProxyAppend) *LogCaps {
	const none = 1 << 62

	return &LogCaps{ChunksPerStep: a.MaxChunks, BytesPerStep: a.MaxBytes, ChunksPerPhase: none, BytesPerPhase: none}
}
