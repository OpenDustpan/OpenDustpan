package job

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/history"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/jobproxy"
	"opendustpan.org/opendustpan/pkg/jobproxy/proxyrecord"
)

// TestAppendProxyRecordsStopsBeforeTheStore checks the guards of the recorder
// alone: a batch number out of range reads no job, and a session with no open
// proxy log reserves no chunk. The store refuses both too, so its fakes count
// the calls that must not come.
//
// Guards under test: the check of Seq, the check of an empty batch and the check of the open proxy log in
// AppendProxyRecords.
func TestAppendProxyRecordsStopsBeforeTheStore(t *testing.T) {
	t.Parallel()

	batch, err := proxyrecord.NewRecordBatch([]proxyrecord.Record{
		{
			ID:   1,
			Part: proxyrecord.PartStart,
			Time: time.Date(2026, time.December, 21, 10, 0, 0, 0, time.UTC),
			Operation: proxyrecord.Operation(
				jobproxy.OperationPlan,
			),
			Mode:   proxyrecord.Mode(jobproxy.ModeInspect),
			Method: "GET",
			Host:   "api.example.com",
			Path:   "/v1",
			Rule:   "r",
			Reason: proxyrecord.RecordReasonNone,
			Status: 0,
			Bytes:  0,
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	unit, err := identity.UnitObject("opentofu", "acme", "network")
	if err != nil {
		t.Fatal(err)
	}

	at := time.Date(2026, time.December, 21, 11, 0, 0, 0, time.UTC)

	// The literals name no field on purpose: this test needs only the open and
	// the ended proxy log.
	var ended, open ProxyLog
	ended.Session, ended.EndedAt, ended.EndedPhase = "rps-1", at, true
	open.Session = "rps-1"

	for name, tt := range map[string]struct {
		batch proxyrecord.RecordBatch
		logs  []ProxyLog
		seq   int
		reads int
		want  error
	}{
		"a negative number":      {batch, nil, -1, 0, ErrInvalid},
		"a number above the end": {batch, nil, MaxLogChunks, 0, ErrInvalid},
		"an empty batch":         {proxyrecord.RecordBatch{}, []ProxyLog{open}, 0, 0, ErrInvalid},
		"no proxy log":           {batch, nil, 0, 1, ErrInvalid},
		"another operation":      {batch, []ProxyLog{open}, 0, 1, ErrInvalid},
		// A log that ended takes late records, with the same checks.
		"another operation late": {batch, []ProxyLog{ended}, 0, 1, ErrInvalid},
	} {
		var j Job

		j.ID, j.Spec.Unit, j.Phases = "job-1", unit, make([]Phase, 1)
		// The batch has the records of a plan.
		j.Spec.Operation = OperationDestroy
		j.Phases[0].Kind, j.Phases[0].ProxyLogs = PhasePlan, tt.logs

		jobs := &chunkJobs{Store: nil, job: j, err: nil, reads: 0}
		store := &chunkReserves{RecordStore: nil, reserves: 0}
		r := &DurableRecorder{
			store:       store,
			jobs:        jobs,
			blobs:       nil,
			sealer:      nil,
			namespaces:  nil,
			applyGate:   nil,
			denialAudit: nil,
			retention: history.RetentionSettings{
				Plan:   0,
				JobLog: 0,
			},
			now: func() time.Time { return at },
			log: slog.New(slog.DiscardHandler),
		}

		var c PhaseClaim

		c.Job, c.Fence.Namespace = "job-1", "acme"

		err = r.AppendProxyRecords(t.Context(), c, ProxyAppend{
			Session: "rps-1", Seq: tt.seq, Batch: tt.batch, MaxChunks: 1, MaxBytes: 1 << 20,
		})
		if !errors.Is(err, tt.want) || strings.Contains(fmt.Sprint(err), "api.example.com") {
			t.Errorf("%s: %v, want %v with no host", name, err, tt.want)
		}

		if jobs.reads != tt.reads || store.reserves != 0 {
			t.Errorf("%s: %d job reads and %d reserves, want %d and 0", name, jobs.reads, store.reserves, tt.reads)
		}
	}
}

// TestIsCurrentLogCountsAProxyLog checks the guard of the artifact store alone:
// no later version replaces a proxy log, so it is always current.
func TestIsCurrentLogCountsAProxyLog(t *testing.T) {
	t.Parallel()

	var (
		j Job
		l ProxyLog
		v LogRef
	)

	v.ID, l.Log = "jlv-7", &v
	j.Phases = make([]Phase, 2)
	j.Phases[1].ProxyLogs = []ProxyLog{l}

	if !isCurrentLog(&j, "jlv-7") || isCurrentLog(&j, "jlv-8") {
		t.Fatal("isCurrentLog must report the proxy log jlv-7 and no other version")
	}
}

// TestCheckStoredProxyLogsBounds checks the edges of the check: a log with no
// value is refused, a phase with no log passes, an operation that a new plan
// cleared passes, a count passes up to the limit only, and a kind that is not
// known is refused.
func TestCheckStoredProxyLogsBounds(t *testing.T) {
	t.Parallel()

	var empty, full ProxyLog

	full.Session, full.RulesDigest = "rps-1", strings.Repeat("ab", 32)
	full.Counts.Allowed, full.Counts.Refused = maxProxyRequests, maxProxyRequests

	over := full
	over.Counts.Refused++

	for name, tt := range map[string]struct {
		kind PhaseKind
		logs []ProxyLog
		want error
	}{
		"no proxy log":             {PhaseApply, nil, nil},
		"a count at the limit":     {PhaseApply, []ProxyLog{full, full}, nil},
		"a count above the limit":  {PhaseApply, []ProxyLog{full, over}, ErrInvalid},
		"a log with no value":      {PhaseApply, []ProxyLog{empty}, ErrInvalid},
		"a plan phase":             {PhasePlan, []ProxyLog{full}, nil},
		"a deliver phase":          {PhaseDeliver, []ProxyLog{full}, nil},
		"an unknown kind":          {"other", []ProxyLog{full}, ErrInvalid},
		"a kind with a line break": {"plan\rx", []ProxyLog{full}, ErrInvalid},
	} {
		var p Phase

		p.Kind, p.ProxyLogs = tt.kind, tt.logs

		if err := CheckStoredProxyLogs(&p); !errors.Is(err, tt.want) {
			t.Errorf("%s: CheckStoredProxyLogs = %v, want %v", name, err, tt.want)
		}
	}
}

// TestCountProxyRecordsStopsAtTheLimit checks that no addition passes the limit
// or overflows, and that a refused addition changes nothing.
func TestCountProxyRecordsStopsAtTheLimit(t *testing.T) {
	t.Parallel()

	for name, n := range map[string]proxyrecord.RecordCounts{
		"one more than the limit": {Allowed: 1, Refused: 0},
		"the end of int64":        {Allowed: 0, Refused: math.MaxInt64},
		"a negative count":        {Allowed: -1, Refused: 0},
	} {
		var (
			j Job
			l ProxyLog
		)

		l.Token, l.Counts.Allowed, l.Counts.Refused = 1, maxProxyRequests, 1
		j.Phases = make([]Phase, 1)
		j.Phases[0].ProxyLogs = []ProxyLog{l}

		err := CountProxyRecords(&j, StepKey{Phase: 0, Name: ProxyLogStep, Token: 1, LateAt: time.Time{}}, n)
		if got := j.Phases[0].ProxyLogs[0].Counts; !errors.Is(err, ErrInvalid) || got != l.Counts {
			t.Errorf("%s: CountProxyRecords = %v with %+v, want ErrInvalid and no change", name, err, got)
		}
	}
}

// proxyOpens is a record store that counts the opens of a proxy log.
type proxyOpens struct {
	RecordStore

	opens int
}

func (s *proxyOpens) OpenProxyLog(context.Context, PhaseClaim, ProxyLogOpen) error {
	s.opens++

	return nil
}

// TestOpenProxyLogStopsBeforeTheStore checks the guards of the recorder alone.
// An apply phase opens no proxy log without its apply claim, and a hostile
// session reads no job. The store checks the session too, so its fake counts
// the calls that must not come.
//
// Guards under test: validate and requireApplyClaim in OpenProxyLog.
func TestOpenProxyLogStopsBeforeTheStore(t *testing.T) {
	t.Parallel()

	good := ProxyLogOpen{Session: "rps-1", RulesDigest: strings.Repeat("ab", 32)}
	bad := ProxyLogOpen{Session: "rps\n1", RulesDigest: good.RulesDigest}

	for name, tt := range map[string]struct {
		open  ProxyLogOpen
		want  error
		reads int
	}{
		"no apply claim":    {good, ErrApplyClaimRequired, 1},
		"a hostile session": {bad, ErrInvalid, 0},
	} {
		// The denial reads the job again for its audit entry, so the reads are
		// at least the number of the case.
		jobs := &chunkJobs{Store: nil, job: applyJob(t), err: nil, reads: 0}
		store := &proxyOpens{RecordStore: nil, opens: 0}
		r := &DurableRecorder{
			store:       store,
			jobs:        jobs,
			blobs:       nil,
			sealer:      nil,
			namespaces:  nil,
			applyGate:   denyGate{err: ErrApplyClaimRequired},
			denialAudit: nil,
			retention:   history.RetentionSettings{Plan: 0, JobLog: 0},
			now:         time.Now,
			log:         slog.New(slog.DiscardHandler),
		}

		var c PhaseClaim

		c.Job, c.Fence.Namespace = "job-1", "acme"

		if err := r.OpenProxyLog(t.Context(), c, tt.open); !errors.Is(err, tt.want) {
			t.Errorf("%s: OpenProxyLog = %v; want %v", name, err, tt.want)
		}

		if store.opens != 0 || jobs.reads < tt.reads || (tt.reads == 0 && jobs.reads != 0) {
			t.Errorf("%s: %d opens and %d job reads; want 0 and %d", name, store.opens, jobs.reads, tt.reads)
		}
	}
}

// TestCreateLogRecordNeedsAnOpenStep checks the guard alone: PlanChunk refuses
// the step before in each write of the store.
//
// Guard under test: openLogOf in CreateLogRecord.
func TestCreateLogRecordNeedsAnOpenStep(t *testing.T) {
	t.Parallel()

	at := time.Date(2026, time.December, 21, 10, 0, 0, 0, time.UTC)

	var closed, log LogRef
	closed.ID, closed.ClosedAt, log.ID = "jlv-1", at, "jlv-2"

	for name, tt := range map[string]struct {
		phase int
		ended time.Time
		log   *LogRef
	}{
		"a step that ended": {0, at, nil},
		"a closed log":      {0, time.Time{}, &closed},
		"no such phase":     {1, time.Time{}, nil},
	} {
		var step StepRecord
		step.Name, step.Token, step.FinishedAt, step.Log = "init", 1, tt.ended, tt.log

		var j Job
		j.Phases = make([]Phase, 1)
		j.Phases[0].Steps = []StepRecord{step}

		err := CreateLogRecord(&j, StepKey{Phase: tt.phase, Name: "init", Token: 1, LateAt: time.Time{}}, &log)
		if !errors.Is(err, ErrInvalid) || j.Phases[0].Steps[0].Log != tt.log {
			t.Errorf("%s: CreateLogRecord = %v; want ErrInvalid and no other log", name, err)
		}
	}
}

// proxyMarks counts the marks that reach the store.
type proxyMarks struct {
	RecordStore

	marks int
}

func (s *proxyMarks) MarkProxyLog(context.Context, PhaseClaim, string, ProxyLogMark) error {
	s.marks++

	return nil
}

// lateRecorder returns a recorder with the apply gate that denies, and the claim 3 of
// the job that jobs has.
func lateRecorder(store RecordStore, jobs Store) (*DurableRecorder, PhaseClaim) {
	var c PhaseClaim

	c.Job, c.Fence.Namespace, c.Claim.Token = "job-1", "acme", 3

	return &DurableRecorder{
		store: store, jobs: jobs, blobs: nil, sealer: nil, namespaces: nil,
		applyGate: denyGate{err: ErrApplyClaimRequired}, denialAudit: nil,
		retention: history.RetentionSettings{Plan: 0, JobLog: 0}, now: time.Now, log: slog.New(slog.DiscardHandler),
	}, c
}

// TestMarkProxyLogStopsBeforeTheStore sends the mark of another session. The store checks
// the session too, so its fake counts the calls that must not come.
//
// Guard under test: checkProxySession in MarkProxyLog.
func TestMarkProxyLogStopsBeforeTheStore(t *testing.T) {
	t.Parallel()

	var l ProxyLog

	l.Session, l.Token = "rps-1", 3
	j := applyJob(t)
	j.Phases[0].ProxyLogs = []ProxyLog{l}

	for session, want := range map[string]error{"rps-1": nil, "rps-2": ErrInvalid, "": ErrInvalid} {
		store := &proxyMarks{RecordStore: nil, marks: 0}
		r, c := lateRecorder(store, &chunkJobs{Store: nil, job: j, err: nil, reads: 0})

		err := r.MarkProxyLog(t.Context(), c, session, ProxyLogMark{Batches: 0, Missing: 0})
		if !errors.Is(err, want) || (store.marks == 1) != (want == nil) {
			t.Errorf("session %q: MarkProxyLog = %v with %d marks, want %v", session, err, store.marks, want)
		}
	}
}

// TestLateRecordsNeedNoApplyClaim checks that only the records of a phase that ended skip
// the apply claim, which ended with the phase.
//
// Guard under test: LateAt in storeChunkOf.
func TestLateRecordsNeedNoApplyClaim(t *testing.T) {
	t.Parallel()

	end := time.Date(2026, time.December, 21, 10, 0, 0, 0, time.UTC)

	for name, tt := range map[string]struct {
		ended time.Time
		step  string
		want  error
	}{
		"the phase ended":            {end, ProxyLogStep, errInjectedReserve},
		"the phase runs":             {time.Time{}, ProxyLogStep, ErrApplyClaimRequired},
		"a step log after the phase": {end, "apply", ErrApplyClaimRequired},
	} {
		var l ProxyLog

		l.Session, l.Token, l.EndedAt, l.EndedPhase = "rps-1", 3, tt.ended, !tt.ended.IsZero()
		j := applyJob(t)
		j.Phases[0].ProxyLogs = []ProxyLog{l}

		store := &chunkReserves{RecordStore: nil, reserves: 0}
		r, c := lateRecorder(store, &chunkJobs{Store: nil, job: j, err: nil, reads: 0})

		read, err := readAppend(&chunkAppend{
			step: tt.step, seq: 1, chunk: strings.NewReader("x"), caps: nil,
			counts: proxyrecord.RecordCounts{Allowed: 0, Refused: 0}, newest: time.Time{},
		})
		if err != nil {
			t.Fatal(err)
		}

		if err = r.storeChunkOf(t.Context(), c, &j, read); !errors.Is(err, tt.want) {
			t.Errorf("%s: storeChunkOf = %v, want %v", name, err, tt.want)
		}
	}
}
