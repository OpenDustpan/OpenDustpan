package dustpan

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"opendustpan.org/opendustpan/pkg/accesstoken"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
)

// blockedStore keeps no entry before release is closed. started gets one value
// for each write that began.
type blockedStore struct {
	*recordingServerStore

	started chan struct{}
	release chan struct{}
}

func newBlockedStore() *blockedStore {
	return &blockedStore{
		recordingServerStore: newRecordingStore(nil), started: make(chan struct{}, 1), release: make(chan struct{}),
	}
}

// AppendServer implements audit.ServerStore.
func (s *blockedStore) AppendServer(ctx context.Context, e audit.Entry) (audit.Entry, error) {
	select {
	case s.started <- struct{}{}:
	default:
	}

	select {
	case <-s.release:
	case <-ctx.Done():
		return audit.Entry{}, fmt.Errorf("append: %w", ctx.Err())
	}

	return s.recordingServerStore.AppendServer(ctx, e)
}

// refuseWith sends one refusal through d.
func refuseWith(t *testing.T, d tokenRefusalAudit, reason accesstoken.Reason, tokenID string) {
	t.Helper()

	d.next = answerAuthenticator{err: &accesstoken.RefusalError{Reason: reason, TokenID: tokenID}}
	if _, err := d.AuthenticateToken(refusalCtx(t), guess()); !errors.Is(err, identity.ErrUnauthenticated) {
		t.Fatalf("err = %v, want ErrUnauthenticated", err)
	}
}

// TestRefusalAnswersBeforeItsEntry refuses each kind of value while the audit log
// keeps no entry. Each answer must come at once: an answer that waits for the
// entry of a stored token would tell by its time that a secret was once real.
// Write in the request and this test does not end.
func TestRefusalAnswersBeforeItsEntry(t *testing.T) {
	t.Parallel()

	for name, tokenID := range map[string]string{"unknown value": "", "stored token": "tok-1"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			store := newBlockedStore()
			rig := newRefusalRig(nil, store.recordingServerStore)
			rig.decorator.store = store

			// The first refusal, a repeated one, and one behind a write.
			for range 3 {
				refuseWith(t, rig.decorator, accesstoken.ReasonRevoked, tokenID)
			}

			<-store.started

			if n := len(store.got()); n != 0 {
				t.Fatalf("%d entries before the release, want none", n)
			}

			close(store.release)

			if n := len(rig.got()); n != 1 {
				t.Fatalf("%d entries, want 1 for one window", n)
			}
		})
	}
}

// TestFloodNeverTakesTheRoomOfAStoredToken fills the lane of the unknown values
// while the audit log is slow. The refusal of a stored token still gets its
// entry, and an entry gives the number of the values that found no room.
func TestFloodNeverTakesTheRoomOfAStoredToken(t *testing.T) {
	t.Parallel()

	const flood = maxQueuedRefusals + 500

	store := newBlockedStore()
	rig := newRefusalRig(nil, store.recordingServerStore)
	rig.decorator.store = store

	refuseWith(t, rig.decorator, accesstoken.ReasonUnknown, "")
	<-store.started

	for range flood {
		refuseWith(t, rig.decorator, accesstoken.ReasonUnknown, "")
	}

	refuseWith(t, rig.decorator, accesstoken.ReasonRevoked, "tok-1")
	close(store.release)

	entries := rig.got()
	if len(entries) != 3 || entries[1].TokenID != "tok-1" {
		t.Fatalf("entries = %+v, want the first value, the stored token and the lost count", entries)
	}

	const want = "500 refusals of unknown values were not recorded one by one: the audit log was too slow, " +
		"or a write failed"
	if entries[2].Reason != want || entries[2].Validate() != nil {
		t.Fatalf("entry = %+v, want the reason %q", entries[2], want)
	}

	rig.decorator.flush(t.Context())

	if got := standsFor(t, rig.got()); got != flood+2 {
		t.Fatalf("the entries stand for %d refusals, want %d", got, flood+2)
	}
}

// TestLostCountSurvivesAFailedWrite proves that a count of lost refusals whose
// entry the store did not keep goes out later.
func TestLostCountSurvivesAFailedWrite(t *testing.T) {
	t.Parallel()

	rig := newRefusalRig(nil, newRecordingStore(errAuditDown))
	rig.decorator.queue.lost[namedLane] = 7
	rig.decorator.flush(t.Context())

	if got := rig.decorator.queue.unwritten(); got != 7 {
		t.Fatalf("%d refusals without an entry, want 7", got)
	}

	rig.store.err = nil
	rig.decorator.flush(t.Context())

	if got := standsFor(t, rig.got()); got != 7 {
		t.Fatalf("the entries stand for %d refusals, want 7", got)
	}
}

