package proxy

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"opendustpan.org/opendustpan/pkg/jobproxy"
)

// DefaultRecordBuffer is the number of records that the job proxy keeps when
// the sink is slow or fails. When the buffer is full, the job proxy refuses
// new requests.
const DefaultRecordBuffer = 10000

// Errors of the records.
var (
	// ErrRecordsLost is the error of Close when records were in the buffer that
	// the sink did not take.
	ErrRecordsLost = errors.New("the job proxy closed with records that the sink did not take")
	// ErrRecordsFull is the error for a request with no room for its records.
	ErrRecordsFull = errors.New("the records are full")
	// ErrRecordsRefused is the final error of a sink that takes no more records.
	ErrRecordsRefused = errors.New("the records are refused")
)

// Reason is the fixed reason of a record. A record holds a Reason, never the
// text of a library error.
type Reason string

// The reasons of a record. The reasons of jobproxy.Match keep their own
// spelling.
const (
	// ReasonNone is the reason of a request that passed.
	ReasonNone Reason = ""
	// ReasonBadTarget: the CONNECT target is not a valid host and port.
	ReasonBadTarget Reason = "bad-target"
	// ReasonBadRequest: the request is not a request that the job proxy
	// serves.
	ReasonBadRequest Reason = "bad-request"
	// ReasonNoRuleHost: no proxy rule names the host and the port.
	ReasonNoRuleHost Reason = Reason(jobproxy.ReasonNoRuleHost)
	// ReasonNoRuleMatched: no proxy rule allows the method and the path.
	ReasonNoRuleMatched Reason = Reason(jobproxy.ReasonNoRuleMatched)
	// ReasonPathNotCanonical: the path is not canonical.
	ReasonPathNotCanonical Reason = Reason(jobproxy.ReasonPathNotCanonical)
	// ReasonAuthOverHTTP: the request would send a credential in plain HTTP.
	ReasonAuthOverHTTP Reason = Reason(jobproxy.ReasonPlainHTTPInjection)
	// ReasonHostMismatch: the SNI, the Host header or :authority is not the
	// host of the CONNECT.
	ReasonHostMismatch Reason = "host-mismatch"
	// ReasonModeNotAllowed: the mode of the proxy rule does not serve this
	// kind of request.
	ReasonModeNotAllowed Reason = "mode-not-allowed"
	// ReasonGuardRefused: the outbound guard refused an address of the host.
	ReasonGuardRefused Reason = "guard-refused"
	// ReasonResolveFailed: the host did not resolve.
	ReasonResolveFailed Reason = "resolve-failed"
	// ReasonDialFailed: the connection to the host failed.
	ReasonDialFailed Reason = "dial-failed"
	// ReasonTLSVersion pairs a fixed flag with the host and port in Host.
	ReasonTLSVersion Reason = "tls-version-refused --tls12-destinations"
	// ReasonUpstreamFailed: the host did not give a valid response.
	ReasonUpstreamFailed Reason = "upstream-failed"
	// ReasonAuthUnavailable: the credential of the proxy rule is not
	// available or is not valid.
	ReasonAuthUnavailable Reason = "credential-unavailable"
	// ReasonAuthInResponse: the response holds a form of the credential.
	ReasonAuthInResponse Reason = "credential-in-response"
	// ReasonEncodedResponse: the response of a proxy rule with a credential
	// has a content encoding, which the scan cannot read.
	ReasonEncodedResponse Reason = "encoded-response"
	// ReasonBodyTooLarge: the request body is over the limit.
	ReasonBodyTooLarge Reason = "body-too-large"
	// ReasonTooBusy: the job proxy has too many connections.
	ReasonTooBusy Reason = "too-busy"
	// ReasonTimeout: a time limit ended the request.
	ReasonTimeout Reason = "timeout"
	// ReasonRecordsUnavailable: the server did not take the records that wait, so
	// the job proxy does not connect the step to the server.
	ReasonRecordsUnavailable Reason = Reason(jobproxy.RecordReasonRecordsUnavailable)
)

// slotsPerRequest is the number of records that one request can make: a start
// and an end.
const slotsPerRequest = 2

// Record is one part of the record of one request. An allowed request has a
// start, which is in the buffer before the job proxy connects to the host, and
// an end. A refused request has one part. A record holds no header, no body, no
// query value, no credential and no text of a library error.
type Record struct {
	// ID counts the requests of the job proxy from 1. The start and the end of a
	// request have the same ID.
	ID        int64
	Part      jobproxy.RecordPart
	Job       string
	Phase     string
	Unit      string
	Operation jobproxy.Operation
	Mode      jobproxy.Mode
	Method    string
	Host      string
	// Path is the path of the request when it is canonical, and empty
	// otherwise.
	Path    string
	RuleID  string
	Allowed bool
	Reason  Reason
	Status  int
	Bytes   int64
	Time    time.Time
}

