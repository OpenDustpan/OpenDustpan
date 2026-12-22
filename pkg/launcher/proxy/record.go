package proxy

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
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
	// ErrRecordsEnded is the final error of a sink whose phase ended. A phase that
	// ends well gives it too: the connection that carried the end closes later.
	ErrRecordsEnded = errors.New("the phase of the records ended")
	// ErrClosed is the error for a request after Close.
	ErrClosed = errors.New("the job proxy is closed")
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

// serverSlots is the number of slots that only a connection to the barrier host
// can take. A step that fills the buffer cannot stop the calls of its launcher.
const serverSlots = 128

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

// peer is what a request goes to.
type peer int

const (
	// toHost is a host of the rules.
	toHost peer = iota
	// toServer is the barrier host.
	toServer
)

// queued is a record in a queue. The record itself does not show the peer.
type queued struct {
	rec Record
	to  peer
}

// Records is the sink of the records. The job proxy gives it the records in
// order, in batches of 1 to jobproxy.MaxBatchRecords. After an error it gives the
// same batch again, with no other record in it. An error that wraps
// ErrRecordsRefused or ErrRecordsEnded is final: the job proxy gives no more
// records, and it refuses each new request, but not a connection to the barrier
// host: the launcher must report the end of the phase. Write must not keep recs.
type Records interface {
	Write(recs []Record) error
}

// maxBatchBytes limits the bytes of a batch, as recordBytes counts them. The
// server takes a batch of 1 MiB.
const maxBatchBytes = 900 << 10

// recordBytes returns a number that is not smaller than the bytes of r in JSON.
func recordBytes(r *Record) int {
	const fixed = 512

	return fixed + jsonBytes(r.Method) + jsonBytes(r.Host) + jsonBytes(r.Path) + jsonBytes(r.RuleID)
}

// jsonBytes returns a number that is not smaller than the bytes of s in JSON: 1
// for a byte that JSON writes as it is, and 6 for each other byte.
func jsonBytes(s string) int {
	const escape = 6

	n := 0

	for i := range len(s) {
		c := s[i]
		if c <= ' ' || c >= 0x7f || strings.IndexByte(`"\<>&`, c) >= 0 {
			n += escape
		} else {
			n++
		}
	}

	return n
}

// flushGap divides the interval between two batches into the shortest time
// between them while a flush waits.
const flushGap = 4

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
	waiting []queued
	// held is the length of the batch that the sink did not take yet, at the
	// start of waiting, or 0.
	held int
	// queued and taken count all the records of put and of the sink.
	queued, taken int64
	// flushes counts the calls of flush that wait.
	flushes int
	// final is the final error of the sink, or nil.
	final error
	// lost is true when the final error of the sink lost a record.
	lost   bool
	closed bool
	// changed closes when taken or final changes. Each change makes a new one.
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
		mu: sync.Mutex{}, used: 0, waiting: nil, held: 0, queued: 0, taken: 0, flushes: 0, final: nil,
		lost: false, closed: false,
		changed: make(chan struct{}),
	}

	q.wg.Go(q.drain)

	return q
}

// reserve takes n slots, or none. It returns ErrRecordsFull when the buffer has
// not enough free slots, the final error of the sink, and ErrClosed after close. A
// connection to the server passes a final error and has slots of its own.
func (q *recordQueue) reserve(n int, to peer) error {
	q.mu.Lock()
	defer q.mu.Unlock()

	if err := q.stopped(to); err != nil {
		return err
	}

	size := q.size
	if to == toServer {
		size += serverSlots
	}

	if q.used+n > size {
		return ErrRecordsFull
	}

	q.used += n

	return nil
}

// stopped returns the error that stops a new request, or nil. The caller holds the
// lock.
func (q *recordQueue) stopped(to peer) error {
	switch {
	case q.closed:
		return ErrClosed
	case to == toServer:
		return nil
	default:
		return q.final
	}
}

// free gives back n slots that reserve took and put did not use.
func (q *recordQueue) free(n int) {
	q.mu.Lock()
	defer q.mu.Unlock()

	q.used -= n
}

// put queues a record for a slot that reserve gave. It never blocks.
func (q *recordQueue) put(r queued) {
	q.mu.Lock()
	q.add(r)
	q.mu.Unlock()

	q.signal()
}