// endedCtxStore ends the context of a flush at its write number after.
type endedCtxStore struct {
	*recordingServerStore

	writes atomic.Int64
	after  int64
	end    context.CancelFunc
}

// AppendServer implements audit.ServerStore.
func (s *endedCtxStore) AppendServer(ctx context.Context, e audit.Entry) (audit.Entry, error) {
	if s.writes.Add(1) == s.after {
		s.end()
	}

	return s.recordingServerStore.AppendServer(ctx, e)
}

// TestFlushEndsWithItsContext flushes 200 counts, and the context ends at the
// fifth write. The flush stops there, and the log gives the number of the
// refusals that have no entry.
func TestFlushEndsWithItsContext(t *testing.T) {
	t.Parallel()

	const (
		tokens = 200
		writes = 5
	)

	r := newLimitRig(newRecordingStore(nil))

	for i := range tokens {
		for range 2 {
			r.refuse(t, "192.0.2.9", accesstoken.ReasonRevoked, fmt.Sprintf("tok-%d", i))
		}
	}

	r.got()

	var logs lockedBuffer

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	r.decorator.store = &endedCtxStore{
		recordingServerStore: r.store, writes: atomic.Int64{}, after: writes, end: cancel,
	}
	r.decorator.logger = slog.New(slog.NewTextHandler(&logs, nil))
	r.decorator.flush(ctx)

	if written := standsFor(t, r.got()) - tokens; written != writes {
		t.Fatalf("the flush wrote %d counts, want %d", written, writes)
	}

	if want := fmt.Sprintf("refusals=%d", tokens-writes); !strings.Contains(logs.String(), want) {
		t.Fatalf("log = %q, want %q", logs.String(), want)
	}
}

// TestFlushStopsAWriteThatDoesNotEnd flushes while a write to the audit log does
// not end, and two more refusals wait. The flush ends, the store sees the end of
// the write, the log gives all three refusals, and nothing writes later: the
// caller closes the store after the flush.
func TestFlushStopsAWriteThatDoesNotEnd(t *testing.T) {
	t.Parallel()

	store := newBlockedStore()
	rig := newRefusalRig(nil, store.recordingServerStore)
	rig.decorator.store = store

	var logs lockedBuffer

	rig.decorator.logger = slog.New(slog.NewTextHandler(&logs, nil))

	for i := range 3 {
		refuseWith(t, rig.decorator, accesstoken.ReasonRevoked, fmt.Sprintf("tok-%d", i))
	}

	<-store.started

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	rig.decorator.flush(ctx)
	close(store.release)

	if rig.decorator.queue.idle != nil {
		t.Fatal("the queue runs after the flush")
	}

	refuseWith(t, rig.decorator, accesstoken.ReasonRevoked, "tok-9")

	if n := len(rig.got()); n != 0 {
		t.Fatalf("%d entries, want none after the flush ended", n)
	}

	if !strings.Contains(logs.String(), "refusals=3") {
		t.Fatalf("log = %q, want refusals=3", logs.String())
	}
}

// stuckStore keeps the first entry. Each later write ends only with its context.
type stuckStore struct {
	*recordingServerStore

	writes atomic.Int64
	stuck  chan struct{}
}

// AppendServer implements audit.ServerStore.
func (s *stuckStore) AppendServer(ctx context.Context, e audit.Entry) (audit.Entry, error) {
	n := s.writes.Add(1)
	if n == 1 {
		return s.recordingServerStore.AppendServer(ctx, e)
	}

	if n == 2 {
		close(s.stuck)
	}

	<-ctx.Done()

	return audit.Entry{}, fmt.Errorf("stuck store: %w", ctx.Err())
}

