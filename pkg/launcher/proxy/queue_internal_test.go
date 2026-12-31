package proxy

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"opendustpan.org/opendustpan/pkg/jobproxy/proxyrecord"
)

const (
	queueRetry    = 3 * time.Second
	queueInterval = time.Second
)

var (
	errQueueSink = errors.New("the sink is down")
	errStopped   = errors.New("the sink cannot tell about the stop")
)

// queueSink keeps the IDs of each batch and answers with err.
type queueSink struct {
	mu      sync.Mutex
	err     error
	batches [][]int64
	// lateID is the first request that started after the end of the phase, or 0.
	lateID int64
	// ends are the numbers that End got, and endErrs its next answers.
	ends    []int64
	endErrs []error
	// onStop runs in Stopped, or is nil.
	onStop func(err error) error
}

func (s *queueSink) Stopped(err error) error {
	if s.onStop != nil {
		return s.onStop(err)
	}

	return nil
}

func (s *queueSink) End(missing int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.ends = append(s.ends, missing)

	if len(s.endErrs) == 0 {
		return nil
	}

	err := s.endErrs[0]
	s.endErrs = s.endErrs[1:]

	return err
}

func (s *queueSink) Write(recs []Record) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	ids := make([]int64, 0, len(recs))
	for i := range recs {
		ids = append(ids, recs[i].ID)
	}

	s.batches = append(s.batches, ids)

	if n := len(ids); s.lateID > 0 && n > 0 && ids[n-1] >= s.lateID {
		return ErrRecordsLate
	}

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

	sink := &queueSink{mu: sync.Mutex{}, err: err, batches: nil, lateID: 0, ends: nil, endErrs: nil, onStop: nil}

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

		e.q.put(queued{rec: r, to: toHost, size: 0})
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

		e.put(proxyrecord.MaxBatchRecords, "/a")

		got := e.sink.got()
		if len(got) != 2 || len(got[1]) != proxyrecord.MaxBatchRecords {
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

// TestQueueFullByBytes checks that records that reach the limit of the bytes do not
// wait for the interval: long paths must not fill the buffer.
//
// Guard under test: bytes in fills.
func TestQueueFullByBytes(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		e := newQueueEnv(t, 10, nil)

		e.put(1, "/a")
		e.put(1, strings.Repeat("a", maxBatchBytes*2/3))
		e.want("under the limit", []int64{1})
		e.put(1, strings.Repeat("a", maxBatchBytes*2/3))
		e.want("over the limit", []int64{1}, []int64{2})

		if err := e.q.close(); err != nil {
			t.Errorf("close = %v", err)
		}

		if e.q.bytes != 0 {
			t.Errorf("%d bytes counted in an empty queue", e.q.bytes)
		}
	})
}

// TestQueueHurry checks that hurry does not wait for the sink, that the next batch
// comes at once, and that one call makes only one early batch.
//
// Guards under test: soon in urgent, and the end of soon in next.
func TestQueueHurry(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		e := newQueueEnv(t, 10, nil)

		e.q.hurry()
		e.put(1, "/a")
		e.put(1, "/b")
		e.want("with no call since the record", []int64{1})

		e.q.hurry()
		synctest.Wait()
		e.want("after hurry", []int64{1}, []int64{2})

		e.put(1, "/c")
		e.wait(queueInterval - time.Millisecond)
		e.want("before the end of the next interval", []int64{1}, []int64{2})

		if err := e.q.close(); err != nil {
			t.Errorf("close = %v", err)
		}
	})
}

// TestQueueRefused checks that a final error stops the queue: no other batch, no
// place for a new request, and an error with the number of lost records at the close.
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

		if err := e.q.close(); !errors.Is(err, ErrRecordsLost) || !strings.Contains(err.Error(), "confirm: 1\n") {
			t.Errorf("close = %v, want %v with the number 1", err, ErrRecordsLost)
		}

		e.want("after the close", []int64{1})
	})
}

// stop is one call of Stopped: its error, and the answer of the queue to a new request in it.
type stop struct{ told, answer error }