// add queues a record. After a final error nothing takes it. The caller holds the
// lock.
func (q *recordQueue) add(r queued) {
	if q.final != nil {
		q.drop(&r)

		return
	}

	q.waiting = append(q.waiting, r)
	q.queued++
}

// drop gives back the slot of a record that the sink never takes. It is a loss,
// but for two kinds of record. A connection to the server has no request of a
// step. An end after the end of the phase has its start on the server, and the
// server shows that request with no end. The caller holds the lock.
func (q *recordQueue) drop(r *queued) {
	q.used--

	late := r.rec.Part == jobproxy.PartEnd && errors.Is(q.final, ErrRecordsEnded)
	if r.to != toServer && !late {
		q.lost = true
	}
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
		if q.final != nil {
			return q.final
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
			size += recordBytes(&q.waiting[i].rec)
			if i == jobproxy.MaxBatchRecords || (i > 0 && size > maxBatchBytes) {
				break
			}

			q.held = i + 1
		}
	}

	batch := make([]Record, q.held)
	for i := range batch {
		batch[i] = q.waiting[i].rec
	}

	return batch
}

// write gives the next batch to the sink. It returns false when no record
// waits.
func (q *recordQueue) write() (bool, error) {
	batch := q.next()
	if len(batch) == 0 {
		return false, nil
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
	case errors.Is(err, ErrRecordsRefused), errors.Is(err, ErrRecordsEnded):
		q.end(err)
	default:
		return true, fmt.Errorf("write the records: %w", err)
	}

	close(q.changed)
	q.changed = make(chan struct{})

	return true, q.final
}

// end keeps the final error of the sink and drops the records that wait. The
// caller holds the lock.
func (q *recordQueue) end(err error) {
	q.final = ErrRecordsRefused
	if errors.Is(err, ErrRecordsEnded) {
		q.final = ErrRecordsEnded
	}

	for i := range q.waiting {
		q.drop(&q.waiting[i])
	}

	q.waiting, q.held = nil, 0
}

// ended reports whether the sink gave its final error.
func (q *recordQueue) ended() bool {
	q.mu.Lock()
	defer q.mu.Unlock()

	return q.final != nil
}

// drain writes the batches in order until the queue closes or the sink gives a
// final error.
func (q *recordQueue) drain() {
	for {
		found, err := q.write()

		switch {
		case q.ended():
			return
		case err != nil:
			if !q.rest(q.retry, func() bool { return false }) {
				return
			}
		case found:
			// A flush does not wait for the whole interval, but it waits for a part of
			// it: a step that opens many connections to the server must not fill the
			// log of the phase with small batches.
			gap := q.interval / flushGap
			if !q.rest(gap, q.full) || !q.rest(q.interval-gap, q.urgent) {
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

// full reports whether the records fill a batch.
func (q *recordQueue) full() bool {
	q.mu.Lock()
	defer q.mu.Unlock()

	return len(q.waiting) >= jobproxy.MaxBatchRecords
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
	q.mu.Lock()
	q.closed = true
	q.mu.Unlock()

	close(q.done)
	q.wg.Wait()

	for {
		found, err := q.write()

		if q.ended() {
			return q.loss()
		}

		if err != nil {
			return errors.Join(ErrRecordsLost, err)
		}

		if !found {
			return nil
		}
	}
}

// loss returns the error of a queue with a final error that lost a record, or nil.
func (q *recordQueue) loss() error {
	q.mu.Lock()
	defer q.mu.Unlock()

	if !q.lost {
		return nil
	}

	return errors.Join(ErrRecordsLost, q.final)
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
func (qs recordQueues) reserve(n int, to peer) error {
	for i, q := range qs {
		if err := q.reserve(n, to); err != nil {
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

// start queues the start of a request for each sink, or for none. It returns an
// error when a sink stopped after the reserve: the request must then not go on.
func (qs recordQueues) start(r queued) error {
	qs.lock()
	defer qs.unlock()

	for _, q := range qs {
		if err := q.stopped(r.to); err != nil {
			return err
		}
	}

	for _, q := range qs {
		q.add(r)
		q.signal()
	}

	return nil
}

// lock takes the lock of each queue, always in the same order.
func (qs recordQueues) lock() {
	for _, q := range qs {
		q.mu.Lock()
	}
}

// unlock is the other half of lock.
func (qs recordQueues) unlock() {
	for _, q := range qs {
		q.mu.Unlock()
	}
}

// put queues a record for each sink.
func (qs recordQueues) put(r queued) {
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
