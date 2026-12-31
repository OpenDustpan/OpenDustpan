package historytest

import (
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/historyshredsvc"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/history"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// shredCases returns the cases of the tries of the shred operation.
func shredCases() []redactionCase {
	return []redactionCase{
		{name: "a start counts the try and stores the next one", test: testStartShred},
		{name: "a start adds each new key blob one time", test: testStartKeyBlobs},
		{name: "starts on two targets at the same time keep each key blob", test: testStartsAtOnce},
		{name: "a start of a done target is ErrDone", test: testStartDone},
		{name: "a failure stores its reason, for each reason", test: testFailureReasons},
		{name: "a failure on a done target changes nothing", test: testFailureDone},
		{name: "a lower count of erased blobs does not lower the stored one", test: testErasedNeverFalls},
		{name: "the same wait two times writes one entry", test: testWaitOneEntry},
		{name: "two waits at the same time write one entry", test: testWaitsAtOnce},
		{name: "a repeated refusal with the same reason writes one entry", test: testRefusalOneEntry},
		{name: "a try with bad values is refused", test: testShredInvalid},
		{name: "an entry that is not valid changes nothing", test: testShredBadEntry},
		{name: "a start gives each try a number and an ID", test: testStartResult},
		{name: "no other try starts while one runs", test: testTryHoldsTarget},
		{name: "a pause refuses a new try", test: testStartInPause},
		{name: "a try renews itself for one more key blob", test: testRenew},
		{name: "the result of a try from before a requeue is refused", test: testRequeuedTry},
		{name: "the result of a try from before another try is refused", test: testOlderTry},
		{name: "a try stores one result", test: testOneResult},
		{name: "tries on many records at the same time store each entry", test: testManyRecords},
		{name: "a requeue before the start gives the new values", test: testRequeueBeforeStart},
		{name: "a requeue clears a pending target", test: testRequeuePending},
		{name: "due shreds come in the order of the next try", test: testDueOrder},
		{name: "a retry gets its turn before many new redactions", test: testRetryBeforeNew},
	}
}

// ShredEntry returns the audit entry of a try on r.
func ShredEntry(r history.Redaction) audit.Entry {
	e := changeEntry(r.Item)
	e.Action = "history:shred"

	return e
}

// newFailure returns a failure of a try that did not start.
func newFailure(
	r history.Redaction,
	target string,
	at time.Time,
	reason historyshredsvc.Reason,
) historyshredsvc.Failure {
	f := historyshredsvc.Failure{
		At: at, NextTry: time.Time{}, ID: r.ID, Target: target, Reason: reason, TryID: "", Erased: 0,
		Started: false,
	}

	if reason == historyshredsvc.UploadWindow {
		f.NextTry = at.Add(time.Hour)
	}

	return f
}

// startedFailure returns a failure of try on the live target of r.
func startedFailure(
	r history.Redaction,
	try historyshredsvc.Try,
	reason historyshredsvc.Reason,
) historyshredsvc.Failure {
	f := newFailure(r, history.LiveTarget, suiteTime(), reason)
	f.Started = true
	f.TryID = try.ID

	return f
}

// newStart returns the start of a try on the live target of r.
func newStart(r history.Redaction, at time.Time, keys ...blob.Key) historyshredsvc.Start {
	return historyshredsvc.Start{At: at, ID: r.ID, Target: history.LiveTarget, KeyBlobs: keys, TryID: ""}
}

// shredWrites calls each write of a try on target of r with an
// unknown try, and returns the error of each one by its name.
func shredWrites(
	t *testing.T, s RedactionPorts, r history.Redaction, target string, fence namespace.Fence,
) map[string]error {
	t.Helper()

	start := newStart(r, suiteTime())
	start.Target = target
	_, startErr := s.StartShred(t.Context(), start, ShredEntry(r), fence)

	finish := historyshredsvc.Finish{At: suiteTime(), ID: r.ID, Target: target, TryID: "sht-1"}
	failure := newFailure(r, target, suiteTime(), historyshredsvc.Unreachable)

	return map[string]error{
		"start":   startErr,
		"finish":  s.FinishShred(t.Context(), finish, ShredEntry(r), fence),
		"failure": s.NoteShredFailure(t.Context(), failure, ShredEntry(r), fence),
	}
}

// shreds calls the writes of a try on one record, and ends the test when one of
// them fails.
type shreds struct {
	s     RedactionPorts
	r     history.Redaction
	fence namespace.Fence
}

func shredsOf(s RedactionPorts, r history.Redaction, fence namespace.Fence) shreds {
	return shreds{s: s, r: r, fence: fence}
}

// finish starts a try on target and marks it done.
func (h shreds) finish(t *testing.T, target string, at time.Time) {
	t.Helper()

	start := newStart(h.r, at)
	start.Target = target

	try, err := h.s.StartShred(t.Context(), start, ShredEntry(h.r), h.fence)
	if err != nil {
		t.Fatalf("start %s of %s: %v", target, h.r.ID, err)
	}

	f := historyshredsvc.Finish{At: at, ID: h.r.ID, Target: target, TryID: try.ID}
	if err := h.s.FinishShred(t.Context(), f, ShredEntry(h.r), h.fence); err != nil {
		t.Fatalf("finish %s of %s: %v", target, h.r.ID, err)
	}
}

// start starts a try on the live target.
func (h shreds) start(t *testing.T, at time.Time, keys ...blob.Key) historyshredsvc.Try {
	t.Helper()

	try, err := h.s.StartShred(t.Context(), newStart(h.r, at, keys...), ShredEntry(h.r), h.fence)
	if err != nil {
		t.Fatalf("start of %s: %v", h.r.ID, err)
	}

	return try
}

// fail stores f.
func (h shreds) fail(t *testing.T, f historyshredsvc.Failure) {
	t.Helper()

	if err := h.s.NoteShredFailure(t.Context(), f, ShredEntry(h.r), h.fence); err != nil {
		t.Fatalf("note failure %s: %v", f.Reason, err)
	}
}

// redactionOf reads the stored record of r.
func redactionOf(t *testing.T, s RedactionPorts, r history.Redaction) history.Redaction {
	t.Helper()

	got, err := s.GetRedaction(t.Context(), r.Item.Unit.Namespace, r.ID)
	if err != nil {
		t.Fatalf("get %s: %v", r.ID, err)
	}

	return got
}

// liveOf reads the stored live target of r.
func liveOf(t *testing.T, s RedactionStore, r history.Redaction) history.ShredTarget {
	t.Helper()

	targets := redactionOf(t, s, r).Targets
	if len(targets) == 0 {
		t.Fatalf("redaction %s has no target", r.ID)
	}

	return targets[0]
}

// auditEntries reads the audit entries of the namespace "acme".
func auditEntries(t *testing.T, s RedactionStore) []audit.Entry {
	t.Helper()

	entries, err := s.AuditEntries(t.Context(), "acme")
	if err != nil {
		t.Fatalf("audit entries: %v", err)
	}

	return entries
}

// dueShreds reads the due redactions of target.
func dueShreds(t *testing.T, s RedactionStore, target string, now time.Time) []historyshredsvc.Due {
	t.Helper()

	due, err := s.DueShreds(t.Context(), target, now, 10)
	if err != nil {
		t.Fatalf("due shreds of %s: %v", target, err)
	}

	return due
}

// oneRedaction makes the namespace "acme" with one redaction.
func oneRedaction(t *testing.T, s RedactionPorts) (history.Redaction, namespace.Fence) {
	t.Helper()
	fence := makeNamespace(t, s)

	return mustAppend(t, s, newRedaction(stateItem("ws-one", "sv-1"), suiteTime()), nil, fence), fence
}

func testStartShred(t *testing.T, s RedactionStore) {
	t.Helper()
	r, fence := oneRedaction(t, s)
	at := suiteTime().Add(time.Hour)

	shredsOf(s, r, fence).start(t, at)

	got := liveOf(t, s, r)
	if got.State != history.ShredPending || got.Attempts != 1 || !got.LastTryAt.Equal(at) ||
		!got.NextTryAt.Equal(at.Add(historyshredsvc.Lease)) {
		t.Errorf("target after a start = %+v, want pending with 1 try and the next one after the lease", got)
	}

	entries := auditEntries(t, s)
	if len(entries) != 1 || entries[0].Action != "history:shred" || !entries[0].At.Equal(at) {
		t.Errorf("audit entries after a start = %+v, want one at the time of the start", entries)
	}

	if due := dueShreds(t, s, history.LiveTarget, at); len(due) != 0 {
		t.Errorf("due during a try = %v, want none", due)
	}
}

func testStartResult(t *testing.T, s RedactionStore) {
	t.Helper()
	r, fence := oneRedaction(t, s)

	first := shredsOf(s, r, fence).start(t, suiteTime())
	if first.Number != 1 || first.ID == "" || first.Erased != 0 {
		t.Errorf("first try = %+v, want the number 1, an ID and no erased blob", first)
	}

	next := suiteTime().Add(historyshredsvc.Lease)
	if try := shredsOf(s, r, fence).start(t, next); try.Number != 2 || try.ID == first.ID {
		t.Errorf("second try = %+v, want the number 2 and a new ID", try)
	}
}

// testTryHoldsTarget looks at a target while a long try runs. Nobody takes the
// target from the try, so the try can store what it erased.
func testTryHoldsTarget(t *testing.T, s RedactionStore) {
	t.Helper()
	r, fence := oneRedaction(t, s)
	h := shredsOf(s, r, fence)
	try := h.start(t, suiteTime())
	before := redactionOf(t, s, r).Targets[0]
	during := suiteTime().Add(historyshredsvc.Lease - time.Second)

	if due := dueShreds(t, s, history.LiveTarget, during); len(due) != 0 {
		t.Errorf("due while a try runs = %v, want none", due)
	}

	_, err := s.StartShred(t.Context(), newStart(r, during, "keys/two"), ShredEntry(r), fence)
	if !errors.Is(err, historyshredsvc.ErrNotDue) {
		t.Errorf("start while a try runs err = %v, want ErrNotDue", err)
	}

	for _, reason := range []historyshredsvc.Reason{historyshredsvc.NotAllowed, historyshredsvc.BackupRunning} {
		f := newFailure(r, history.LiveTarget, during, reason)
		failureErr := s.NoteShredFailure(t.Context(), f, ShredEntry(r), fence)
		if !errors.Is(failureErr, historyshredsvc.ErrNotDue) {
			t.Errorf("unstarted failure %s of another try while one runs err = %v, want ErrNotDue", reason, failureErr)
		}
	}

	other := startedFailure(r, try, historyshredsvc.TimeLimit)
	other.At = during
	other.TryID = "sht-other"

	err = s.NoteShredFailure(t.Context(), other, ShredEntry(r), fence)
	if !errors.Is(err, historyshredsvc.ErrSuperseded) {
		t.Errorf("started failure of another try while one runs err = %v, want ErrSuperseded", err)
	}

	after := redactionOf(t, s, r)
	if after.Targets[0] != before || len(after.KeyBlobs) != 0 || len(auditEntries(t, s)) != 1 {
		t.Errorf("record after refused writes = %+v, want no change and no entry", after)
	}

	failure := startedFailure(r, try, historyshredsvc.TimeLimit)
	failure.At = during
	failure.Erased = 9
	h.fail(t, failure)

	if got := liveOf(t, s, r); got.Erased != 9 {
		t.Errorf("erased count of the long try = %d, want 9", got.Erased)
	}
}

// testStartInPause starts a try before the pause of a failure ended, as a run
// does that read its list before the failure.
func testStartInPause(t *testing.T, s RedactionStore) {
	t.Helper()
	r, fence := oneRedaction(t, s)
	shredsOf(s, r, fence).fail(t, newFailure(r, history.LiveTarget, suiteTime(), historyshredsvc.Unreachable))

	_, err := s.StartShred(t.Context(), newStart(r, suiteTime()), ShredEntry(r), fence)
	if !errors.Is(err, historyshredsvc.ErrNotDue) {
		t.Errorf("start in the pause err = %v, want ErrNotDue", err)
	}
}

// testRenew renews the current try, and then a try that is not the current one.
func testRenew(t *testing.T, s RedactionStore) {
	t.Helper()
	r, fence := oneRedaction(t, s)
	try := shredsOf(s, r, fence).start(t, suiteTime(), "keys/one")
	later := suiteTime().Add(time.Minute)

	renew := newStart(r, later, "keys/two")
	renew.TryID = try.ID

	got, err := s.StartShred(t.Context(), renew, ShredEntry(r), fence)
	if err != nil || got != try {
		t.Errorf("renewed try = %+v, %v, want %+v", got, err, try)
	}

	want := []blob.Key{"keys/one", "keys/two"}
	if keys := redactionOf(t, s, r).KeyBlobs; !slices.Equal(keys, want) {
		t.Errorf("key blobs after a renewal = %v, want %v", keys, want)
	}

	if target := liveOf(t, s, r); target.Attempts != 1 || !target.NextTryAt.Equal(later.Add(historyshredsvc.Lease)) {
		t.Errorf("target after a renewal = %+v, want 1 try and the lease from the renewal", target)
	}

	renew.TryID = "sht-other"
	if _, err = s.StartShred(t.Context(), renew, ShredEntry(r), fence); !errors.Is(err, historyshredsvc.ErrSuperseded) {
		t.Errorf("renewal of another try err = %v, want ErrSuperseded", err)
	}
}

func testStartKeyBlobs(t *testing.T, s RedactionStore) {
	t.Helper()
	r, fence := oneRedaction(t, s)

	shredsOf(s, r, fence).start(t, suiteTime(), "keys/one", "keys/two")
	shredsOf(s, r, fence).start(t, suiteTime().Add(historyshredsvc.Lease), "keys/two", "keys/three", "keys/three")

	// The column holds the keys in key order, not in the order of arrival.
	want := []blob.Key{"keys/one", "keys/three", "keys/two"}
	if got := redactionOf(t, s, r).KeyBlobs; !slices.Equal(got, want) {
		t.Errorf("key blobs = %v, want %v", got, want)
	}
}

// testStartsAtOnce starts a try on each target of one record at the same time.
// The key blobs are in one column of the record, so a start must not write over
// the key of another one.
func testStartsAtOnce(t *testing.T, s RedactionStore) {
	t.Helper()
	fence := makeNamespace(t, s)
	targets := []string{"dir:/a", "dir:/b", "dir:/c", "dir:/d", "dir:/e", "dir:/f"}
	r := mustAppend(t, s, newRedaction(stateItem("ws-one", "sv-1"), suiteTime()), targets, fence)
	errs := make([]error, len(targets))
	want := make([]blob.Key, len(targets))

	var wg sync.WaitGroup

	for i, target := range targets {
		want[i] = blob.Key("keys/" + string(rune('a'+i)))
		start := newStart(r, suiteTime(), want[i])
		start.Target = target

		wg.Go(func() { _, errs[i] = s.StartShred(t.Context(), start, ShredEntry(r), fence) })
	}

	wg.Wait()

	if err := errors.Join(errs...); err != nil {
		t.Fatalf("starts: %v", err)
	}

	got := redactionOf(t, s, r).KeyBlobs
	slices.Sort(got)

	if !slices.Equal(got, want) {
		t.Errorf("key blobs after the starts = %v, want %v", got, want)
	}
}

func testStartDone(t *testing.T, s RedactionStore) {
	t.Helper()
	r, fence := oneRedaction(t, s)
	shredsOf(s, r, fence).finish(t, history.LiveTarget, suiteTime())
	before := redactionOf(t, s, r)

	_, err := s.StartShred(t.Context(), newStart(r, suiteTime(), "keys/one"), ShredEntry(r), fence)
	if !errors.Is(err, historyshredsvc.ErrDone) {
		t.Errorf("start of a done target err = %v, want ErrDone", err)
	}

	after := redactionOf(t, s, r)
	if after.Targets[0] != before.Targets[0] || len(after.KeyBlobs) != 0 || len(auditEntries(t, s)) != 2 {
		t.Errorf("record after a refused start = %+v, want no change and no entry", after)
	}
}

func testFailureReasons(t *testing.T, s RedactionStore) {
	t.Helper()
	r, fence := oneRedaction(t, s)

	for i, reason := range historyshredsvc.Reasons() {
		at := suiteTime().Add(time.Duration(i) * historyshredsvc.MaxPause)
		try := shredsOf(s, r, fence).start(t, at)
		f := newFailure(r, history.LiveTarget, at, reason)
		f.Started = true
		f.TryID = try.ID
		f.Erased = i
		shredsOf(s, r, fence).fail(t, f)

		got := liveOf(t, s, r)
		if got.State != history.ShredPending || got.Reason != string(reason) || got.Erased != i ||
			got.Attempts != i+1 ||
			!got.NextTryAt.After(at) {
			t.Errorf("target after %s = %+v, want pending with the reason and %d tries", reason, got, i+1)
		}
	}

	if got, want := len(auditEntries(t, s)), 2*len(historyshredsvc.Reasons()); got != want {
		t.Errorf("audit entries = %d, want %d: one before and one after each try", got, want)
	}
}

func testFailureDone(t *testing.T, s RedactionStore) {
	t.Helper()
	r, fence := oneRedaction(t, s)
	shredsOf(s, r, fence).finish(t, history.LiveTarget, suiteTime())
	before := liveOf(t, s, r)

	shredsOf(s, r, fence).fail(t, newFailure(r, history.LiveTarget, suiteTime(), historyshredsvc.Unreachable))

	if after := liveOf(t, s, r); after != before || len(auditEntries(t, s)) != 2 {
		t.Errorf("done target after a failure = %+v, want %+v and no entry", after, before)
	}
}

func testErasedNeverFalls(t *testing.T, s RedactionStore) {
	t.Helper()
	r, fence := oneRedaction(t, s)

	for i, erased := range []int{7, 3} {
		at := suiteTime().Add(time.Duration(i) * historyshredsvc.MaxPause)
		try := shredsOf(s, r, fence).start(t, at)
		f := newFailure(r, history.LiveTarget, at, historyshredsvc.TimeLimit)
		f.Started = true
		f.TryID = try.ID
		f.Erased = erased
		shredsOf(s, r, fence).fail(t, f)
	}

	last := suiteTime().Add(2 * historyshredsvc.MaxPause)
	if try := shredsOf(s, r, fence).start(t, last); try.Erased != 7 {
		t.Errorf("erased count of the next try = %d, want 7", try.Erased)
	}
}

func testWaitOneEntry(t *testing.T, s RedactionStore) {
	t.Helper()
	r, fence := oneRedaction(t, s)
	at := suiteTime()

	for _, reason := range []historyshredsvc.Reason{
		historyshredsvc.BackupRunning, historyshredsvc.BackupRunning, historyshredsvc.RestoreRunning,
	} {
		at = at.Add(time.Hour)
		shredsOf(s, r, fence).fail(t, newFailure(r, history.LiveTarget, at, reason))
	}

	got := liveOf(t, s, r)
	if got.Attempts != 0 || got.Failures != 0 || !got.NextTryAt.Equal(at.Add(historyshredsvc.FirstPause)) {
		t.Errorf("target after three waits = %+v, want no try and the next one 5 minutes after the last wait", got)
	}

	if n := len(auditEntries(t, s)); n != 2 {
		t.Errorf("audit entries = %d, want 2: one for each new reason", n)
	}
}

// testRefusalOneEntry repeats an unstarted refusal with the same reason: the
// target keeps counting tries and grows its pause, but the audit log has one
// entry. A different reason writes a second entry.
func testRefusalOneEntry(t *testing.T, s RedactionStore) {
	t.Helper()
	r, fence := oneRedaction(t, s)
	first := suiteTime()

	shredsOf(s, r, fence).fail(t, newFailure(r, history.LiveTarget, first, historyshredsvc.NotAllowed))

	second := first.Add(historyshredsvc.FirstPause)
	shredsOf(s, r, fence).fail(t, newFailure(r, history.LiveTarget, second, historyshredsvc.NotAllowed))

	got := liveOf(t, s, r)
	if got.Reason != string(historyshredsvc.NotAllowed) || got.Attempts != 2 || got.Failures != 2 ||
		!got.NextTryAt.Equal(second.Add(historyshredsvc.Pause(2))) {
		t.Errorf("target after two equal refusals = %+v, want 2 tries, 2 failures and the doubled pause", got)
	}

	if n := len(auditEntries(t, s)); n != 1 {
		t.Errorf("audit entries after two equal refusals = %d, want 1", n)
	}

	third := got.NextTryAt
	shredsOf(s, r, fence).fail(t, newFailure(r, history.LiveTarget, third, historyshredsvc.DeleteRefused))

	if n := len(auditEntries(t, s)); n != 2 {
		t.Errorf("audit entries after a different refusal = %d, want 2", n)
	}
}

func testWaitsAtOnce(t *testing.T, s RedactionStore) {
	t.Helper()
	r, fence := oneRedaction(t, s)

	const waits = 4

	errs := make([]error, waits)

	var wg sync.WaitGroup

	for i := range waits {
		wg.Go(func() {
			f := newFailure(r, history.LiveTarget, suiteTime(), historyshredsvc.BackupRunning)
			errs[i] = s.NoteShredFailure(t.Context(), f, ShredEntry(r), fence)
		})
	}

	wg.Wait()

	stored := 0

	for _, err := range errs {
		if err == nil {
			stored++
		} else if !errors.Is(err, historyshredsvc.ErrNotDue) {
			t.Errorf("wait: %v", err)
		}
	}

	if stored != 1 {
		t.Errorf("stored waits = %d of %d, want 1: the others are not due", stored, waits)
	}

	if n := len(auditEntries(t, s)); n != 1 {
		t.Errorf("audit entries after %d waits = %d, want 1", waits, n)
	}
}

func testShredInvalid(t *testing.T, s RedactionStore) {
	t.Helper()
	r, fence := oneRedaction(t, s)

	started := func(edit func(f *historyshredsvc.Failure)) historyshredsvc.Failure {
		f := newFailure(r, history.LiveTarget, suiteTime(), historyshredsvc.Unreachable)
		f.Started = true
		f.TryID = "sht-1"
		edit(&f)

		return f
	}

	failures := map[string]historyshredsvc.Failure{
		"no time":           started(func(f *historyshredsvc.Failure) { f.At = time.Time{} }),
		"no reason":         started(func(f *historyshredsvc.Failure) { f.Reason = "" }),
		"an unknown reason": started(func(f *historyshredsvc.Failure) { f.Reason = "AccessDenied: arn:aws:iam::1:x" }),
		"a negative count":  started(func(f *historyshredsvc.Failure) { f.Erased = -1 }),
		"a next try for another reason": started(func(f *historyshredsvc.Failure) {
			f.NextTry = suiteTime().Add(time.Hour)
		}),
		"an upload window with no end": started(func(f *historyshredsvc.Failure) {
			f.Reason = historyshredsvc.UploadWindow
		}),
		"an upload window that ended": started(func(f *historyshredsvc.Failure) {
			f.Reason = historyshredsvc.UploadWindow
			f.NextTry = suiteTime()
		}),
		"a count with no start": started(func(f *historyshredsvc.Failure) {
			f.Started, f.TryID, f.Erased = false, "", 1
		}),
		"an ID with no start": started(func(f *historyshredsvc.Failure) { f.Started = false }),
		"a start with no ID":  started(func(f *historyshredsvc.Failure) { f.TryID = "" }),
		"an upload window over the longest pause": started(func(f *historyshredsvc.Failure) {
			f.Reason = historyshredsvc.UploadWindow
			f.NextTry = suiteTime().Add(historyshredsvc.MaxPause + time.Second)
		}),
	}

	for name := range failures {
		err := s.NoteShredFailure(t.Context(), failures[name], ShredEntry(r), fence)
		if !errors.Is(err, history.ErrInvalidRedaction) {
			t.Errorf("failure with %s err = %v, want ErrInvalidRedaction", name, err)
		}
	}

	starts := map[string]historyshredsvc.Start{
		"no time":                    newStart(r, time.Time{}),
		"a key with a parent path":   newStart(r, suiteTime(), "../escape"),
		"an empty key after a right": newStart(r, suiteTime(), "keys/one", ""),
	}

	for name := range starts {
		_, err := s.StartShred(t.Context(), starts[name], ShredEntry(r), fence)
		if !errors.Is(err, history.ErrInvalidRedaction) {
			t.Errorf("start with %s err = %v, want ErrInvalidRedaction", name, err)
		}
	}

	finishes := map[string]historyshredsvc.Finish{
		"no time": {At: time.Time{}, ID: r.ID, Target: history.LiveTarget, TryID: "sht-1"},
		"no try":  {At: suiteTime(), ID: r.ID, Target: history.LiveTarget, TryID: ""},
	}

	for name := range finishes {
		err := s.FinishShred(t.Context(), finishes[name], ShredEntry(r), fence)
		if !errors.Is(err, history.ErrInvalidRedaction) {
			t.Errorf("finish with %s err = %v, want ErrInvalidRedaction", name, err)
		}
	}

	checkUntouched(t, s, r)
}

// testShredBadEntry sends an entry that is not valid, and one of another
// namespace, to each write.
func testShredBadEntry(t *testing.T, s RedactionStore) {
	t.Helper()
	r, fence := oneRedaction(t, s)
	makeNamedNamespace(t, s, "beta")

	noAction := ShredEntry(r)
	noAction.Action = ""
	foreign := ShredEntry(r)
	foreign.Namespace = "beta"

	entries := map[string]*audit.Entry{"no action": &noAction, "another namespace": &foreign}
	for name, entry := range entries {
		e := *entry
		_, startErr := s.StartShred(t.Context(), newStart(r, suiteTime(), "keys/one"), e, fence)
		finish := historyshredsvc.Finish{At: suiteTime(), ID: r.ID, Target: history.LiveTarget, TryID: "sht-1"}
		failure := newFailure(r, history.LiveTarget, suiteTime(), historyshredsvc.Unreachable)

		for write, err := range map[string]error{
			"start":   startErr,
			"finish":  s.FinishShred(t.Context(), finish, e, fence),
			"failure": s.NoteShredFailure(t.Context(), failure, e, fence),
		} {
			if !errors.Is(err, audit.ErrInvalidEntry) {
				t.Errorf("%s with an entry with %s err = %v, want ErrInvalidEntry", write, name, err)
			}
		}
	}

	checkUntouched(t, s, r)

	if stored, err := s.AuditEntries(t.Context(), "beta"); err != nil || len(stored) != 0 {
		t.Errorf("entries of the other namespace = %v, %v, want none", stored, err)
	}
}

// checkUntouched checks that no write changed the new record r.
func checkUntouched(t *testing.T, s RedactionStore, r history.Redaction) {
	t.Helper()

	checkNoTry(t, s, r)

	if entries := auditEntries(t, s); len(entries) != 0 {
		t.Errorf("audit entries after refused writes = %+v, want none", entries)
	}
}

// checkNoTry checks that the stored record of r shows no try.
func checkNoTry(t *testing.T, s RedactionPorts, r history.Redaction) {
	t.Helper()

	got := redactionOf(t, s, r)
	if len(got.Targets) != 1 || got.Targets[0] != historyshredsvc.PendingTarget(history.LiveTarget, r.At) ||
		len(got.KeyBlobs) != 0 {
		t.Errorf("record after refused writes = %+v, want no change", got)
	}
}

// RunShredsUndone checks that each write of a try fails and changes nothing
// after spoil made one of its statements fail or change no row. An adapter calls
// it with a fresh store for each statement.
func RunShredsUndone(t *testing.T, s RedactionPorts, spoil func(t *testing.T)) {
	t.Helper()
	r, fence := oneRedaction(t, s)
	try := shredsOf(s, r, fence).start(t, suiteTime())
	finish := historyshredsvc.Finish{At: suiteTime(), ID: r.ID, Target: history.LiveTarget, TryID: try.ID}
	failure := startedFailure(r, try, historyshredsvc.Unreachable)

	checkUndone(t, s, r, spoil, map[string]func() error{
		"start":   startWithKey(t, s, r, fence),
		"finish":  func() error { return s.FinishShred(t.Context(), finish, ShredEntry(r), fence) },
		"failure": func() error { return s.NoteShredFailure(t.Context(), failure, ShredEntry(r), fence) },
	})
}

// RunShredStartUndone is RunShredsUndone for a statement that only the start
// has: the update of the record.
func RunShredStartUndone(t *testing.T, s RedactionPorts, spoil func(t *testing.T)) {
	t.Helper()
	r, fence := oneRedaction(t, s)

	checkUndone(t, s, r, spoil, map[string]func() error{"start": startWithKey(t, s, r, fence)})
}

// startWithKey returns a start on r that adds one key blob to the record.
func startWithKey(t *testing.T, s RedactionPorts, r history.Redaction, fence namespace.Fence) func() error {
	t.Helper()

	return func() error {
		_, err := s.StartShred(t.Context(), newStart(r, suiteTime().Add(time.Hour), "keys/one"), ShredEntry(r), fence)

		return err
	}
}

// checkUndone runs spoil and then each write, and checks that each one fails and
// that r does not change.
func checkUndone(
	t *testing.T, s RedactionPorts, r history.Redaction, spoil func(t *testing.T), writes map[string]func() error,
) {
	t.Helper()

	before := redactionOf(t, s, r)
	spoil(t)

	for name, write := range writes {
		if err := write(); err == nil || errors.Is(err, historyshredsvc.ErrSuperseded) ||
			errors.Is(err, historyshredsvc.ErrNotDue) || errors.Is(err, historyshredsvc.ErrDone) {
			t.Errorf("%s with a statement that fails = %v, want the error of the statement", name, err)
		}
	}

	if after := redactionOf(t, s, r); after.Targets[0] != before.Targets[0] || len(after.KeyBlobs) != 0 {
		t.Errorf("record after failed writes = %+v, want %+v", after, before)
	}
}

// SeedShred makes the namespace "acme" with one redaction, for a test that
// changes its row directly.
func SeedShred(t *testing.T, s RedactionPorts) history.Redaction {
	t.Helper()
	r, _ := oneRedaction(t, s)

	return r
}

// ShredSchemaViolations returns, by the name of the check, the statements that
// the schema must refuse. They change the one row of SeedShred.
func ShredSchemaViolations() map[string]string {
	return map[string]string{
		"an unknown reason":    `UPDATE redaction_targets SET reason = 'AccessDenied'`,
		"an upper case reason": `UPDATE redaction_targets SET reason = 'NO-KEYS'`,
		"a negative next try":  `UPDATE redaction_targets SET next_try_at_ms = -1`,
		"negative failures":    `UPDATE redaction_targets SET failures = -1`,
		"a negative count":     `UPDATE redaction_targets SET erased_count = -1`,
	}
}

// checkSuperseded checks that no result of try is stored and that the refused
// writes append no audit entry.
func checkSuperseded(t *testing.T, s RedactionStore, h shreds, try historyshredsvc.Try) {
	t.Helper()

	before := redactionOf(t, s, h.r).Targets[0]
	entriesBefore := len(auditEntries(t, s))
	finish := historyshredsvc.Finish{At: suiteTime(), ID: h.r.ID, Target: history.LiveTarget, TryID: try.ID}

	err := h.s.FinishShred(t.Context(), finish, ShredEntry(h.r), h.fence)
	if !errors.Is(err, historyshredsvc.ErrSuperseded) {
		t.Errorf("finish of an old try err = %v, want ErrSuperseded", err)
	}

	failure := startedFailure(h.r, try, historyshredsvc.TimeLimit)
	failure.Erased = 5

	err = h.s.NoteShredFailure(t.Context(), failure, ShredEntry(h.r), h.fence)
	if !errors.Is(err, historyshredsvc.ErrSuperseded) {
		t.Errorf("failure of an old try err = %v, want ErrSuperseded", err)
	}

	if after := redactionOf(t, s, h.r).Targets[0]; after != before {
		t.Errorf("target after an old try = %+v, want %+v", after, before)
	}

	if got := len(auditEntries(t, s)); got != entriesBefore {
		t.Errorf("audit entries after an old try = %d, want %d", got, entriesBefore)
	}
}

// testRequeuedTry ends a try that started before a requeue. Its result says
// nothing about the blobs that the restore wrote back.
func testRequeuedTry(t *testing.T, s RedactionStore) {
	t.Helper()
	r, fence := oneRedaction(t, s)
	try := shredsOf(s, r, fence).start(t, suiteTime())

	for range 2 {
		if err := s.RequeueShreds(t.Context(), []string{history.LiveTarget}, fence); err != nil {
			t.Fatalf("requeue: %v", err)
		}

		checkSuperseded(t, s, shredsOf(s, r, fence), try)
	}

	if n := len(auditEntries(t, s)); n != 1 {
		t.Errorf("audit entries = %d, want 1: the start only; two requeues and the refused results write none", n)
	}
}

// testOlderTry ends a try after a later one found one more key blob. The first
// try did not erase that blob, so it cannot end the target.
func testOlderTry(t *testing.T, s RedactionStore) {
	t.Helper()
	r, fence := oneRedaction(t, s)
	older := shredsOf(s, r, fence).start(t, suiteTime(), "keys/one")
	later := shredsOf(s, r, fence).start(t, suiteTime().Add(historyshredsvc.Lease), "keys/two")

	checkSuperseded(t, s, shredsOf(s, r, fence), older)

	finish := historyshredsvc.Finish{At: suiteTime(), ID: r.ID, Target: history.LiveTarget, TryID: later.ID}
	if err := s.FinishShred(t.Context(), finish, ShredEntry(r), fence); err != nil {
		t.Errorf("finish of the later try: %v", err)
	}
}

// testOneResult sends a second result of a try that failed.
func testOneResult(t *testing.T, s RedactionStore) {
	t.Helper()
	r, fence := oneRedaction(t, s)
	h := shredsOf(s, r, fence)
	try := h.start(t, suiteTime())
	h.fail(t, startedFailure(r, try, historyshredsvc.Unreachable))

	checkSuperseded(t, s, h, try)
}

// testManyRecords tries many records of one namespace at the same time. Each
// write appends an entry to the one audit chain of the namespace.
func testManyRecords(t *testing.T, s RedactionStore) {
	t.Helper()
	fence := makeNamespace(t, s)

	const records = 8

	errs := make([]error, records)

	var wg sync.WaitGroup

	for i := range records {
		item := stateItem("ws-one", "sv-"+string(rune('a'+i)))
		r := mustAppend(t, s, newRedaction(item, suiteTime()), nil, fence)

		wg.Go(func() {
			try, err := s.StartShred(t.Context(), newStart(r, suiteTime()), ShredEntry(r), fence)
			if err != nil {
				errs[i] = err

				return
			}

			finish := historyshredsvc.Finish{At: suiteTime(), ID: r.ID, Target: history.LiveTarget, TryID: try.ID}
			errs[i] = s.FinishShred(t.Context(), finish, ShredEntry(r), fence)
		})
	}

	wg.Wait()

	if err := errors.Join(errs...); err != nil {
		t.Fatalf("tries: %v", err)
	}

	if n := len(auditEntries(t, s)); n != 2*records {
		t.Errorf("audit entries = %d, want %d", n, 2*records)
	}
}

// testRequeueBeforeStart requeues the target after the caller read the record.
// The start then gives the values of its own transaction.
func testRequeueBeforeStart(t *testing.T, s RedactionStore) {
	t.Helper()
	r, fence := oneRedaction(t, s)
	try := shredsOf(s, r, fence).start(t, suiteTime())
	failure := newFailure(r, history.LiveTarget, suiteTime(), historyshredsvc.TimeLimit)
	failure.Started = true
	failure.TryID = try.ID
	failure.Erased = 5
	shredsOf(s, r, fence).fail(t, failure)

	if read := liveOf(t, s, r); read.Erased != 5 {
		t.Fatalf("target before the requeue = %+v, want 5 erased blobs", read)
	}

	if err := s.RequeueShreds(t.Context(), []string{history.LiveTarget}, fence); err != nil {
		t.Fatalf("requeue: %v", err)
	}

	if got := shredsOf(s, r, fence).start(t, suiteTime()); got.Number != 2 || got.Erased != 0 || got.ID == try.ID {
		t.Errorf("try after a requeue = %+v, want the number 2, a new ID and no erased blob", got)
	}
}

func testRequeuePending(t *testing.T, s RedactionStore) {
	t.Helper()
	r, fence := oneRedaction(t, s)
	at := suiteTime().Add(time.Hour)
	shredsOf(s, r, fence).fail(t, newFailure(r, history.LiveTarget, at, historyshredsvc.Unreachable))

	if err := s.RequeueShreds(t.Context(), []string{history.LiveTarget}, fence); err != nil {
		t.Fatalf("requeue: %v", err)
	}

	want := historyshredsvc.PendingTarget(history.LiveTarget, time.Time{})
	want.Attempts = 1
	want.LastTryAt = at

	if got := liveOf(t, s, r); got != want {
		t.Errorf("pending target after a requeue = %+v, want %+v", got, want)
	}
}

// testRetryBeforeNew makes more new redactions than one read returns while one
// target waits for its next try. The retry was due first, so it comes first.
func testRetryBeforeNew(t *testing.T, s RedactionStore) {
	t.Helper()
	waiting, fence := oneRedaction(t, s)
	shredsOf(
		s,
		waiting,
		fence,
	).fail(t, newFailure(waiting, history.LiveTarget, suiteTime(), historyshredsvc.Unreachable))

	const (
		limit = 3
		added = 3 * limit
	)

	later := suiteTime().Add(historyshredsvc.FirstPause + time.Minute)
	for i := range added {
		mustAppend(t, s, newRedaction(stateItem("ws-one", "new-"+string(rune('a'+i))), later), nil, fence)
	}

	due, err := s.DueShreds(t.Context(), history.LiveTarget, later, limit)
	if err != nil || len(due) != limit || due[0].ID != waiting.ID {
		t.Errorf("due = %v, %v, want %d with the waiting retry %s first", due, err, limit, waiting.ID)
	}
}

func testDueOrder(t *testing.T, s RedactionStore) {
	t.Helper()
	fence := makeNamespace(t, s)
	records := make([]history.Redaction, 0, 4)

	for _, item := range []string{"sv-1", "sv-2", "sv-3", "sv-4"} {
		records = append(records, mustAppend(t, s, newRedaction(stateItem("ws-one", item), suiteTime()), nil, fence))
	}

	// The next try of the first record is later than the one of the second.
	shredsOf(s, records[0], fence).fail(t,
		newFailure(records[0], history.LiveTarget, suiteTime().Add(time.Minute), historyshredsvc.Unreachable))
	shredsOf(s, records[1], fence).fail(t,
		newFailure(records[1], history.LiveTarget, suiteTime(), historyshredsvc.Unreachable))

	fresh := []history.RedactionID{records[2].ID, records[3].ID}
	slices.Sort(fresh)

	cases := []struct {
		now  time.Time
		want []history.RedactionID
	}{
		{now: suiteTime(), want: fresh},
		{now: suiteTime().Add(historyshredsvc.FirstPause), want: append(slices.Clone(fresh), records[1].ID)},
		{
			now:  suiteTime().Add(time.Hour),
			want: append(slices.Clone(fresh), records[1].ID, records[0].ID),
		},
	}

	for _, tc := range cases {
		due := dueShreds(t, s, history.LiveTarget, tc.now)
		got := make([]history.RedactionID, 0, len(due))

		for _, d := range due {
			got = append(got, d.ID)
		}

		if !slices.Equal(got, tc.want) {
			t.Errorf("due at %v = %v, want %v", tc.now, got, tc.want)
		}
	}

	one, err := s.DueShreds(t.Context(), history.LiveTarget, suiteTime(), 1)
	if err != nil || len(one) != 1 || one[0].ID != fresh[0] {
		t.Errorf("due with the limit 1 = %v, %v, want the first one", one, err)
	}
}