// stopsOf runs a queue whose sink answers first and, from the close on, last. It returns the
// calls of Stopped.
func stopsOf(t *testing.T, first, last error) []stop {
	t.Helper()

	var stops []stop

	e := newQueueEnv(t, 10, first)
	e.sink.onStop = func(err error) error {
		stops = append(stops, stop{told: err, answer: e.q.reserve(1)})

		return errStopped
	}

	e.put(1, "/a")
	e.sink.answer(last)

	// The close must name the error of the sink that could not tell about the stop.
	if err := e.q.close(); !errors.Is(err, ErrRecordsLost) || errors.Is(err, errStopped) != (len(stops) > 0) {
		t.Errorf("close = %v after %d calls of Stopped, want %v", err, len(stops), ErrRecordsLost)
	}

	return stops
}

// TestQueueStopsBeforeItTells checks that the queue refuses each new request when it tells the
// sink about the stop, that it tells it once with the error of the sink, also in close, and
// that it does not tell it about an error that is not final.
//
// Guard under test: the order of settle and Stopped in write.
func TestQueueStopsBeforeItTells(t *testing.T) {
	t.Parallel()

	for name, tt := range map[string]struct{ first, last, want error }{
		"refused":              {ErrRecordsRefused, ErrRecordsRefused, ErrRecordsRefused},
		"the phase ended":      {ErrRecordsEnded, ErrRecordsEnded, ErrRecordsEnded},
		"a late record":        {ErrRecordsLate, ErrRecordsLate, ErrRecordsRefused},
		"refused in the close": {errQueueSink, ErrRecordsRefused, ErrClosed},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			synctest.Test(t, func(t *testing.T) {
				got := stopsOf(t, tt.first, tt.last)
				if len(got) != 1 || !errors.Is(got[0].told, tt.last) || !errors.Is(got[0].answer, tt.want) {
					t.Errorf(
						"calls of Stopped = %v, want one with %v that gives a new request %v",
						got,
						tt.last,
						tt.want,
					)
				}
			})
		})
	}

	synctest.Test(t, func(t *testing.T) {
		if got := stopsOf(t, errQueueSink, errQueueSink); len(got) != 0 {
			t.Errorf("calls of Stopped = %v after an error that is not final, want none", got)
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
		err  error
		part proxyrecord.RecordPart
		to   peer
		lost bool
	}{
		"refused, a refusal":         {ErrRecordsRefused, proxyrecord.PartRefused, toHost, true},
		"refused, an end":            {ErrRecordsRefused, proxyrecord.PartEnd, toHost, true},
		"refused, the server":        {ErrRecordsRefused, proxyrecord.PartStart, toServer, true},
		"late, a start":              {ErrRecordsLate, proxyrecord.PartStart, toServer, true},
		"ended, a start":             {ErrRecordsEnded, proxyrecord.PartStart, toHost, true},
		"ended, a refusal":           {ErrRecordsEnded, proxyrecord.PartRefused, toHost, true},
		"ended, an end":              {ErrRecordsEnded, proxyrecord.PartEnd, toHost, false},
		"ended, start to the server": {ErrRecordsEnded, proxyrecord.PartStart, toServer, true},
	} {
		// The record waits when the error comes, or comes after it.
		for _, before := range []error{nil, tt.err} {
			synctest.Test(t, func(t *testing.T) {
				var r queued
				r.rec.Part, r.to = tt.part, tt.to

				err := closeAfterFinal(t, r, tt.err, before)
				if errors.Is(err, ErrRecordsLost) != tt.lost || (err != nil) != tt.lost {
					t.Errorf("%s: close = %v, want lost %t", name, err, tt.lost)
				}
			})
		}
	}
}

// closeAfterFinal gives a queue the record r and the final error of its sink, and
// returns the error of its close. An error before comes before the record.
func closeAfterFinal(t *testing.T, r queued, final, before error) error {
	t.Helper()

	e := newQueueEnv(t, 10, final)

	if err := e.q.reserve(1); err != nil {
		t.Fatalf("reserve = %v", err)
	}

	if before != nil {
		e.q.mu.Lock()
		e.q.end(before)
		e.q.mu.Unlock()
	}

	e.q.put(r)
	synctest.Wait()

	if e.q.used != 0 {
		t.Errorf("%d slots in use, want 0", e.q.used)
	}

	return e.q.close()
}

// addFour adds four records with the IDs 1 to 4 in one step, so that they make one batch.
func (e *queueEnv) addFour() {
	e.t.Helper()

	for range 4 {
		if err := e.q.reserve(1); err != nil {
			e.t.Fatal(err)
		}
	}

	e.q.mu.Lock()
	defer e.q.mu.Unlock()

	for id := range int64(4) {
		var r Record

		r.ID = id + 1
		e.q.add(queued{rec: r, to: toHost, size: 0})
	}
}

// TestQueueLateRequest checks that one request after the end of the phase loses only the
// records from that request on.
//
// Guards under test: the smaller batch, and the final error for a batch of one record.
func TestQueueLateRequest(t *testing.T) {
	t.Parallel()

	for name, tt := range map[string]struct {
		lateID  int64
		batches [][]int64
		missing int64
	}{
		"the last request":  {4, [][]int64{{1, 2, 3, 4}, {1, 2}, {3, 4}, {3}, {4}}, 1},
		"the first request": {1, [][]int64{{1, 2, 3, 4}, {1, 2}, {1}}, 4},
	} {
		synctest.Test(t, func(t *testing.T) {
			e := newQueueEnv(t, 10, nil)
			e.sink.mu.Lock()
			e.sink.lateID = tt.lateID
			e.sink.mu.Unlock()

			stops := 0
			e.sink.onStop = func(error) error {
				stops++

				return nil
			}

			e.addFour()

			if err := e.q.close(); !errors.Is(err, ErrRecordsLost) {
				t.Errorf("%s: close = %v, want %v", name, err, ErrRecordsLost)
			}

			e.want(name, tt.batches...)

			// A smaller batch can still pass, so only the last answer is a stop.
			if stops != 1 {
				t.Errorf("%s: %d calls of Stopped, want 1", name, stops)
			}

			if want := []int64{tt.missing}; !slices.Equal(e.sink.ends, want) {
				t.Errorf("%s: end marks = %v, want %v", name, e.sink.ends, want)
			}
		})
	}
}

// TestQueueStops checks that a full buffer, a final error and a closed queue each stop
// a new request.
//
// Guards under test: the size in reserve, and stopped.
func TestQueueStops(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		e := newQueueEnv(t, 2, errQueueSink)
		e.put(2, "/a")

		if err := e.q.reserve(1); !errors.Is(err, ErrRecordsFull) {
			t.Errorf("reserve with a full buffer = %v, want %v", err, ErrRecordsFull)
		}

		e.sink.answer(ErrRecordsRefused)
		e.wait(queueRetry)

		if err := e.q.reserve(1); !errors.Is(err, ErrRecordsRefused) {
			t.Errorf("reserve after a final error = %v, want %v", err, ErrRecordsRefused)
		}

		if err := e.q.close(); !errors.Is(err, ErrRecordsLost) {
			t.Errorf("close = %v, want %v", err, ErrRecordsLost)
		}

		if err := e.q.reserve(1); !errors.Is(err, ErrClosed) {
			t.Errorf("reserve after close = %v, want %v", err, ErrClosed)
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

		if err := qs.reserve(2); !errors.Is(err, ErrRecordsFull) || wide.q.used != 0 {
			t.Errorf("reserve = %v with %d slots in use, want %v and none", err, wide.q.used, ErrRecordsFull)
		}

		if err := qs.reserve(1); err != nil {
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

		if err := qs.close(); err != nil {
			t.Errorf("close = %v", err)
		}
	})
}

// TestQueueHurryGap checks that hurry does not make more than four batches in one
// interval.
//
// Guard under test: gap in drain.
func TestQueueHurryGap(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		e := newQueueEnv(t, 100, nil)

		const steps = 40

		for range steps {
			e.put(1, "/a")
			e.q.hurry()
			e.wait(queueInterval / steps)
		}

		// The first batch does not wait.
		if got := len(e.sink.got()); got > flushGap+1 {
			t.Errorf("%d batches in one interval, want at most %d", got, flushGap+1)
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

// TestQueueHurryAgain checks that a second early batch waits for a part of the
// interval: a step can call hurry with each connection to the server.
//
// Guard under test: gap.
func TestQueueHurryAgain(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		e := newQueueEnv(t, 10, nil)

		e.put(1, "/a")

		for range 2 {
			e.put(1, "/b")
			e.q.hurry()
			synctest.Wait()
		}

		e.wait(queueInterval/flushGap - time.Millisecond)
		e.want("in the gap", []int64{1}, []int64{2})
		e.wait(time.Millisecond)
		e.want("after the gap", []int64{1}, []int64{2}, []int64{3})

		if err := e.q.close(); err != nil {
			t.Errorf("close = %v", err)
		}
	})
}

// slowSink takes each batch after a time.
type slowSink struct{ wait func() }

func (slowSink) End(int64) error { return nil }

func (slowSink) Stopped(error) error { return nil }

func (s slowSink) Write([]Record) error {
	s.wait()

	return nil
}

// TestQueueCloseEnds checks that a slow sink does not hold the close for each batch
// that is left, and that the error has the number of the records that stay.
//
// Guard under test: flushLimit in close.
func TestQueueCloseEnds(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		const batches = 10

		e := newQueueEnv(t, 5000, nil)
		e.q.sink = slowSink{wait: func() { e.wait(flushLimit/2 + time.Second) }}

		// Each record fills a batch.
		for range batches {
			if err := e.q.reserve(1); err != nil {
				t.Fatal(err)
			}

			var r Record
			r.Path = strings.Repeat("a", maxBatchBytes)
			e.q.put(queued{rec: r, to: toHost, size: 0})
		}

		// Two writes of 16 seconds fit before the limit ends the close.
		if err := e.q.close(); !errors.Is(err, ErrRecordsLost) || !strings.HasSuffix(err.Error(), ": 8") {
			t.Errorf("close = %v, want %v with the number 8", err, ErrRecordsLost)
		}
	})
}

