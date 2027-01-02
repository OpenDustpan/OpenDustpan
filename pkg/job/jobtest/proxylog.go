package jobtest

import (
	"errors"
	"io"
	"slices"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/history"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/jobproxy"
	"opendustpan.org/opendustpan/pkg/jobproxy/proxyrecord"
)

// Values of the cases of the proxy log.
const (
	sessionOne = "rps-one"
	sessionTwo = "rps-two"
	// proxyHost is the host of the records. No blob may show it.
	proxyHost = "registry.example.com"
	// proxyChunks and proxyBytes are limits that a case does not reach.
	proxyChunks = 100
	proxyBytes  = 1 << 20
	proxyStatus = 200
	// proxyDigest is a valid digest of proxy rules, and otherDigest is another
	// one.
	proxyDigest = "abababababababababababababababababababababababababababababababab"
	otherDigest = "cdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcd"
	// longSession is one byte above the limit of a session ID.
	longSession = 129
	// proxyUnit is the unit of the cases with one job, and stopMessage is the
	// message of a phase that failed.
	proxyUnit   = "proxied"
	stopMessage = "the proxied phase stopped"
	// proxyReason is the reason of the audit entry of a phase.
	proxyReason = "proxy-phase-ended"
)

// proxyLogCases returns the cases of job.ProxyRecorder and of the audit entry
// of a phase with a job proxy.
func proxyLogCases() []recorderCase {
	return []recorderCase{
		{"proxy log: an open repeats, and another session or digest is ErrConflict", testProxyOpen},
		{"proxy log: an open with a value that is not valid is ErrInvalid", testProxyOpenInvalid},
		{"proxy log: the records read back in order and the counts add up", testProxyAppend},
		{"proxy log: a repeated batch counts once, and other records are ErrConflict", testProxyRepeat},
		{"proxy log: a wrong number, an empty batch and another session are ErrInvalid", testProxyInvalid},
		{"proxy log: a batch above a limit is a LogCapError and keeps nothing", testProxyCaps},
		{"proxy log: a replaced claim appends nothing", testProxyAppendLost},
		{"proxy log: the blobs show no host", testProxySealed},
		{"proxy log: a step log cannot write to it", testProxyNotAStep},
		{"proxy log: each way a phase ends writes one entry", testProxyEntry},
		{"proxy log: a phase with no job proxy writes no entry", testProxyNoEntry},
		{"proxy log: a takeover keeps the counts of both claims for one entry", testProxyTakeover},
		{"proxy log: only the end of the retention period may redact it", testProxyRedactionRule},
	}
}

// proxyOpen returns a valid open of the session.
func proxyOpen(session string) job.ProxyLogOpen {
	return job.ProxyLogOpen{Session: session, RulesDigest: proxyDigest}
}

// proxyBatch returns a batch with one record for each part. The IDs start at
// 1.
func proxyBatch(t *testing.T, parts ...proxyrecord.RecordPart) proxyrecord.RecordBatch {
	t.Helper()

	return proxyBatchOf(t, job.OperationPlan, parts...)
}

// proxyBatchOf is proxyBatch for the operation op.
func proxyBatchOf(t *testing.T, op job.Operation, parts ...proxyrecord.RecordPart) proxyrecord.RecordBatch {
	t.Helper()

	records := make([]proxyrecord.Record, 0, len(parts))

	for i, p := range parts {
		reason, status := proxyrecord.RecordReasonNone, 0

		switch p {
		case proxyrecord.PartStart:
		case proxyrecord.PartEnd:
			status = proxyStatus
		case proxyrecord.PartRefused:
			reason = proxyrecord.RecordReasonNoRuleMatched
		default:
			t.Fatalf("unknown part %q", p)
		}

		records = append(records, proxyrecord.Record{
			ID:   int64(i) + 1,
			Part: p,
			Time: time.Date(2026, 12, 21, 10, 0, i, 0, time.UTC),
			Operation: proxyrecord.Operation(
				op,
			),
			Mode:   proxyrecord.Mode(jobproxy.ModeInspect),
			Method: "GET",
			Host:   proxyHost,
			Path:   "/v1/items",
			Rule:   "registry",
			Reason: reason,
			Status: status,
			Bytes:  0,
		})
	}

	b, err := proxyrecord.NewRecordBatch(records)
	if err != nil {
		t.Fatalf("NewRecordBatch = %v", err)
	}

	return b
}