// TestFlushStopsAWriteOfALostCount flushes while the write of a lost count does not
// end. The stop of the queue must end that write too, and the log must give the
// count.
func TestFlushStopsAWriteOfALostCount(t *testing.T) {
	t.Parallel()

	rig := newRefusalRig(nil, newRecordingStore(nil))
	store := &stuckStore{recordingServerStore: rig.store, writes: atomic.Int64{}, stuck: make(chan struct{})}
	rig.decorator.store = store
	rig.decorator.queue.lost[unknownLane] = 7

	var logs lockedBuffer

	rig.decorator.logger = slog.New(slog.NewTextHandler(&logs, nil))

	refuseWith(t, rig.decorator, accesstoken.ReasonRevoked, "tok-1")
	<-store.stuck

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	rig.decorator.flush(ctx)

	if rig.decorator.queue.idle != nil {
		t.Error("the queue runs after the flush")
	}

	if n := len(rig.got()); n != 1 {
		t.Errorf("%d entries, want only the one of the stored token", n)
	}

	if !strings.Contains(logs.String(), "refusals=7") {
		t.Errorf("log = %q, want refusals=7", logs.String())
	}
}

// panickingStore panics at its first writes.
type panickingStore struct {
	*recordingServerStore

	panics atomic.Int64
}

// AppendServer implements audit.ServerStore.
func (s *panickingStore) AppendServer(ctx context.Context, e audit.Entry) (audit.Entry, error) {
	if s.panics.Add(-1) >= 0 {
		panic("audit store: " + e.Reason)
	}

	return s.recordingServerStore.AppendServer(ctx, e)
}

// TestPanicInAWriteKeepsTheCounts sends ten refusals of one token, and then one in
// the next window, to a store that panics at that write. No request waits for the
// write, so only the audit can stop the panic. The entries stand for all eleven
// refusals, and the log does not hold the text of the panic.
func TestPanicInAWriteKeepsTheCounts(t *testing.T) {
	t.Parallel()

	for name, panics := range map[string]int64{"in the queue": 1, "in the queue and in the flush": 2} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			var logs lockedBuffer

			store := &panickingStore{recordingServerStore: newRecordingStore(nil), panics: atomic.Int64{}}
			rig := newLimitRig(store.recordingServerStore)
			rig.decorator.store = store
			rig.decorator.logger = slog.New(slog.NewTextHandler(&logs, nil))

			for range 10 {
				rig.refuse(t, "192.0.2.1", accesstoken.ReasonRevoked, "tok-1")
			}

			*rig.now = rig.now.Add(time.Hour)
			store.panics.Store(panics)
			rig.refuse(t, "192.0.2.1", accesstoken.ReasonRevoked, "tok-1")
			rig.decorator.flush(t.Context())

			if *rig.failures != int(panics) {
				t.Errorf("%d counted failures, want %d", *rig.failures, panics)
			}

			if strings.Contains(logs.String(), "audit store: ") {
				t.Errorf("log = %q, want no text of the panic", logs.String())
			}

			all := fmt.Sprintf("%+v %s", rig.got(), logs.String())
			if !strings.Contains(all, "10 further refusals") && !strings.Contains(all, "refusals=10") {
				t.Errorf("entries and log = %s, want the 10 refusals after the first entry", all)
			}
		})
	}
}

// TestPanicOutsideTheStoreDoesNotEndTheServer panics while the queue builds an
// entry, first for a count that a window left and then for the lost refusal.
func TestPanicOutsideTheStoreDoesNotEndTheServer(t *testing.T) {
	t.Parallel()

	rig := newLimitRig(newRecordingStore(nil))
	rig.refuse(t, "192.0.2.1", accesstoken.ReasonRevoked, "tok-1")
	rig.refuse(t, "192.0.2.1", accesstoken.ReasonRevoked, "tok-1")

	*rig.now = rig.now.Add(time.Hour)

	var calls atomic.Int64

	at := rig.decorator.now()
	rig.decorator.now = func() time.Time {
		// The first call is the one of the request.
		if n := calls.Add(1); n == 2 || n == 3 {
			panic("clock")
		}

		return at
	}

	rig.refuse(t, "192.0.2.2", accesstoken.ReasonRevoked, "tok-2")

	if *rig.failures != 2 {
		t.Errorf("%d counted failures, want 2", *rig.failures)
	}

	if n := rig.decorator.queue.unwritten(); n != 1 {
		t.Errorf("%d unwritten refusals, want 1", n)
	}
}

