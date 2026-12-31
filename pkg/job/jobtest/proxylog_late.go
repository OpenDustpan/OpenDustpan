//nolint:exhaustruct_v5 // Optional fields keep their zero values.
package jobtest

import (
	"errors"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/jobproxy/proxyrecord"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// lateReason is the reason of the audit entry of a late write to a proxy log.
const lateReason = "proxy-records-late"

// missingRecords is the number of the missing records in the end marks of the cases.
const missingRecords = 3

// lateCases returns the cases of the writes to a proxy log after the end of its phase.
func lateCases() []recorderCase {
	return []recorderCase{
		{"late proxy log: the claim that ended the phase appends, with an entry for each batch", testLateAppend},
		{"late proxy log: the first batch can be late", testLateFirst},
		{"late proxy log: a request that started after the end is ErrLateRequest", testLateStarted},
		{"late proxy log: a refused first batch writes no item key blob", testLateFirstNoKeyBlob},
		{"late proxy log: a first batch of a stale claim writes no item key blob", testLateStaleNoKeyBlob},
		{"late proxy log: another session and another owner are refused", testLateOther},
		{"late proxy log: a replaced claim appends nothing after the end", testLateReplaced},
		{"late proxy log: a claim replaced by one with no log appends nothing", testLateReplacedNoLog},
		{"late proxy log: a step log takes nothing after the end", testLateStep},
		{"proxy log mark: no batch comes after it, and it repeats", testMark},
		{"proxy log mark: the claim opens no other log after it", testMarkOpen},
		{"proxy log mark: a wrong number of batches or missing records is ErrInvalid", testMarkInvalid},
		{"proxy log mark: a late mark writes one entry", testMarkLate},
	}
}

// endedProxy opens a proxy log, appends one batch and ends the phase well.
func endedProxy(t *testing.T, h RecorderHarness, f fixture) *job.Assignment {
	t.Helper()

	a := openedProxy(t, h, f)
	mustAppendProxy(t, h, a, 0, proxyBatch(t, proxyrecord.PartStart))
	endPhase(t, h, a)

	return a
}

// endPhase ends the steps and the phase of a well.
func endPhase(t *testing.T, h RecorderHarness, a *job.Assignment) {
	t.Helper()

	endSteps(t, h.Harness, a)

	done := job.Outcome{LeaseLost: false, Succeeded: true, Message: "", ResourcesLeft: nil}
	if err := h.Claimer.Finish(t.Context(), a.Claim, done); err != nil {
		t.Fatalf("Finish = %v", err)
	}
}

// markProxy sets the end mark of the log of the session one.
func markProxy(t *testing.T, h RecorderHarness, a *job.Assignment, batches int, missing int64) error {
	t.Helper()

	return h.Proxy.MarkProxyLog(t.Context(), a.Claim, sessionOne, job.ProxyLogMark{Batches: batches, Missing: missing})
}

// lateEntries returns the number of the entries of late writes of the job of a, and the
// change key of the last one.
func lateEntries(t *testing.T, h RecorderHarness, f fixture, a *job.Assignment, key string) (int, string) {
	t.Helper()

	all, err := h.Domain.AuditEntries(t.Context(), f.fence.Namespace)
	if err != nil {
		t.Fatalf("AuditEntries = %v", err)
	}

	n, last := 0, ""

	for i := range all {
		if all[i].Reason == lateReason && all[i].JobID == string(a.Claim.Job) {
			n++
			last = changeOf(&all[i], key)
		}
	}

	return n, last
}

func testLateAppend(t *testing.T, h RecorderHarness) {
	t.Helper()

	f := setUp(t, h.Harness)
	a := endedProxy(t, h, f)
	late := proxyBatch(t, proxyrecord.PartStart, proxyrecord.PartRefused)

	mustAppendProxy(t, h, a, 1, late)
	// The sender repeats a batch when it lost the answer.
	mustAppendProxy(t, h, a, 1, late)

	got := proxyLogsOf(t, h, a)[0]
	if got.Counts.Allowed != 2 || got.Counts.Refused != 1 || got.Log == nil || got.Log.Chunks != 2 {
		t.Errorf("proxy log after a late batch = %+v; want 2 allowed, 1 refused and 2 chunks", got)
	}

	if n, allowed := lateEntries(t, h, f, a, "allowed"); n != 1 || allowed != "1" {
		t.Errorf("late entries = %d with allowed %q; want one with 1", n, allowed)
	}

	if n := len(proxyEntries(t, h, f, a.Claim.Job)); n != 1 {
		t.Errorf("entries of the end = %d; want 1", n)
	}
}

func testLateFirst(t *testing.T, h RecorderHarness) {
	t.Helper()

	f := setUp(t, h.Harness)
	a := openedProxy(t, h, f)
	endPhase(t, h, a)
	mustAppendProxy(t, h, a, 0, proxyBatch(t, proxyrecord.PartStart))

	got := proxyLogsOf(t, h, a)[0]
	if got.Log == nil || got.Log.Chunks != 1 || got.Log.ClosedAt.IsZero() {
		t.Errorf("proxy log with a late first batch = %+v; want 1 chunk in a closed log", got)
	}
}

func testLateStarted(t *testing.T, h RecorderHarness) {
	t.Helper()

	f := setUp(t, h.Harness)
	a := endedProxy(t, h, f)
	later := proxyLogsOf(t, h, a)[0].EndedAt.Add(time.Second)

	for _, tc := range []struct {
		part proxyrecord.RecordPart
		want error
	}{
		{proxyrecord.PartStart, job.ErrLateRequest},
		{proxyrecord.PartRefused, job.ErrLateRequest},
		// The call that ended the phase goes through the job proxy and ends later.
		{proxyrecord.PartEnd, nil},
	} {
		records := proxyBatch(t, tc.part).Records()
		records[0].Time = later

		b, err := proxyrecord.NewRecordBatch(records)
		if err != nil {
			t.Fatalf("NewRecordBatch = %v", err)
		}

		if err = appendProxy(t, h, a, 1, b); !errors.Is(err, tc.want) {
			t.Errorf("late batch with a part %q after the end = %v; want %v", tc.part, err, tc.want)
		}
	}

	// The recorder makes the check first, so this goes straight to the store.
	reserve := job.ChunkReserve{Seq: 1, SHA256: emptySHA256, Size: 0, Caps: nil, Newest: later}

	_, err := h.Records.ReserveLogChunk(t.Context(), a.Claim, job.ProxyLogStep, reserve, nil)
	if !errors.Is(err, job.ErrLateRequest) {
		t.Errorf("late reserve with a request after the end = %v; want ErrLateRequest", err)
	}
}

// testLateFirstNoKeyBlob sends a first batch that the store would refuse. The
// recorder refuses it before it writes an item key blob.
func testLateFirstNoKeyBlob(t *testing.T, h RecorderHarness) {
	t.Helper()

	f := setUp(t, h.Harness)
	a := openedProxy(t, h, f)
	endPhase(t, h, a)

	records := proxyBatch(t, proxyrecord.PartStart).Records()
	records[0].Time = proxyLogsOf(t, h, a)[0].EndedAt.Add(time.Second)

	b, err := proxyrecord.NewRecordBatch(records)
	if err != nil {
		t.Fatalf("NewRecordBatch = %v", err)
	}

	counted := &countingPuts{Store: h.Blobs, puts: atomic.Int64{}}

	err = recorderOver(t, h, h.Records, counted).AppendProxyRecords(t.Context(), a.Claim, job.ProxyAppend{
		Session: sessionOne, Seq: 0, Batch: b, MaxChunks: proxyChunks, MaxBytes: proxyBytes,
	})
	if n := counted.puts.Load(); !errors.Is(err, job.ErrLateRequest) || n != 0 {
		t.Errorf("late first batch = %v with %d key blobs; want ErrLateRequest and none", err, n)
	}
}

// testLateStaleNoKeyBlob sends a first batch after the end of the phase with a claim
// of another owner, a claim of another operation and a stale fence. The recorder
// refuses each before it writes an item key blob. That check is no guard, so the
// case also sends each claim directly to the store, which refuses it too.
func testLateStaleNoKeyBlob(t *testing.T, h RecorderHarness) {
	t.Helper()

	f := setUp(t, h.Harness)
	a := openedProxy(t, h, f)
	endPhase(t, h, a)

	later := proxyLogsOf(t, h, a)[0].EndedAt.Add(time.Second)
	records := proxyBatch(t, proxyrecord.PartStart).Records()
	records[0].Time = later

	afterEnd, err := proxyrecord.NewRecordBatch(records)
	if err != nil {
		t.Fatalf("NewRecordBatch = %v", err)
	}

	counted := &countingPuts{Store: h.Blobs, puts: atomic.Int64{}}
	rec := recorderOver(t, h, h.Records, counted)

	send := func(name string, c job.PhaseClaim, b proxyrecord.RecordBatch, newest time.Time, want error) {
		appendErr := rec.AppendProxyRecords(t.Context(), c, job.ProxyAppend{
			Session: sessionOne, Seq: 0, Batch: b, MaxChunks: proxyChunks, MaxBytes: proxyBytes,
		})
		if n := counted.puts.Load(); !errors.Is(appendErr, want) || n != 0 {
			t.Errorf("late first batch with %s = %v with %d key blobs; want %v and none", name, appendErr, n, want)
		}

		reserve := job.ChunkReserve{Seq: 0, SHA256: emptySHA256, Size: 0, Caps: nil, Newest: newest}

		_, reserveErr := h.Records.ReserveLogChunk(t.Context(), c, job.ProxyLogStep, reserve, nil)
		if !errors.Is(reserveErr, want) {
			t.Errorf("late reserve of the store with %s = %v; want %v", name, reserveErr, want)
		}
	}

	// A request after the end of the phase does not change the answer: the claim comes
	// before the records.
	refused := func(name string, c job.PhaseClaim, want error) {
		send(name, c, proxyBatch(t, proxyrecord.PartStart), time.Time{}, want)
		send(name+" and a request after the end", c, afterEnd, later, want)
	}

	owner, operation := a.Claim, a.Claim
	owner.Claim.Owner = runnerTwo
	operation.Claim.Operation = "op-other"

	refused("another owner", owner, job.ErrClaimLost)
	refused("another operation", operation, job.ErrClaimLost)

	if _, err = h.Domain.BumpFence(t.Context(), a.Claim.Fence); err != nil {
		t.Fatalf("BumpFence = %v", err)
	}

	refused("a stale fence", a.Claim, namespace.ErrFenced)

	if got := proxyLogsOf(t, h, a)[0]; got.Log != nil {
		t.Errorf("proxy log after the refused batches = %+v; want no log version", got)
	}
}

func testLateOther(t *testing.T, h RecorderHarness) {
	t.Helper()

	f := setUp(t, h.Harness)
	a := endedProxy(t, h, f)
	b := proxyBatch(t, proxyrecord.PartStart)

	err := h.Proxy.AppendProxyRecords(t.Context(), a.Claim, job.ProxyAppend{
		Session: sessionTwo, Seq: 1, Batch: b, MaxChunks: proxyChunks, MaxBytes: proxyBytes,
	})
	if !errors.Is(err, job.ErrInvalid) {
		t.Errorf("late batch of another session = %v; want ErrInvalid", err)
	}

	other := *a
	other.Claim.Claim.Owner = runnerTwo

	if err = appendProxy(t, h, &other, 1, b); !errors.Is(err, job.ErrClaimLost) {
		t.Errorf("late batch of another owner = %v; want ErrClaimLost", err)
	}

	other = *a
	other.Claim.Claim.Operation = "op-other"

	if err = appendProxy(t, h, &other, 1, b); !errors.Is(err, job.ErrClaimLost) {
		t.Errorf("late batch of another operation = %v; want ErrClaimLost", err)
	}

	if n, _ := lateEntries(t, h, f, a, ""); n != 0 {
		t.Errorf("late entries after refusals = %d; want none", n)
	}
}

func testLateReplaced(t *testing.T, h RecorderHarness) {
	t.Helper()

	f := setUp(t, h.Harness)
	pair := proxyTakenOver(t, h, f)
	mustOpenProxy(t, h, pair.second, sessionTwo)
	endPhase(t, h, pair.second)

	b := proxyBatch(t, proxyrecord.PartStart)
	if err := appendProxy(t, h, pair.first, 1, b); !errors.Is(err, job.ErrClaimLost) {
		t.Errorf("late batch of the replaced claim = %v; want ErrClaimLost", err)
	}

	if err := markProxy(t, h, pair.first, 1, 0); !errors.Is(err, job.ErrClaimLost) {
		t.Errorf("late mark of the replaced claim = %v; want ErrClaimLost", err)
	}
}

func testLateReplacedNoLog(t *testing.T, h RecorderHarness) {
	t.Helper()

	f := setUp(t, h.Harness)
	pair := proxyTakenOver(t, h, f)
	endPhase(t, h, pair.second)

	b := proxyBatch(t, proxyrecord.PartStart)
	if err := appendProxy(t, h, pair.first, 1, b); !errors.Is(err, job.ErrClaimLost) {
		t.Errorf("late batch of the replaced claim = %v; want ErrClaimLost", err)
	}

	if err := markProxy(t, h, pair.first, 1, 0); !errors.Is(err, job.ErrClaimLost) {
		t.Errorf("late mark of the replaced claim = %v; want ErrClaimLost", err)
	}

	if n, _ := lateEntries(t, h, f, pair.first, ""); n != 0 {
		t.Errorf("late entries after refusals = %d; want none", n)
	}
}

func testMarkOpen(t *testing.T, h RecorderHarness) {
	t.Helper()

	a := openedProxy(t, h, setUp(t, h.Harness))
	if err := markProxy(t, h, a, 0, 0); err != nil {
		t.Fatalf("MarkProxyLog = %v", err)
	}

	mustOpenProxy(t, h, a, sessionOne)

	if err := h.Proxy.OpenProxyLog(t.Context(), a.Claim, proxyOpen(sessionTwo)); !errors.Is(err, job.ErrConflict) {
		t.Errorf("open of another session after the mark = %v; want ErrConflict", err)
	}

	if got := proxyLogsOf(t, h, a); len(got) != 1 || got[0].Mark == nil {
		t.Errorf("proxy logs = %+v; want one log with its mark", got)
	}
}

func testLateStep(t *testing.T, h RecorderHarness) {
	t.Helper()

	// A plan needs no claim gate at its end, so this phase ends as the one of the
	// other cases does.
	steps := changeSteps()[:1]
	steps[0].Phase = job.PhasePlan

	j := dispatched(t, h.Harness, setUp(t, h.Harness), plannedJob{unit: proxyUnit, op: job.OperationPlan, steps: steps})
	a := claimOf(t, h.Harness, runnerOne, time.Minute, runnerKind(&j))
	mustOpenProxy(t, h, a, sessionOne)

	mustBegin(t, h, a, stepPrepare)
	mustEnd(t, h, a, stepPrepare, 0)
	endPhase(t, h, a)

	if err := appendChunk(t, h, a, 0, "late"); !errors.Is(err, job.ErrClaimLost) {
		t.Errorf("step log after the end = %v; want ErrClaimLost", err)
	}

	if err := h.Proxy.OpenProxyLog(t.Context(), a.Claim, proxyOpen(sessionTwo)); !errors.Is(err, job.ErrClaimLost) {
		t.Errorf("open of a proxy log after the end = %v; want ErrClaimLost", err)
	}
}

func testMark(t *testing.T, h RecorderHarness) {
	t.Helper()

	f := setUp(t, h.Harness)
	a := openedProxy(t, h, f)
	b := proxyBatch(t, proxyrecord.PartStart)
	mustAppendProxy(t, h, a, 0, b)

	for range 2 {
		if err := markProxy(t, h, a, 1, missingRecords); err != nil {
			t.Fatalf("MarkProxyLog = %v", err)
		}
	}

	if got := proxyLogsOf(t, h, a)[0].Mark; got == nil || got.Batches != 1 || got.Missing != missingRecords {
		t.Errorf("mark = %+v; want 1 batch and 3 missing", got)
	}

	if err := markProxy(t, h, a, 1, 0); !errors.Is(err, job.ErrConflict) {
		t.Errorf("another mark = %v; want ErrConflict", err)
	}

	if err := appendProxy(t, h, a, 1, b); !errors.Is(err, job.ErrInvalid) {
		t.Errorf("batch after the mark = %v; want ErrInvalid", err)
	}

	if n, _ := lateEntries(t, h, f, a, ""); n != 0 {
		t.Errorf("late entries of a mark under the live claim = %d; want none", n)
	}

	endPhase(t, h, a)

	if err := appendProxy(t, h, a, 1, b); !errors.Is(err, job.ErrInvalid) {
		t.Errorf("late batch after the mark = %v; want ErrInvalid", err)
	}

	if got := proxyLogsOf(t, h, a)[0]; got.Counts.Allowed != 1 {
		t.Errorf("counts after the refused batches = %+v; want 1 allowed", got.Counts)
	}
}

func testMarkInvalid(t *testing.T, h RecorderHarness) {
	t.Helper()

	f := setUp(t, h.Harness)
	a := openedProxy(t, h, f)
	mustAppendProxy(t, h, a, 0, proxyBatch(t, proxyrecord.PartStart))

	const (
		huge = int64(1) << 62
		// oneMore is one more than the batches of the log.
		oneMore = 2
	)

	for _, m := range []job.ProxyLogMark{
		{Batches: 0, Missing: 0},
		{Batches: oneMore, Missing: 0},
		{Batches: -1, Missing: 0},
		{Batches: 1, Missing: -1},
		{Batches: 1, Missing: huge},
	} {
		if err := markProxy(t, h, a, m.Batches, m.Missing); !errors.Is(err, job.ErrInvalid) {
			t.Errorf("MarkProxyLog(%+v) = %v; want ErrInvalid", m, err)
		}

		// The store has the same rules with no recorder in front of it.
		if err := h.Records.MarkProxyLog(t.Context(), a.Claim, sessionOne, m); !errors.Is(err, job.ErrInvalid) {
			t.Errorf("store: MarkProxyLog(%+v) = %v; want ErrInvalid", m, err)
		}
	}

	good := job.ProxyLogMark{Batches: 1, Missing: 0}
	if err := h.Proxy.MarkProxyLog(t.Context(), a.Claim, sessionTwo, good); !errors.Is(err, job.ErrInvalid) {
		t.Errorf("mark of another session = %v; want ErrInvalid", err)
	}

	if err := h.Records.MarkProxyLog(t.Context(), a.Claim, sessionTwo, good); !errors.Is(err, job.ErrInvalid) {
		t.Errorf("store: mark of another session = %v; want ErrInvalid", err)
	}

	if got := proxyLogsOf(t, h, a)[0].Mark; got != nil {
		t.Errorf("mark after the refusals = %+v; want none", got)
	}
}

func testMarkLate(t *testing.T, h RecorderHarness) {
	t.Helper()

	f := setUp(t, h.Harness)
	a := endedProxy(t, h, f)

	for range 2 {
		if err := markProxy(t, h, a, 1, missingRecords); err != nil {
			t.Fatalf("late MarkProxyLog = %v", err)
		}
	}

	if n, missing := lateEntries(t, h, f, a, "missing"); n != 1 || missing != strconv.Itoa(missingRecords) {
		t.Errorf("late entries = %d with missing %q; want one with %d", n, missing, missingRecords)
	}

	if err := appendProxy(t, h, a, 1, proxyBatch(t, proxyrecord.PartStart)); !errors.Is(err, job.ErrInvalid) {
		t.Errorf("batch after a late mark = %v; want ErrInvalid", err)
	}
}