// appendProxy appends the batch b with the number seq for the session one.
func appendProxy(t *testing.T, h RecorderHarness, a *job.Assignment, seq int, b proxyrecord.RecordBatch) error {
	t.Helper()

	return h.Proxy.AppendProxyRecords(t.Context(), a.Claim, job.ProxyAppend{
		Session: sessionOne, Seq: seq, Batch: b, MaxChunks: proxyChunks, MaxBytes: proxyBytes,
	})
}

// openedProxy claims a plan phase and opens its proxy log.
func openedProxy(t *testing.T, h RecorderHarness, f fixture) *job.Assignment {
	t.Helper()

	a := openPlan(t, h, f, proxyUnit)
	mustOpenProxy(t, h, a, sessionOne)

	return a
}

func mustOpenProxy(t *testing.T, h RecorderHarness, a *job.Assignment, session string) {
	t.Helper()

	if err := h.Proxy.OpenProxyLog(t.Context(), a.Claim, proxyOpen(session)); err != nil {
		t.Fatalf("OpenProxyLog = %v", err)
	}
}

func mustAppendProxy(t *testing.T, h RecorderHarness, a *job.Assignment, seq int, b proxyrecord.RecordBatch) {
	t.Helper()

	if err := appendProxy(t, h, a, seq, b); err != nil {
		t.Fatalf("AppendProxyRecords(%d) = %v", seq, err)
	}
}

// proxyLogsOf returns the proxy logs of the phase of a.
func proxyLogsOf(t *testing.T, h RecorderHarness, a *job.Assignment) []job.ProxyLog {
	t.Helper()

	return jobOf(t, h.Harness, a.Claim.Job).Phases[a.Claim.Phase].ProxyLogs
}

// proxyEntries returns the audit entries of the proxy logs of the job.
func proxyEntries(t *testing.T, h RecorderHarness, f fixture, id job.ID) []audit.Entry {
	t.Helper()

	all, err := h.Domain.AuditEntries(t.Context(), f.fence.Namespace)
	if err != nil {
		t.Fatalf("AuditEntries = %v", err)
	}

	return slices.DeleteFunc(slices.Clone(all), func(e audit.Entry) bool {
		return e.Reason != proxyReason || e.JobID != string(id)
	})
}

// changeOf returns the new value of the change key of e.
func changeOf(e *audit.Entry, key string) string {
	for _, c := range e.Changes {
		if c.Key == key {
			return c.New
		}
	}

	return ""
}

func testProxyOpen(t *testing.T, h RecorderHarness) {
	t.Helper()

	a := openedProxy(t, h, setUp(t, h.Harness))
	version := versionOf(t, h, a)

	mustOpenProxy(t, h, a, sessionOne)

	if got := versionOf(t, h, a); got != version {
		t.Fatalf("a repeated open moved the job from version %d to %d", version, got)
	}

	digest := proxyOpen(sessionOne)
	digest.RulesDigest = otherDigest

	for name, o := range map[string]job.ProxyLogOpen{"another session": proxyOpen(sessionTwo), "another digest": digest} {
		if err := h.Proxy.OpenProxyLog(t.Context(), a.Claim, o); !errors.Is(err, job.ErrConflict) {
			t.Errorf("open with %s = %v; want ErrConflict", name, err)
		}
	}

	logs := proxyLogsOf(t, h, a)
	if len(logs) != 1 || logs[0].Session != sessionOne || logs[0].Token != a.Claim.Claim.Token ||
		logs[0].Owner != a.Claim.Claim.Owner || logs[0].OpenedAt.IsZero() || !logs[0].EndedAt.IsZero() {
		t.Fatalf("proxy logs = %+v; want one open log of the claim", logs)
	}
}