// recordProxy returns a job proxy with only its queue and its time.
func recordProxy(q *recordQueue) *Proxy {
	p := new(Proxy)
	p.cfg.Now, p.queue = func() time.Time { return time.Time{} }, recordQueues{q}

	return p
}

// TestNoteKeepsTheLimit checks that the extra record of a failed handshake needs a
// free slot: a step can make such records with no end while the server is down.
//
// Guard under test: reserve in note.
func TestNoteKeepsTheLimit(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		e := newQueueEnv(t, 2, errQueueSink)
		p := recordProxy(e.q)

		for range 5 {
			p.note(new(Record))
		}

		if got := e.q.left(); got != 2 {
			t.Errorf("%d records in a buffer of 2", got)
		}

		if err := e.q.close(); !errors.Is(err, ErrRecordsLost) {
			t.Errorf("close = %v, want %v", err, ErrRecordsLost)
		}
	})
}

// begins reports whether a request to the peer to begins.
func begins(p *Proxy, to peer) bool {
	_, ok := p.begin(httptest.NewRecorder(), to)

	return ok
}

// TestOnlyTheServerPassesWithNoRecord checks each end of the records: a tunnel to the server
// goes on when the buffer is full or a sink refused the records, and no other request and
// no other error does. Such a tunnel counts as one missing request.
//
// Guards under test: passesWithNoRecord, and toServerNoRecord in start and in finish.
func TestOnlyTheServerPassesWithNoRecord(t *testing.T) {
	t.Parallel()

	for name, tt := range map[string]struct {
		slots  int
		final  error
		closed bool
		to     peer
		want   bool
	}{
		"a full buffer, the server":                     {0, nil, false, toServer, true},
		"a full buffer, a host":                         {0, nil, false, toHost, false},
		"refused records, the server":                   {10, ErrRecordsRefused, false, toServer, true},
		"refused records, a host":                       {10, ErrRecordsRefused, false, toHost, false},
		"the end of the phase, a server":                {10, ErrRecordsEnded, false, toServer, false},
		"the end of the phase, a full buffer, a server": {0, ErrRecordsEnded, false, toServer, false},
		"the end of the proxy, a server":                {10, nil, true, toServer, false},
	} {
		// The records stop before the request begins, or after it.
		for _, late := range []bool{false, true} {
			synctest.Test(t, func(t *testing.T) {
				checkNoRecord(t, name, noRecordCase{
					slots: tt.slots, final: tt.final, closed: tt.closed, to: tt.to, late: late, want: tt.want,
				})
			})
		}
	}
}