// Records is the sink of the records. The job proxy gives it the records in
// order, in batches of 1 to jobproxy.MaxBatchRecords. After an error it gives the
// same batch again, with no other record in it. An error that wraps
// ErrRecordsRefused is final: the job proxy gives no more records, and it refuses
// each new request. Write must not keep recs.
type Records interface {
	Write(recs []Record) error
}

// maxBatchBytes limits the bytes of a batch, as recordBytes counts them. The
// server takes a batch of 1 MiB.
const maxBatchBytes = 900 << 10

// recordBytes returns a number that is not smaller than the bytes of r in JSON.
// The JSON form of one byte of a path has at most 6 bytes.
func recordBytes(r *Record) int {
	const (
		fixed  = 512
		escape = 6
	)

	return fixed + escape*(len(r.Method)+len(r.Host)+len(r.Path)+len(r.RuleID))
}

// recordQueue is the bounded buffer between the requests and the sink. A
// request reserves the slots of its records before it does any work, so no
// request passes without room for them. A record keeps its slot until the sink
// took it.
type recordQueue struct {
	sink Records
	size int
	// retry is the wait after an error of the sink, and interval the wait after a
	// batch that the sink took.
	retry    time.Duration
	interval time.Duration

	// wake tells drain that a record waits or that a flush began.
	wake chan struct{}
	done chan struct{}
	wg   sync.WaitGroup

	mu sync.Mutex
	// used counts the slots that a request reserved or a record keeps.
	used    int
	waiting []Record
	// held is the length of the batch that the sink did not take yet, at the
	// start of waiting, or 0.
	held int
	// queued and taken count all the records of put and of the sink.
	queued, taken int64
	// flushes counts the calls of flush that wait.
	flushes int
	refused bool
	// changed closes when taken or refused changes. Each change makes a new one.
	changed chan struct{}
}

// queueConfig is the configuration of a recordQueue.
type queueConfig struct {
	sink     Records
	size     int
	retry    time.Duration
	interval time.Duration
}

// newRecordQueue starts the goroutine that writes the records to the sink.
func newRecordQueue(cfg queueConfig) *recordQueue {
	q := &recordQueue{
		sink: cfg.sink, size: cfg.size, retry: cfg.retry, interval: cfg.interval,
		wake: make(chan struct{}, 1), done: make(chan struct{}), wg: sync.WaitGroup{},
		mu: sync.Mutex{}, used: 0, waiting: nil, held: 0, queued: 0, taken: 0, flushes: 0, refused: false,
		changed: make(chan struct{}),
	}

	q.wg.Go(q.drain)

	return q
}

// reserve takes n slots, or none. It returns ErrRecordsFull when the buffer has
// not enough free slots, and ErrRecordsRefused after a final error of the sink.
func (q *recordQueue) reserve(n int) error {
	q.mu.Lock()
	defer q.mu.Unlock()

	if q.refused {
		return ErrRecordsRefused
	}

	if q.used+n > q.size {
		return ErrRecordsFull
	}

	q.used += n

	return nil
}

// free gives back n slots that reserve took and put did not use.
func (q *recordQueue) free(n int) {
	q.mu.Lock()
	defer q.mu.Unlock()

	q.used -= n
}

// put queues a record for a slot that reserve gave. It never blocks.
func (q *recordQueue) put(r Record) {
	q.mu.Lock()
	q.waiting = append(q.waiting, r)
	q.queued++
	q.mu.Unlock()

	q.signal()
}

// signal wakes drain.
func (q *recordQueue) signal() {
	select {
	case q.wake <- struct{}{}:
	default:
	}
}

// flush waits until the sink took each record that is in the buffer now. It
// returns the error of ctx when that takes too long.
func (q *recordQueue) flush(ctx context.Context) error {
	q.mu.Lock()
	defer q.mu.Unlock()

	target := q.queued

	q.flushes++
	defer func() { q.flushes-- }()

	q.signal()

	for q.taken < target {
		if q.refused {
			return ErrRecordsRefused
		}

		changed := q.changed

		q.mu.Unlock()

		err := waitFor(ctx, changed, q.done)

		q.mu.Lock()

		if err != nil {
			return err
		}
	}

	return nil
}

// waitFor waits until changed closes. It returns an error when ctx or the queue
// ends first.
func waitFor(ctx context.Context, changed, done <-chan struct{}) error {
	select {
	case <-changed:
		return nil
	case <-done:
		return ErrRecordsLost
	case <-ctx.Done():
		return fmt.Errorf("wait for the records: %w", context.Cause(ctx))
	}
}