func testProxyOpenInvalid(t *testing.T, h RecorderHarness) {
	t.Helper()

	a := openPlan(t, h, setUp(t, h.Harness), proxyUnit)
	digest := proxyOpen("").RulesDigest

	for name, o := range map[string]job.ProxyLogOpen{
		"no session":             {Session: "", RulesDigest: digest},
		"a long session":         {Session: strings.Repeat("a", longSession), RulesDigest: digest},
		"a session with a line":  {Session: "a\nb", RulesDigest: digest},
		"no digest":              {Session: sessionOne, RulesDigest: ""},
		"a digest with no hash":  {Session: sessionOne, RulesDigest: strings.Replace(digest, "a", "z", 1)},
		"a digest in upper case": {Session: sessionOne, RulesDigest: strings.ToUpper(digest)},
	} {
		if err := h.Proxy.OpenProxyLog(t.Context(), a.Claim, o); !errors.Is(err, job.ErrInvalid) {
			t.Errorf("open with %s = %v; want ErrInvalid", name, err)
		}

		// The store refuses the value too, with no help from the recorder.
		if err := h.Records.OpenProxyLog(t.Context(), a.Claim, o); !errors.Is(err, job.ErrInvalid) {
			t.Errorf("open of the store with %s = %v; want ErrInvalid", name, err)
		}
	}

	if logs := proxyLogsOf(t, h, a); len(logs) != 0 {
		t.Fatalf("proxy logs = %+v; want none", logs)
	}
}

func testProxyAppend(t *testing.T, h RecorderHarness) {
	t.Helper()

	a := openedProxy(t, h, setUp(t, h.Harness))
	first := proxyBatch(t, proxyrecord.PartStart, proxyrecord.PartRefused)
	second := proxyBatch(t, proxyrecord.PartEnd, proxyrecord.PartStart)

	mustAppendProxy(t, h, a, 0, first)
	mustAppendProxy(t, h, a, 1, second)

	logs := proxyLogsOf(t, h, a)
	if len(logs) != 1 || logs[0].Counts != (proxyrecord.RecordCounts{Allowed: chunksPair, Refused: 1}) ||
		logs[0].Log == nil ||
		logs[0].Log.Chunks != chunksPair ||
		!logs[0].Log.ExpiresAt.Equal(history.ExpiresAt(logs[0].Log.CreatedAt, h.Retention.JobLog)) {
		t.Fatalf("proxy logs = %+v; want 2 chunks, 2 allowed, 1 refused and the retention of job logs", logs)
	}

	want := linesOf(t, first) + linesOf(t, second)

	if got, err := readLog(t, h, logs[0].Log.ID); err != nil || string(got) != want {
		t.Fatalf("read of the open log = %q, %v; want %q", got, err, want)
	}

	endSteps(t, h.Harness, a)

	err := h.Claimer.Finish(
		t.Context(),
		a.Claim,
		job.Outcome{LeaseLost: false, Succeeded: true, Message: "", ResourcesLeft: nil, UnstoredState: nil},
	)
	if err != nil {
		t.Fatalf("Finish = %v", err)
	}

	if got, err := readLog(t, h, logs[0].Log.ID); err != nil || string(got) != want {
		t.Fatalf("read after the end of the phase = %q, %v; want %q", got, err, want)
	}
}

// linesOf returns the stored form of b.
func linesOf(t *testing.T, b proxyrecord.RecordBatch) string {
	t.Helper()

	return string(b.Lines())
}

func testProxyRepeat(t *testing.T, h RecorderHarness) {
	t.Helper()

	a := openedProxy(t, h, setUp(t, h.Harness))
	b := proxyBatch(t, proxyrecord.PartStart)

	mustAppendProxy(t, h, a, 0, b)
	mustAppendProxy(t, h, a, 0, b)

	err := appendProxy(t, h, a, 0, proxyBatch(t, proxyrecord.PartRefused))
	if !errors.Is(err, job.ErrConflict) {
		t.Fatalf("the number 0 with other records = %v; want ErrConflict", err)
	}

	if logs := proxyLogsOf(t, h, a); logs[0].Counts != (proxyrecord.RecordCounts{Allowed: 1, Refused: 0}) {
		t.Fatalf("counts = %+v; want 1 allowed", logs[0].Counts)
	}
}