// noRecordCase is one case of TestOnlyTheServerPassesWithNoRecord.
type noRecordCase struct {
	slots  int
	final  error
	closed bool
	to     peer
	late   bool
	want   bool
}

func checkNoRecord(t *testing.T, name string, c noRecordCase) {
	t.Helper()

	e := newQueueEnv(t, c.slots, nil)
	p := recordProxy(e.q)
	p.closed = c.closed
	ok := beginNoRecord(p, e, c)

	want := c.want
	if c.late && errors.Is(c.final, ErrRecordsEnded) {
		want = false
	}

	if ok != want {
		t.Errorf("%s, late %v: the request goes on: %v, want %v", name, c.late, ok, want)
	}

	if ok {
		checkNoRecordCounts(t, name, c, e)
	}

	err := e.q.close()
	if err != nil && !errors.Is(err, ErrRecordsLost) {
		t.Errorf("%s: close = %v", name, err)
	}

	if ok && (err == nil || !strings.Contains(err.Error(), "confirm: 1")) {
		t.Errorf("%s, late %v: close = %v, want %v with the count 1", name, c.late, err, ErrRecordsLost)
	}
}

// stopNoRecord ends the queue with the final error of c.
func stopNoRecord(e *queueEnv, c noRecordCase) {
	if c.final == nil {
		return
	}

	e.q.mu.Lock()
	e.q.end(c.final)
	e.q.mu.Unlock()
}

