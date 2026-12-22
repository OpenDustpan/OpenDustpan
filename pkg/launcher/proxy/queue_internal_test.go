package proxy

import (
	"context"
	"encoding/json"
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
		if err := e.q.reserve(1, false); err != nil {
			e.t.Fatalf("reserve: %v", err)
		}

		e.last++
		var r Record
		r.ID, r.Path = e.last, path

		e.q.put(queued{rec: r, server: false})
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
		e.wait(queueInterval - time.Millisecond)
		e.want("at the end of the interval", []int64{1})

		e.put(jobproxy.MaxBatchRecords, "/a")

		got := e.sink.got()
		if len(got) != 2 || len(got[1]) != jobproxy.MaxBatchRecords {
			t.Fatalf("%d batches with a full batch in the interval, want 2", len(got))
		}

		e.wait(queueInterval)

		// Two paths of this length pass the limit of a batch together.
		e.put(3, strings.Repeat("a", maxBatchBytes*2/3))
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

		if err := e.q.reserve(1, false); !errors.Is(err, ErrRecordsRefused) {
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

// TestQueueFinalErrorLoss checks which records count as lost after a final error,
// for a record that waits and for one that comes later.
//
// Guards under test: drop, and add after a final error.
func TestQueueFinalErrorLoss(t *testing.T) {
	t.Parallel()

	for name, tt := range map[string]struct {
		err    error
		part   jobproxy.RecordPart
		server bool
		lost   bool
	}{
		"refused, a refusal":         {ErrRecordsRefused, jobproxy.PartRefused, false, true},
		"refused, an end":            {ErrRecordsRefused, jobproxy.PartEnd, false, true},
		"refused, the server":        {ErrRecordsRefused, jobproxy.PartEnd, true, false},
		"ended, a start":             {ErrRecordsEnded, jobproxy.PartStart, false, true},
		"ended, a refusal":           {ErrRecordsEnded, jobproxy.PartRefused, false, true},
		"ended, an end":              {ErrRecordsEnded, jobproxy.PartEnd, false, false},
		"ended, start to the server": {ErrRecordsEnded, jobproxy.PartStart, true, false},
	} {
		for _, waits := range []bool{true, false} {
			synctest.Test(t, func(t *testing.T) {
				e := newQueueEnv(t, 10, tt.err)

				var r queued
				r.rec.Part, r.server = tt.part, tt.server

				if !waits {
					e.q.mu.Lock()
					e.q.end(tt.err)
					e.q.mu.Unlock()
				}

				if err := e.q.reserve(1, true); err != nil {
					t.Fatalf("%s: reserve = %v", name, err)
				}

				e.q.put(r)
				synctest.Wait()

				if e.q.used != 0 {
					t.Errorf("%s: %d slots in use, want 0", name, e.q.used)
				}

				if err := e.q.close(); errors.Is(err, ErrRecordsLost) != tt.lost || (err != nil) != tt.lost {
					t.Errorf("%s, waits %t: close = %v, want lost %t", name, waits, err, tt.lost)
				}
			})
		}
	}
}

// TestQueueServerSlots checks that a full buffer and a final error stop the
// requests of the steps and not a connection to the server, and that a closed
// queue stops both.
//
// Guards under test: serverSlots in reserve, and stopped.
func TestQueueServerSlots(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		e := newQueueEnv(t, 2, errQueueSink)
		e.put(2, "/a")

		if err := e.q.reserve(1, false); !errors.Is(err, ErrRecordsFull) {
			t.Errorf("a step with a full buffer = %v, want %v", err, ErrRecordsFull)
		}

		if err := e.q.reserve(serverSlots, true); err != nil {
			t.Errorf("the server with a full buffer = %v", err)
		}

		if err := e.q.reserve(1, true); !errors.Is(err, ErrRecordsFull) {
			t.Errorf("the server with no slot left = %v, want %v", err, ErrRecordsFull)
		}

		e.q.free(serverSlots)
		e.sink.answer(ErrRecordsRefused)
		e.wait(queueRetry)

		if err := e.q.reserve(1, true); err != nil {
			t.Errorf("the server after a final error = %v", err)
		}

		if err := e.q.close(); !errors.Is(err, ErrRecordsLost) {
			t.Errorf("close = %v, want %v", err, ErrRecordsLost)
		}

		for _, server := range []bool{true, false} {
			if err := e.q.reserve(1, server); !errors.Is(err, ErrClosed) {
				t.Errorf("reserve after close, server %t = %v, want %v", server, err, ErrClosed)
			}
		}
	})
}