func testProxyInvalid(t *testing.T, h RecorderHarness) {
	t.Helper()

	f := setUp(t, h.Harness)
	a := openedProxy(t, h, f)
	b := proxyBatch(t, proxyrecord.PartStart)

	for name, p := range map[string]job.ProxyAppend{
		"a number that is not the next one": {Session: sessionOne, Seq: 1, Batch: b, MaxChunks: proxyChunks, MaxBytes: proxyBytes},
		"a negative number":                 {Session: sessionOne, Seq: -1, Batch: b, MaxChunks: proxyChunks, MaxBytes: proxyBytes},
		"a number above the limit": {
			Session: sessionOne, Seq: job.MaxLogChunks, Batch: b, MaxChunks: proxyChunks, MaxBytes: proxyBytes,
		},
		"an empty batch": {Session: sessionOne, Seq: 0, Batch: proxyrecord.RecordBatch{}, MaxChunks: proxyChunks, MaxBytes: proxyBytes},
		"records of another operation": {
			Session: sessionOne, Seq: 0, Batch: proxyBatchOf(t, job.OperationApply, proxyrecord.PartStart), MaxChunks: proxyChunks,
			MaxBytes: proxyBytes,
		},
		"another session": {Session: sessionTwo, Seq: 0, Batch: b, MaxChunks: proxyChunks, MaxBytes: proxyBytes},
	} {
		if err := h.Proxy.AppendProxyRecords(t.Context(), a.Claim, p); !errors.Is(err, job.ErrInvalid) {
			t.Errorf("append with %s = %v; want ErrInvalid", name, err)
		}
	}

	none := openPlan(t, h, f, "unit-1")
	if err := appendProxy(t, h, none, 0, b); !errors.Is(err, job.ErrInvalid) {
		t.Errorf("append with no open proxy log = %v; want ErrInvalid", err)
	}

	if logs := proxyLogsOf(t, h, a); logs[0].Log != nil {
		t.Fatalf("log after the refusals = %+v; want none", logs[0].Log)
	}
}

func testProxyCaps(t *testing.T, h RecorderHarness) {
	t.Helper()

	a := openedProxy(t, h, setUp(t, h.Harness))
	b := proxyBatch(t, proxyrecord.PartStart)
	size := int64(len(linesOf(t, b)))

	mustAppendProxy(t, h, a, 0, b)

	err := h.Proxy.AppendProxyRecords(t.Context(), a.Claim, job.ProxyAppend{
		Session: sessionOne, Seq: 1, Batch: b, MaxChunks: 1, MaxBytes: proxyBytes,
	})
	wantCap(t, "a batch above the chunk limit", err, job.LogCapStepChunks)

	err = h.Proxy.AppendProxyRecords(t.Context(), a.Claim, job.ProxyAppend{
		Session: sessionOne, Seq: 1, Batch: b, MaxChunks: proxyChunks, MaxBytes: 2*size - 1,
	})
	wantCap(t, "a batch above the byte limit", err, job.LogCapStepBytes)

	if logs := proxyLogsOf(t, h, a); logs[0].Counts.Allowed != 1 || logs[0].Log.Chunks != 1 {
		t.Fatalf("proxy log after the refusals = %+v; want 1 request in 1 chunk", logs[0])
	}
}

func testProxyAppendLost(t *testing.T, h RecorderHarness) {
	t.Helper()

	f := setUp(t, h.Harness)
	pair := proxyTakenOver(t, h, f)
	first, second := pair.first, pair.second
	b := proxyBatch(t, proxyrecord.PartStart)

	if err := appendProxy(t, h, first, 1, b); !errors.Is(err, job.ErrClaimLost) {
		t.Errorf("append by the replaced claim = %v; want ErrClaimLost", err)
	}

	// The new claim has no proxy log yet, and the session of the replaced claim
	// is not its session.
	if err := appendProxy(t, h, second, 0, b); !errors.Is(err, job.ErrInvalid) {
		t.Errorf("append with the session of the replaced claim = %v; want ErrInvalid", err)
	}
}