// beginNoRecord runs begin, start and finish for c and reports whether the request went
// on.
func beginNoRecord(p *Proxy, e *queueEnv, c noRecordCase) bool {
	if !c.late {
		stopNoRecord(e, c)
	}

	rec := new(Record)

	to, ok := p.begin(httptest.NewRecorder(), c.to)
	if !ok {
		return false
	}

	if c.late {
		stopNoRecord(e, c)
	}

	ok = p.start(rec, &to)
	p.finish(rec, to)

	return ok
}

// checkNoRecordCounts checks the counts of a request that went on with no record.
func checkNoRecordCounts(t *testing.T, name string, c noRecordCase, e *queueEnv) {
	t.Helper()

	if e.q.missed == 1 && e.q.lost == 0 && e.q.used == 0 {
		return
	}

	t.Errorf("%s, late %v: %d missed, %d lost and %d slots in use, want 1, 0 and 0", name, c.late,
		e.q.missed, e.q.lost, e.q.used)
}

// checkEndWins ends the queue ended with the phase, after the other queue stopped for
// another reason, and checks that both ways into the queues give the end of the phase.
func checkEndWins(t *testing.T, stopped, ended *recordQueue) {
	t.Helper()

	qs := recordQueues{stopped, ended}

	qs.lock()
	ended.end(ErrRecordsEnded)
	qs.unlock()

	if err := qs.reserve(slotsPerRequest); !errors.Is(err, ErrRecordsEnded) {
		t.Errorf("reserve = %v, want %v", err, ErrRecordsEnded)
	}

	var rec Record
	if err := qs.start(queued{rec: rec, to: toServer, size: 0}); !errors.Is(err, ErrRecordsEnded) {
		t.Errorf("start = %v, want %v", err, ErrRecordsEnded)
	}

	if n := stopped.used + ended.used; n != 0 {
		t.Errorf("%d slots in use, want 0", n)
	}

	if err := errors.Join(stopped.close(), ended.close()); err != nil {
		t.Errorf("close = %v", err)
	}
}

// TestTheEndOfThePhaseWins checks that no tunnel to the server passes after the end of the
// phase of one sink, also when another sink stopped for a reason that lets it pass.
//
// Guards under test: endedOr in reserve and in start.
func TestTheEndOfThePhaseWins(t *testing.T) {
	t.Parallel()

	for name, tt := range map[string]struct {
		slots int
		stop  func(q *recordQueue)
	}{
		"the records are full":    {0, func(*recordQueue) {}},
		"the records are refused": {10, func(q *recordQueue) { q.end(ErrRecordsRefused) }},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			synctest.Test(t, func(t *testing.T) {
				stopped := newQueueEnv(t, tt.slots, nil).q

				stopped.mu.Lock()
				tt.stop(stopped)
				stopped.mu.Unlock()

				checkEndWins(t, stopped, newQueueEnv(t, 10, nil).q)
			})
		})
	}
}