// TestRefusalWriteEndsAfterItsTimeout refuses a value while the audit log does
// not answer. The write ends by itself, so the next refusals get their turn.
func TestRefusalWriteEndsAfterItsTimeout(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		store := newBlockedStore()
		rig := newRefusalRig(nil, store.recordingServerStore)
		rig.decorator.store = store

		refuseWith(t, rig.decorator, accesstoken.ReasonRevoked, "tok-1")

		ctx, cancel := context.WithTimeout(t.Context(), 2*tokenRefusalWriteTimeout)
		defer cancel()

		if !rig.decorator.queue.wait(ctx) {
			t.Fatal("the write did not end")
		}

		if *rig.failures != 1 {
			t.Fatalf("%d counted failures, want 1", *rig.failures)
		}
	})
}

// TestEntryHoldsTheTimeOfTheRequest refuses a value while another write runs. Its
// entry must hold the time of the refusal, not the time of the write.
func TestEntryHoldsTheTimeOfTheRequest(t *testing.T) {
	t.Parallel()

	store := newBlockedStore()
	rig := newRefusalRig(nil, store.recordingServerStore)
	rig.decorator.store = store

	var now atomic.Int64

	rig.decorator.now = func() time.Time { return time.Unix(now.Load(), 0) }

	refuseWith(t, rig.decorator, accesstoken.ReasonRevoked, "tok-1")
	<-store.started

	now.Store(10)
	refuseWith(t, rig.decorator, accesstoken.ReasonRevoked, "tok-2")
	now.Store(99)
	close(store.release)

	if entries := rig.got(); len(entries) != 2 || !entries[1].At.Equal(time.Unix(10, 0)) {
		t.Fatalf("entries = %+v, want the second one at the time 10", entries)
	}
}

// TestQueueRunsAJobThatArrivesAtItsEnd adds a job after the goroutine found no
// more work and before it ends. The job must run now, not at the next refusal.
func TestQueueRunsAJobThatArrivesAtItsEnd(t *testing.T) {
	t.Parallel()

	q := newRefusalQueue(defaultDenialLimiter())
	q.lost[namedLane] = 1

	ran := false

	q.add(namedLane, func() {}, func(refusalLane, int) bool {
		q.add(unknownLane, func() { ran = true }, nil)

		return true
	})

	q.wait(t.Context())

	if !ran {
		t.Fatal("the job that arrived at the end did not run")
	}
}

// TestStoppedQueueStartsNoJob stops a queue while one job runs and one waits. The
// job that waits must not start, even with an ended context, and neither must a
// job that arrives later. Nothing writes a lost count either. Each refusal counts
// as unwritten.
func TestStoppedQueueStartsNoJob(t *testing.T) {
	t.Parallel()

	q := newRefusalQueue(defaultDenialLimiter())
	started := make(chan struct{})

	var ran, wrote atomic.Int64

	writeLost := func(refusalLane, int) bool {
		wrote.Add(1)

		return false
	}

	q.add(namedLane, func() {
		ctx, end := q.hold(t.Context())
		defer end()

		close(started)
		<-ctx.Done()
	}, writeLost)
	<-started

	job := func() { ran.Add(1) }
	q.add(namedLane, job, writeLost)
	q.stop(t.Context())
	q.countLost(namedLane)
	q.add(unknownLane, job, writeLost)
	q.wait(t.Context())

	if n := ran.Load(); n != 0 {
		t.Errorf("%d jobs started after the stop, want 0", n)
	}

	if n := wrote.Load(); n != 0 {
		t.Errorf("%d lost counts written after the stop, want 0", n)
	}

	if n := q.unwritten(); n != 3 {
		t.Errorf("%d unwritten refusals, want 3", n)
	}
}

// TestJobThatStartsDuringTheStopHasAnEndedContext takes the context of a job after
// the stop: the job left its lane before the stop, and asks for its context after
// it. The context must have ended, or the job writes to a store that is closed.
func TestJobThatStartsDuringTheStopHasAnEndedContext(t *testing.T) {
	t.Parallel()

	q := newRefusalQueue(defaultDenialLimiter())
	q.stop(t.Context())

	ctx, end := q.hold(t.Context())
	defer end()

	if ctx.Err() == nil {
		t.Error("a job got a live context after the stop")
	}
}

// TestJobOutlivesItsRequest ends the request before its job takes a context.
func TestJobOutlivesItsRequest(t *testing.T) {
	t.Parallel()

	request, done := context.WithCancel(t.Context())
	done()

	ctx, end := newRefusalQueue(defaultDenialLimiter()).hold(request)
	defer end()

	if err := ctx.Err(); err != nil {
		t.Errorf("the context of the job ended with the request: %v", err)
	}
}