// takenPair holds the claim that a takeover replaced and the new claim.
type takenPair struct {
	first, second *job.Assignment
}

// proxyTakenOver opens the proxy log of a claim, appends one batch with one allowed
// request, and lets a second claim take the phase over.
func proxyTakenOver(t *testing.T, h RecorderHarness, f fixture) takenPair {
	t.Helper()

	j := dispatched(t, h.Harness, f, plannedJob{unit: proxyUnit, op: job.OperationPlan, steps: nil})
	first := claimOf(t, h.Harness, runnerOne, longRenew, runnerKind(&j))

	mustOpenProxy(t, h, first, sessionOne)
	mustAppendProxy(t, h, first, 0, proxyBatch(t, proxyrecord.PartStart))
	lapse(t, h.Harness, first)

	second, err := claimAgainOf(t, h.Harness, runnerTwo, runnerKind(&j))
	if err != nil {
		t.Fatalf("takeover = %v", err)
	}

	return takenPair{first: first, second: second}
}

func testProxySealed(t *testing.T, h RecorderHarness) {
	t.Helper()

	f := setUp(t, h.Harness)
	a := openedProxy(t, h, f)
	mustAppendProxy(t, h, a, 0, proxyBatch(t, proxyrecord.PartStart))

	blobs := blobsUnder(t, h, f.fence.Namespace)
	if len(blobs) != 1 {
		t.Fatalf("%d blobs; want 1", len(blobs))
	}

	rc, err := h.Blobs.Get(t.Context(), blobs[0].Key)
	if err != nil {
		t.Fatalf("read blob = %v", err)
	}

	raw, err := io.ReadAll(rc)
	if closeErr := rc.Close(); err != nil || closeErr != nil {
		t.Fatalf("read blob = %v, %v", err, closeErr)
	}

	if strings.Contains(string(raw), proxyHost) || strings.Contains(string(raw), "/v1/items") {
		t.Fatal("the blob shows the host or the path of a request")
	}
}

func testProxyNotAStep(t *testing.T, h RecorderHarness) {
	t.Helper()

	a := openedProxy(t, h, setUp(t, h.Harness))

	err := h.Recorder.AppendLog(t.Context(), a.Claim, job.ProxyLogStep, 0, strings.NewReader("not a record\n"))
	if !errors.Is(err, job.ErrInvalid) {
		t.Fatalf("AppendLog to the proxy log = %v; want ErrInvalid", err)
	}

	if err = h.Recorder.BeginStep(t.Context(), a.Claim, job.ProxyLogStep); !errors.Is(err, job.ErrInvalid) {
		t.Fatalf("BeginStep with the name of the proxy log = %v; want ErrInvalid", err)
	}

	if logs := proxyLogsOf(t, h, a); logs[0].Log != nil {
		t.Fatalf("proxy log = %+v; want no chunk", logs[0])
	}
}

func finishProxyEntry(t *testing.T, h RecorderHarness, outcome job.Outcome) func(a *job.Assignment) error {
	t.Helper()

	return func(a *job.Assignment) error {
		if outcome.Succeeded {
			endSteps(t, h.Harness, a)
		}

		return h.Claimer.Finish(t.Context(), a.Claim, outcome)
	}
}