// TestARequestWithNoRecordIsMissed checks that a request that the job proxy refuses for a
// full buffer counts as missing, and that nothing counts after the end of the phase.
//
// Guards under test: miss in begin and in note.
func TestARequestWithNoRecordIsMissed(t *testing.T) {
	t.Parallel()

	for name, call := range map[string]func(p *Proxy) bool{
		"begin": func(p *Proxy) bool { return begins(p, toHost) },
		"begin after Close began": func(p *Proxy) bool {
			p.closed = true

			return begins(p, toHost)
		},
		"note": func(p *Proxy) bool {
			p.note(new(Record))

			return false
		},
	} {
		synctest.Test(t, func(t *testing.T) {
			e := newQueueEnv(t, 0, nil)
			checkMissed(t, name, e, call, 1)
		})
		synctest.Test(t, func(t *testing.T) {
			e := newQueueEnv(t, 0, nil)

			e.q.mu.Lock()
			e.q.end(ErrRecordsEnded)
			e.q.mu.Unlock()

			checkMissed(t, name+" after the end", e, call, 0)
		})
	}
}

// checkMissed checks that call passes no request, and that the queue of e then counts want
// missing records.
func checkMissed(t *testing.T, name string, e *queueEnv, call func(p *Proxy) bool, want int) {
	t.Helper()

	if call(recordProxy(e.q)) {
		t.Errorf("%s: a request passed with no free slot", name)
	}

	if e.q.missed != want {
		t.Errorf("%s: %d missed, want %d", name, e.q.missed, want)
	}

	err := e.q.close()
	if want > 0 && !errors.Is(err, ErrRecordsLost) {
		t.Errorf("%s: close = %v, want %v", name, err, ErrRecordsLost)
	} else if want == 0 && err != nil {
		t.Errorf("%s: close = %v, want nil", name, err)
	}
}

// TestStartAndNoteCleanTheRecord checks that a value that a record must not have does
// not get into the buffer.
//
// Guards under test: cleanRecord in start and in note.
func TestStartAndNoteCleanTheRecord(t *testing.T) {
	t.Parallel()

	for name, add := range map[string]func(p *Proxy, r *Record){
		"start": func(p *Proxy, r *Record) { p.start(r, new(peer)) },
		"note":  (*Proxy).note,
	} {
		synctest.Test(t, func(t *testing.T) {
			// The sink takes nothing, so the record stays in the buffer.
			e := newQueueEnv(t, 2, errQueueSink)

			var r Record
			r.Method = strings.Repeat("M", 20<<10)
			add(recordProxy(e.q), &r)
			synctest.Wait()

			if got := e.q.waiting; len(got) != 1 || got[0].rec.Method != "" {
				t.Errorf("%s: %d records, or a method that a record must not have", name, len(got))
			}

			if err := e.q.close(); !errors.Is(err, ErrRecordsLost) {
				t.Errorf("%s: close = %v, want %v", name, err, ErrRecordsLost)
			}
		})
	}
}

// after waits for d on the fake clock.
func after(t *testing.T, d time.Duration) {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), d)
	defer cancel()

	<-ctx.Done()
}

// TestQueueHurryDuringABatch checks that hurry during the only batch does not let the
// next record pass the interval.
//
// Guard under test: held in hurry.
func TestQueueHurryDuringABatch(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		const slow = 20 * time.Millisecond

		var writes atomic.Int32

		e := newQueueEnv(t, 10, nil)
		e.q.sink = slowSink{wait: func() {
			writes.Add(1)
			after(t, slow)
		}}

		e.put(1, "/a")
		e.q.hurry()
		e.wait(slow)
		e.put(1, "/b")

		if got := writes.Load(); got != 1 {
			t.Errorf("%d batches in the interval, want 1", got)
		}

		if err := e.q.close(); err != nil {
			t.Errorf("close = %v", err)
		}
	})
}

// TestQueueCloseAfterALateRefusal checks that the close names the lost records when the
// sink gives its final error after the time limit of the close.
//
// Guard under test: the order of the checks in close.
func TestQueueCloseAfterALateRefusal(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		e := newQueueEnv(t, 10, nil)
		e.q.sink = refusingSink{wait: func() { after(t, flushLimit+time.Second) }}

		e.put(2, "/a")

		if err := e.q.close(); !errors.Is(err, ErrRecordsLost) || !strings.Contains(err.Error(), "confirm: 2\n") {
			t.Errorf("close = %v, want %v with the number 2", err, ErrRecordsLost)
		}
	})
}

// refusingSink refuses each batch for good after a time.
type refusingSink struct{ wait func() }

func (refusingSink) End(int64) error { return nil }

func (refusingSink) Stopped(error) error { return nil }

func (s refusingSink) Write([]Record) error {
	s.wait()

	return ErrRecordsRefused
}
