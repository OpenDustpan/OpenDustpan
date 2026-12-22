package proxy

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"opendustpan.org/opendustpan/pkg/jobproxy"
)

const (
	queueRetry    = 3 * time.Second
	queueInterval = time.Second
)

var errQueueSink = errors.New("the sink is down")

// queueSink keeps the IDs of each batch and answers with err.
type queueSink struct {
	mu      sync.Mutex
	err     error
	batches [][]int64
}

func (s *queueSink) Write(recs []Record) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	ids := make([]int64, 0, len(recs))
	for i := range recs {
		ids = append(ids, recs[i].ID)
	}

	s.batches = append(s.batches, ids)

	return s.err
}

func (s *queueSink) answer(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.err = err
}

func (s *queueSink) got() [][]int64 {
	s.mu.Lock()
	defer s.mu.Unlock()

	return slices.Clone(s.batches)
}

// queueEnv is a queue in a synctest bubble with its sink.
type queueEnv struct {
	t    *testing.T
	q    *recordQueue
	sink *queueSink
	last int64
}

func newQueueEnv(t *testing.T, size int, err error) *queueEnv {
	t.Helper()

	sink := &queueSink{mu: sync.Mutex{}, err: err, batches: nil}

	return &queueEnv{
		t: t, sink: sink, last: 0,
		q: newRecordQueue(queueConfig{sink: sink, size: size, retry: queueRetry, interval: queueInterval}),
	}
}

// put adds n records with the next IDs and the path, and lets the queue work.
func (e *queueEnv) put(n int, path string) {
	e.t.Helper()

	for range n {
		if err := e.q.reserve(1); err != nil {
			e.t.Fatalf("reserve: %v", err)
		}

		e.last++
		var r Record
		r.ID, r.Path = e.last, path

		e.q.put(r)
	}

	synctest.Wait()
}

// wait moves the fake clock and lets the queue work.
func (e *queueEnv) wait(d time.Duration) {
	e.t.Helper()

	ctx, cancel := context.WithTimeout(e.t.Context(), d)
	defer cancel()

	<-ctx.Done()
	synctest.Wait()
}

// want checks the batches that the sink got.
func (e *queueEnv) want(when string, batches ...[]int64) {
	e.t.Helper()

	if got := e.sink.got(); !slices.EqualFunc(got, batches, slices.Equal[[]int64]) {
		e.t.Errorf("%s: batches = %v, want %v", when, got, batches)
	}
}

// TestQueueKeepsTheBatchOnRetry checks that a batch that the sink did not take
// comes again with the same records, after the retry time, also when new records
// wait. The server compares a batch that it got before with the same number.
//
// Guard under test: held in recordQueue.
func TestQueueKeepsTheBatchOnRetry(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		e := newQueueEnv(t, 10, errQueueSink)

		e.put(1, "/a")
		e.put(2, "/b")
		e.want("before the retry", []int64{1})

		e.wait(queueRetry)
		e.want("after the retry", []int64{1}, []int64{1})

		e.sink.answer(nil)
		e.wait(queueRetry)
		e.wait(queueInterval)
		e.want("after the sink is back", []int64{1}, []int64{1}, []int64{1}, []int64{2, 3})

		if err := e.q.close(); err != nil {
			t.Errorf("close = %v", err)
		}
	})
}

// TestQueueWaitsBetweenBatches checks that records collect for the interval, that
// a full batch does not wait, and that a batch has a limit of records and of
// bytes.
func TestQueueWaitsBetweenBatches(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		e := newQueueEnv(t, 5000, nil)

		e.put(1, "/a")
		e.put(2, "/a")
		e.want("in the interval", []int64{1})

		e.put(jobproxy.MaxBatchRecords, "/a")

		got := e.sink.got()
		if len(got) != 2 || len(got[1]) != jobproxy.MaxBatchRecords {
			t.Fatalf("%d batches with a full batch in the interval, want 2", len(got))
		}

		e.wait(queueInterval)

		// Two paths of this length pass the limit of a batch together.
		e.put(3, strings.Repeat("a", maxBatchBytes/10))
		e.wait(3 * queueInterval)

		for _, b := range e.sink.got()[3:] {
			if len(b) != 1 {
				t.Errorf("a batch has %d long records, want 1", len(b))
			}
		}

		if err := e.q.close(); err != nil {
			t.Errorf("close = %v", err)
		}
	})
}

// TestQueueFlush checks that a flush does not wait for the interval, that it
// returns only when the sink took each record, and that its context ends it.
func TestQueueFlush(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		e := newQueueEnv(t, 10, nil)

		if err := e.q.flush(t.Context()); err != nil {
			t.Errorf("flush of an empty queue = %v", err)
		}

		e.put(1, "/a")
		e.put(1, "/b")

		short, stop := context.WithTimeout(t.Context(), queueInterval/2)
		defer stop()

		if err := e.q.flush(short); err != nil {
			t.Errorf("flush in the interval = %v", err)
		}

		e.want("after the flush", []int64{1}, []int64{2})

		e.sink.answer(errQueueSink)
		e.put(1, "/c")

		ctx, cancel := context.WithTimeout(t.Context(), queueRetry-time.Second)
		defer cancel()

		if err := e.q.flush(ctx); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("flush with a sink that is down = %v, want the end of the context", err)
		}

		if err := e.q.close(); !errors.Is(err, ErrRecordsLost) {
			t.Errorf("close = %v, want %v", err, ErrRecordsLost)
		}
	})
}

// TestQueueRefused checks that a final error stops the queue: no other batch, no
// place for a new request, no wait in a flush, and an error at the close.
func TestQueueRefused(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		e := newQueueEnv(t, 10, ErrRecordsRefused)

		e.put(1, "/a")
		e.wait(10 * queueRetry)
		e.want("after a final error", []int64{1})

		if err := e.q.reserve(1); !errors.Is(err, ErrRecordsRefused) {
			t.Errorf("reserve = %v, want %v", err, ErrRecordsRefused)
		}

		if err := e.q.flush(t.Context()); !errors.Is(err, ErrRecordsRefused) {
			t.Errorf("flush = %v, want %v", err, ErrRecordsRefused)
		}

		if err := e.q.close(); !errors.Is(err, ErrRecordsLost) {
			t.Errorf("close = %v, want %v", err, ErrRecordsLost)
		}

		e.want("after the close", []int64{1})
	})
}

// TestQueueRefusedDuringFlush checks that a final error ends a flush that waits.
func TestQueueRefusedDuringFlush(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		e := newQueueEnv(t, 10, errQueueSink)
		e.put(1, "/a")

		flushed := make(chan error, 1)

		go func() { flushed <- e.q.flush(t.Context()) }()

		synctest.Wait()
		e.sink.answer(ErrRecordsRefused)

		if err := <-flushed; !errors.Is(err, ErrRecordsRefused) {
			t.Errorf("flush = %v, want %v", err, ErrRecordsRefused)
		}

		if err := e.q.close(); !errors.Is(err, ErrRecordsLost) {
			t.Errorf("close = %v, want %v", err, ErrRecordsLost)
		}
	})
}