func testProxyEntry(t *testing.T, h RecorderHarness) {
	t.Helper()

	f := setUp(t, h.Harness)

	for i, tc := range []struct {
		name string
		op   job.Operation
		end  func(a *job.Assignment) error
	}{
		{"the last phase done", job.OperationPlan, finishProxyEntry(t, h, job.Outcome{LeaseLost: false, Succeeded: true, Message: stopMessage, ResourcesLeft: nil, UnstoredState: nil})},
		{"a phase before another one", job.OperationApply, finishProxyEntry(t, h, job.Outcome{LeaseLost: false, Succeeded: true, Message: stopMessage, ResourcesLeft: nil, UnstoredState: nil})},
		{"a phase that failed", job.OperationPlan, finishProxyEntry(t, h, job.Outcome{LeaseLost: false, Succeeded: false, Message: stopMessage, ResourcesLeft: nil, UnstoredState: nil})},
		{"a phase that a cancel stopped", job.OperationPlan, func(a *job.Assignment) error {
			cancelJob(t, h.Harness, f, a.Claim.Job)

			return h.Claimer.Release(t.Context(), a.Claim, job.ReleaseGiveBack)
		}},
		{"a phase whose claim expired during a cancel", job.OperationPlan, func(a *job.Assignment) error {
			shorten(t, h.Harness, a)
			cancelJob(t, h.Harness, f, a.Claim.Job)
			expired(t, a.Claim)

			j := jobOf(t, h.Harness, a.Claim.Job)
			noWork(t, h.Harness, runnerTwo, runnerKind(&j), "after the claim expired during a cancel")

			return nil
		}},
		{"a phase of a blocked job", job.OperationPlan, func(a *job.Assignment) error {
			return blockJob(t, h.Harness, f, a.Claim.Job, runnerOne)
		}},
	} {
		j := dispatched(t, h.Harness, f, plannedJob{unit: unitName(i), op: tc.op, steps: nil})
		a := claimOf(t, h.Harness, runnerOne, time.Minute, runnerKind(&j))

		mustOpenProxy(t, h, a, sessionOne)
		mustAppendProxy(
			t,
			h,
			a,
			0,
			proxyBatchOf(t, tc.op, proxyrecord.PartStart, proxyrecord.PartRefused, proxyrecord.PartRefused),
		)

		if got := proxyEntries(t, h, f, j.ID); len(got) != 0 {
			t.Errorf("%s: %d entries before the end; want none", tc.name, len(got))
		}

		if err := tc.end(a); err != nil {
			t.Fatalf("%s = %v", tc.name, err)
		}

		checkProxyEntry(t, h, f, a, tc.name)
	}
}

func testProxyEntryStalePlan(t *testing.T, h RecorderHarness) {
	t.Helper()

	f := setUp(t, h.Harness)
	writeState(t, h.Harness, f, false)

	a := openPlan(t, h, f, "")
	mustOpenProxy(t, h, a, sessionOne)
	mustAppendProxy(t, h, a, 0, proxyBatch(t, proxyrecord.PartStart, proxyrecord.PartRefused, proxyrecord.PartRefused))
	writeState(t, h.Harness, f, false)

	if _, err := h.Recorder.PutPlan(t.Context(), a.Claim, planParts("a", "b")); !errors.Is(err, job.ErrPlanStale) {
		t.Fatalf("PutPlan after a state write = %v; want ErrPlanStale", err)
	}

	checkProxyEntry(t, h, f, a, "a phase with a stale plan")
}

// checkProxyEntry checks the entry of the phase of a, which had 1 allowed and 2
// refused requests.
func checkProxyEntry(t *testing.T, h RecorderHarness, f fixture, a *job.Assignment, name string) {
	t.Helper()

	got := proxyEntries(t, h, f, a.Claim.Job)
	if len(got) != 1 {
		t.Fatalf("%s: %d entries; want 1", name, len(got))
	}

	e := &got[0]
	if e.Action != string(job.ActionRunnerClaim) || e.Subject != history.ServerSubject ||
		e.Outcome != audit.OutcomeSuccess || changeOf(e, "allowed") != "1" || changeOf(e, "refused") != "2" ||
		changeOf(e, "sessions") != "1" || changeOf(e, "rulesDigest") != "sha256:"+proxyOpen("").RulesDigest {
		t.Errorf("%s: entry = %+v; want 1 allowed, 2 refused and the digest", name, *e)
	}

	logs := proxyLogsOf(t, h, a)
	if logs[0].EndedAt.IsZero() || logs[0].Log.ClosedAt.IsZero() {
		t.Errorf("%s: proxy log = %+v; want an ended log", name, logs[0])
	}
}