// TestQueuesAllOrNone checks that a request that one sink cannot take keeps no
// slot and no start in the queue of another sink.
//
// Guards under test: the free in recordQueues.reserve, and stopped in start.
func TestQueuesAllOrNone(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		wide, narrow := newQueueEnv(t, 10, nil), newQueueEnv(t, 1, nil)
		qs := recordQueues{wide.q, narrow.q}

		if err := qs.reserve(2, false); !errors.Is(err, ErrRecordsFull) || wide.q.used != 0 {
			t.Errorf("reserve = %v with %d slots in use, want %v and none", err, wide.q.used, ErrRecordsFull)
		}

		if err := qs.reserve(1, false); err != nil {
			t.Fatal(err)
		}

		narrow.q.mu.Lock()
		narrow.q.end(ErrRecordsRefused)
		narrow.q.mu.Unlock()

		var r queued
		if err := qs.start(r); !errors.Is(err, ErrRecordsRefused) {
			t.Errorf("start = %v, want %v", err, ErrRecordsRefused)
		}

		synctest.Wait()

		if got := wide.sink.got(); len(got) != 0 {
			t.Errorf("the other sink got %v, want nothing", got)
		}

		r.server = true
		if err := qs.start(r); err != nil {
			t.Errorf("start of a connection to the server = %v", err)
		}

		if err := qs.close(); err != nil {
			t.Errorf("close = %v", err)
		}
	})
}

// TestQueueCloseEndsFlush checks that a flush ends when the queue closes.
//
// Guard under test: done in waitFor.
func TestQueueCloseEndsFlush(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		e := newQueueEnv(t, 10, errQueueSink)
		e.put(1, "/a")

		flushed := make(chan error, 1)

		go func() { flushed <- e.q.flush(t.Context()) }()

		synctest.Wait()

		if err := e.q.close(); !errors.Is(err, ErrRecordsLost) {
			t.Errorf("close = %v, want %v", err, ErrRecordsLost)
		}

		if err := <-flushed; !errors.Is(err, ErrRecordsLost) {
			t.Errorf("flush = %v, want %v", err, ErrRecordsLost)
		}
	})
}

// TestQueueFlushGap checks that flushes do not make more than four batches in one
// interval.
//
// Guard under test: gap in drain.
func TestQueueFlushGap(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		e := newQueueEnv(t, 100, nil)
		began := time.Now()

		for range 2*flushGap + 1 {
			e.put(1, "/a")

			if err := e.q.flush(t.Context()); err != nil {
				t.Fatal(err)
			}
		}

		if took := time.Since(began); took < 2*queueInterval {
			t.Errorf("%d batches took %v, want at least %v", 2*flushGap+1, took, 2*queueInterval)
		}

		if err := e.q.close(); err != nil {
			t.Errorf("close = %v", err)
		}
	})
}

// TestRecordBytes checks the count of the bytes of a record against its JSON form.
func TestRecordBytes(t *testing.T) {
	t.Parallel()

	for _, path := range []string{
		"/v1/items", strings.Repeat("/%3C", 512), strings.Repeat("&", 100), strings.Repeat("\"", 100),
		strings.Repeat("\u2028", 100), strings.Repeat("\x00", 100), strings.Repeat("\xff", 100),
	} {
		raw, err := json.Marshal(path)
		if err != nil {
			t.Fatal(err)
		}

		if got := jsonBytes(path); got < len(raw)-2 {
			t.Errorf("jsonBytes(%.10q...) = %d, want at least %d", path, got, len(raw)-2)
		}
	}

	if got := jsonBytes("/v1/a-b_c.d~%3C"); got != 15 {
		t.Errorf("jsonBytes of a usual path = %d, want 15", got)
	}
}

// TestEnterAfterClose checks that no request starts after Close, which waits for the
// requests one time.
//
// Guard under test: closed in enter. The closed queues refuse the request too.
func TestEnterAfterClose(t *testing.T) {
	t.Parallel()

	p := new(Proxy)
	p.closed = true

	if err := p.enter(); !errors.Is(err, ErrClosed) {
		t.Errorf("enter = %v, want %v", err, ErrClosed)
	}
}