// next returns the batch for the sink: the one that it did not take, or the
// first records that wait. It returns nil when no record waits.
func (q *recordQueue) next() []Record {
	q.mu.Lock()
	defer q.mu.Unlock()

	if q.held == 0 {
		size := 0

		for i := range q.waiting {
			size += recordBytes(&q.waiting[i])
			if i == jobproxy.MaxBatchRecords || (i > 0 && size > maxBatchBytes) {
				break
			}

			q.held = i + 1
		}
	}

	return slices.Clone(q.waiting[:q.held])
}

// write gives the next batch to the sink. It returns false when no record
// waits.
func (q *recordQueue) write() (bool, error) {
	batch := q.next()
	if len(batch) == 0 {
		return false, nil
	}

	if q.isRefused() {
		return true, ErrRecordsRefused
	}

	err := q.sink.Write(batch)

	q.mu.Lock()
	defer q.mu.Unlock()

	switch {
	case err == nil:
		q.waiting = slices.Delete(q.waiting, 0, q.held)
		q.used -= q.held
		q.taken += int64(q.held)
		q.held = 0
	case errors.Is(err, ErrRecordsRefused):
		q.refused = true
	default:
		return true, fmt.Errorf("write the records: %w", err)
	}

	close(q.changed)
	q.changed = make(chan struct{})

	if q.refused {
		return true, ErrRecordsRefused
	}

	return true, nil
}

// isRefused reports whether the sink gave its final error.
func (q *recordQueue) isRefused() bool {
	q.mu.Lock()
	defer q.mu.Unlock()

	return q.refused
}

// drain writes the batches in order until the queue closes or the sink refuses
// the records.
func (q *recordQueue) drain() {
	for {
		found, err := q.write()

		switch {
		case errors.Is(err, ErrRecordsRefused):
			return
		case err != nil:
			if !q.rest(q.retry, func() bool { return false }) {
				return
			}
		case found:
			if !q.rest(q.interval, q.urgent) {
				return
			}
		default:
			select {
			case <-q.done:
				return
			case <-q.wake:
			}
		}
	}
}

// urgent reports whether the next batch must not wait for the interval: a flush
// waits, or the records fill a batch.
func (q *recordQueue) urgent() bool {
	q.mu.Lock()
	defer q.mu.Unlock()

	return q.flushes > 0 || len(q.waiting) >= jobproxy.MaxBatchRecords
}

// rest waits for d, or until early is true after a wake. It returns false when
// the queue closes first.
func (q *recordQueue) rest(d time.Duration, early func() bool) bool {
	t := time.NewTimer(d)
	defer t.Stop()

	for !early() {
		select {
		case <-q.done:
			return false
		case <-t.C:
			return true
		case <-q.wake:
		}
	}

	return true
}

// close stops the goroutine and tries one write for each batch that is left. It
// returns ErrRecordsLost when the sink does not take them all.
func (q *recordQueue) close() error {
	close(q.done)
	q.wg.Wait()

	for {
		found, err := q.write()
		if err != nil {
			return errors.Join(ErrRecordsLost, err)
		}

		if !found {
			return nil
		}
	}
}

// recordQueues gives each record to every sink. Each sink has its own queue, so a
// server that does not answer does not hold back the lines of the job log.
type recordQueues []*recordQueue

// newRecordQueues starts one queue for each sink.
func newRecordQueues(cfg Config) recordQueues {
	qs := make(recordQueues, 0, len(cfg.Records))
	for _, sink := range cfg.Records {
		qs = append(qs, newRecordQueue(queueConfig{
			sink: sink, size: cfg.RecordBuffer, retry: cfg.RecordRetry, interval: cfg.RecordInterval,
		}))
	}

	return qs
}

// reserve takes n slots in each queue, or none.
func (qs recordQueues) reserve(n int) error {
	for i, q := range qs {
		if err := q.reserve(n); err != nil {
			qs[:i].free(n)

			return err
		}
	}

	return nil
}

// free gives back n slots of each queue.
func (qs recordQueues) free(n int) {
	for _, q := range qs {
		q.free(n)
	}
}

// put queues a record for each sink.
func (qs recordQueues) put(r Record) {
	for _, q := range qs {
		q.put(r)
	}
}

// flush waits until every sink took each record that is in its buffer now.
func (qs recordQueues) flush(ctx context.Context) error {
	for _, q := range qs {
		if err := q.flush(ctx); err != nil {
			return err
		}
	}

	return nil
}

// close closes each queue, also after an error of another one.
func (qs recordQueues) close() error {
	errs := make([]error, 0, len(qs))
	for _, q := range qs {
		errs = append(errs, q.close())
	}

	return errors.Join(errs...)
}