func testProxyNoEntry(t *testing.T, h RecorderHarness) {
	t.Helper()

	f := setUp(t, h.Harness)
	a := openPlan(t, h, f, proxyUnit)

	endSteps(t, h.Harness, a)

	err := h.Claimer.Finish(
		t.Context(),
		a.Claim,
		job.Outcome{LeaseLost: false, Succeeded: true, Message: "", ResourcesLeft: nil, UnstoredState: nil},
	)
	if err != nil {
		t.Fatalf("Finish = %v", err)
	}

	if got := proxyEntries(t, h, f, a.Claim.Job); len(got) != 0 {
		t.Fatalf("entries = %+v; want none", got)
	}
}

func testProxyTakeover(t *testing.T, h RecorderHarness) {
	t.Helper()

	f := setUp(t, h.Harness)
	pair := proxyTakenOver(t, h, f)
	first, second := pair.first, pair.second

	if got := proxyEntries(t, h, f, first.Claim.Job); len(got) != 0 {
		t.Fatalf("%d entries after a takeover; want none before the end", len(got))
	}

	mustOpenProxy(t, h, second, sessionTwo)

	err := h.Proxy.AppendProxyRecords(t.Context(), second.Claim, job.ProxyAppend{
		Session: sessionTwo, Seq: 0, Batch: proxyBatch(t, proxyrecord.PartStart, proxyrecord.PartRefused),
		MaxChunks: proxyChunks, MaxBytes: proxyBytes,
	})
	if err != nil {
		t.Fatalf("append by the new claim = %v", err)
	}

	const missing = 3

	mark := job.ProxyLogMark{Batches: 1, Missing: missing}
	if err = h.Proxy.MarkProxyLog(t.Context(), second.Claim, sessionTwo, mark); err != nil {
		t.Fatalf("mark by the new claim = %v", err)
	}

	endSteps(t, h.Harness, second)

	err = h.Claimer.Finish(
		t.Context(),
		second.Claim,
		job.Outcome{LeaseLost: false, Succeeded: true, Message: "", ResourcesLeft: nil, UnstoredState: nil},
	)
	if err != nil {
		t.Fatalf("Finish = %v", err)
	}

	got := proxyEntries(t, h, f, first.Claim.Job)
	if len(got) != 1 || changeOf(&got[0], "allowed") != "2" || changeOf(&got[0], "refused") != "1" ||
		changeOf(&got[0], "sessions") != "2" || changeOf(&got[0], "lastSession") != sessionTwo ||
		changeOf(&got[0], "missing") != "3" {
		t.Fatalf("entries = %+v; want one with 2 allowed, 1 refused, 2 sessions and 3 missing", got)
	}
}

