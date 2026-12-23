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

// maxProxySession is the longest ID of a proxy session in a proxy log.
const maxProxySession = 128

// proxySessionBytes are the bytes of the ID of a proxy session.
const proxySessionBytes = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-_"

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
	// proxy log under c. After the end of the phase it returns ErrClaimLost. A
	// batch above a limit is a LogCapError.
	AppendProxyRecords(ctx context.Context, c PhaseClaim, a ProxyAppend) error
}

var _ ProxyRecorder = (*DurableRecorder)(nil)

// openProxyLog returns the proxy log of the claim token in p that did not end,
// or nil.
func openProxyLog(p *Phase, token int64) *ProxyLog {
	for i := range p.ProxyLogs {
		if l := &p.ProxyLogs[i]; l.Token == token && l.EndedAt.IsZero() {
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
		EndedAt: time.Time{}, Counts: proxyrecord.RecordCounts{Allowed: 0, Refused: 0}, Log: nil,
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

	l := openProxyLog(&j.Phases[k.Phase], k.Token)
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

	if err := checkProxyAppend(&j, &c, &a); err != nil {
		return err
	}

	return r.storeChunkOf(ctx, c, &j, read)
}

// checkProxyAppend checks the session and the operation of a against the proxy
// log of the claim c in j.
//
// Defense in depth: the handler takes the session from the credential, and the
// store finds the log by the token of the live claim. This check stays so that a
// session of another claim never writes to this log.
func checkProxyAppend(j *Job, c *PhaseClaim, a *ProxyAppend) error {
	p, token := &j.Phases[c.Phase], c.Claim.Token

	l := openProxyLog(p, token)

	switch {
	case l == nil && slices.ContainsFunc(p.ProxyLogs, func(l ProxyLog) bool { return l.Token == token }):
		// The phase ended, and the claim with it. The sender must stop.
		return fmt.Errorf("%w: the proxy log of claim %d ended", ErrClaimLost, token)
	case l == nil || l.Session != a.Session:
		return fmt.Errorf("%w: the proxy session has no open proxy log under claim %d", ErrInvalid, token)
	case string(a.Batch.Operation()) != string(j.Spec.Operation):
		return fmt.Errorf("%w: the records are not of the operation of job %s", ErrInvalid, j.ID)
	default:
		return nil
	}
}

// proxyCaps returns the caps of a proxy log. The caps of the phase are for the
// step logs only, so a step with a long log does not stop the records.
func proxyCaps(a *ProxyAppend) *LogCaps {
	const none = 1 << 62

	return &LogCaps{ChunksPerStep: a.MaxChunks, BytesPerStep: a.MaxBytes, ChunksPerPhase: none, BytesPerPhase: none}
}