// testProxyReplan runs a plan phase with a proxy log two times. The replan keeps the
// ended log of the first run, and each run has an entry with its own counts only. The
// claim of the first run opens no log. Its late records go to its own log, and it writes
// nothing after the end of the second run.
func testProxyReplan(t *testing.T, h RecorderHarness) {
	t.Helper()

	f := setUp(t, h.Harness)
	writeState(t, h.Harness, f, false)

	steps := changeSteps()
	steps[0].Phase = job.PhasePlan

	j := dispatched(t, h.Harness, f, plannedJob{unit: "", op: job.OperationApply, steps: steps})
	first := planWithProxy(t, h, runnerOne, &j, proxyrecord.PartRefused)

	writeState(t, h.Harness, f, false)

	cur := jobOf(t, h.Harness, j.ID)
	replan := change(&cur, job.EventReplan)
	replan.Reason = staleReason

	back := apply(t, h.Harness, f, replan)
	if back.Phases[0].Operation != "" {
		t.Fatalf("operation after the replan = %q, want none", back.Phases[0].Operation)
	}

	const (
		beforeDispatchBatch = 1
		afterDispatchBatch  = 2
		afterSecondRunBatch = 3
	)

	late := proxyBatchOf(t, job.OperationApply, proxyrecord.PartRefused, proxyrecord.PartRefused)
	mustAppendProxy(t, h, first, beforeDispatchBatch, late)

	back = jobOf(t, h.Harness, j.ID)
	again := apply(t, h.Harness, f, dispatch(&back))
	mustAppendProxy(t, h, first, afterDispatchBatch, proxyBatchOf(t, job.OperationApply, proxyrecord.PartRefused))

	if err := h.Proxy.OpenProxyLog(t.Context(), first.Claim, proxyOpen(sessionTwo)); !errors.Is(err, job.ErrClaimLost) {
		t.Fatalf("open of the run before the replan = %v, want ErrClaimLost", err)
	}

	second := planWithProxy(t, h, runnerTwo, &again, proxyrecord.PartRefused, proxyrecord.PartRefused)

	// The log of the first run has the batches 0, 1 and 2.
	if err := appendProxy(t, h, first, afterSecondRunBatch, late); !errors.Is(err, job.ErrClaimLost) {
		t.Fatalf("append of the first run after the end of the second = %v, want ErrClaimLost", err)
	}

	logs := proxyLogsOf(t, h, second)
	if len(logs) != 2 || logs[0].Token != first.Claim.Claim.Token || logs[1].Token != second.Claim.Claim.Token ||
		logs[0].Counts.Refused != 4 || logs[1].Counts.Refused != 2 {
		t.Fatalf("proxy logs = %+v, want one of each run with its own counts", logs)
	}

	refused := make([]string, 0, len(logs))

	got := proxyEntries(t, h, f, j.ID)
	for i := range got {
		refused = append(refused, changeOf(&got[i], "refused"))
	}

	slices.Sort(refused)

	if !slices.Equal(refused, []string{"1", "2"}) {
		t.Fatalf("refused requests of the entries = %v, want 1 and 2", refused)
	}
}

// planWithProxy is planOnce with a proxy log of the session one that holds a record for
// each part.
func planWithProxy(
	t *testing.T, h RecorderHarness, owner string, j *job.Job, parts ...proxyrecord.RecordPart,
) *job.Assignment {
	t.Helper()

	a := claimOf(t, h.Harness, owner, longRenew, runnerKind(j))

	mustOpenProxy(t, h, a, sessionOne)
	mustAppendProxy(t, h, a, 0, proxyBatchOf(t, job.OperationApply, parts...))
	mustBegin(t, h, a, stepPrepare)
	mustEnd(t, h, a, stepPrepare, 0)
	putPlan(t, h, a)

	if err := h.Claimer.Finish(t.Context(), a.Claim, succeeded()); err != nil {
		t.Fatalf("Finish = %v", err)
	}

	return a
}

func testProxyRedactionRule(t *testing.T, h RecorderHarness) {
	t.Helper()

	a := openedProxy(t, h, setUp(t, h.Harness))
	mustAppendProxy(t, h, a, 0, proxyBatch(t, proxyrecord.PartStart))

	open := proxyLogsOf(t, h, a)[0].Log
	h.stored(t, job.LogItem(historyUnit(a), open.ID), open.ExpiresAt)

	err := job.CheckLogRedaction(open, job.StateRunning, true, history.CauseRetention)
	if !errors.Is(err, history.ErrInProgress) {
		t.Fatalf("redaction of an open proxy log = %v; want ErrInProgress", err)
	}

	endSteps(t, h.Harness, a)

	err = h.Claimer.Finish(
		t.Context(),
		a.Claim,
		job.Outcome{LeaseLost: false, Succeeded: true, Message: "", ResourcesLeft: nil, UnstoredState: nil},
	)
	if err != nil {
		t.Fatalf("Finish = %v", err)
	}

	ended := proxyLogsOf(t, h, a)[0].Log
	if err = job.CheckLogRedaction(ended, job.StateSucceeded, true, history.CauseRetention); err != nil {
		t.Fatalf("redaction at the end of the retention period = %v; want nil", err)
	}
}
