package proxy

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"opendustpan.org/opendustpan/pkg/jobproxy"
	"opendustpan.org/opendustpan/pkg/jobproxy/proxyrecord"
)

// DefaultRecordBuffer is the number of records that the job proxy keeps when
// the sink is slow or fails. When the buffer is full, the job proxy refuses
// new requests.
const DefaultRecordBuffer = 10000

// Errors of the records.
var (
	// ErrRecordsLost is the error of Close when a record or a request with no
	// record did not reach the sink.
	ErrRecordsLost = errors.New("the job proxy closed with records that the sink did not confirm")
	// ErrRecordsFull is the error for a request with no room for its records.
	ErrRecordsFull = errors.New("the records are full")
	// ErrRecordsRefused is the final error of a sink that takes no more records.
	ErrRecordsRefused = errors.New("the records are refused")
	// ErrRecordsEnded is the final error of a sink whose phase ended, and that takes no
	// late record any more.
	ErrRecordsEnded = errors.New("the phase of the records ended")
	// ErrRecordsLate is the error of a sink for a batch with a request that started after
	// the end of the phase. The job proxy then sends the records before that request in a
	// smaller batch.
	ErrRecordsLate = errors.New("a request started after the end of the phase")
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
	// ReasonRecordsUnavailable: a sink of the records stopped, so the job proxy does
	// not send the request.
	ReasonRecordsUnavailable Reason = Reason(proxyrecord.RecordReasonRecordsUnavailable)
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
	Part      proxyrecord.RecordPart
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
	// toServer is the host of the server.
	toServer
	// toServerNoRecord is the host of the server, for a request that has no record: the
	// buffer was full, or a sink refused the records.
	toServerNoRecord
)

// queued is a record in a queue. The record itself does not show the peer.
type queued struct {
	rec Record
	to  peer
	// size is recordBytes of rec. The queue sets it.
	size int
}

// Records is the sink of the records. The job proxy gives it the records in
// order, in batches of 1 to proxyrecord.MaxBatchRecords. After an error it gives the
// same batch again, with no other record in it. An error that wraps
// ErrRecordsRefused or ErrRecordsEnded is final: the job proxy gives no more
// records. ErrRecordsEnded stops all new requests. After ErrRecordsRefused, only a
// tunnel to the server can start. Write must not keep recs.
//
// End comes once, after the last Write. missing is the number of the records and of
// the requests with no record that no batch has, so 0 says that the records are complete.
// After an error the job proxy can call End again with the same number.
//
// Stopped comes once after a final error of Write, with that error. The job proxy already
// enforces the refusal then, so a sink that tells a person about the stop does it here
// and not in Write. A request that started before the stop can still get its answer. The
// close of the job proxy returns the error of Stopped. Stopped must not wait for that close.
type Records interface {
	Write(recs []Record) error
	Stopped(err error) error
	End(missing int64) error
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
// between them after a batch that hurry made.
const flushGap = 4

// flushLimit is the time after which close starts no more writes. The claim and its
// runner wait for the close.
const flushLimit = 30 * time.Second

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

	// wake tells drain that a record waits, or that hurry ran.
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
	// bytes is the sum of the sizes in waiting.
	bytes int
	// soon is true from a call of hurry until the last record that waits is in a
	// batch.
	soon bool
	// hurried is true when the last batch left because of hurry.
	hurried bool
	// final is the final error of the sink, or nil.
	final error
	// tell is the error of the sink from Stopped, or nil.
	tell error
	// lost counts the records that a final error lost.
	lost int
	// missed counts the requests with no record: refused ones, and tunnels to the server.
	missed int
	closed bool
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
		mu: sync.Mutex{}, used: 0, waiting: nil, held: 0, bytes: 0, soon: false, hurried: false,
		final: nil, tell: nil, lost: 0, missed: 0, closed: false,
	}

	q.wg.Go(q.drain)

	return q
}

// reserve takes n slots, or none. It returns ErrRecordsFull when the buffer has
// not enough free slots, the final error of the sink, and ErrClosed after close.
func (q *recordQueue) reserve(n int) error {
	q.mu.Lock()
	defer q.mu.Unlock()

	if err := q.stopped(); err != nil {
		return err
	}

	if q.used+n > q.size {
		return ErrRecordsFull
	}

	q.used += n

	return nil
}

// stopped returns the error that stops a new request, or nil. The caller holds the
// lock.
func (q *recordQueue) stopped() error {
	if q.closed {
		return ErrClosed
	}

	return q.final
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

	r.size = recordBytes(&r.rec)
	q.waiting = append(q.waiting, r)
	q.bytes += r.size
}

// drop gives back the slot of a record that the sink never takes. It is a loss, also for
// a connection to the server. Only an end after the end of the phase is none: its start
// is on the server, and the server shows that request with no end. The caller holds the
// lock.
func (q *recordQueue) drop(r *queued) {
	q.used--

	late := r.rec.Part == proxyrecord.PartEnd && errors.Is(q.final, ErrRecordsEnded)
	if !late {
		q.lost++
	}
}

// signal wakes drain.
func (q *recordQueue) signal() {
	select {
	case q.wake <- struct{}{}:
	default:
	}
}

// hurry asks for a batch that does not wait for the whole interval. It does not wait
// for the sink.
func (q *recordQueue) hurry() {
	q.mu.Lock()
	// A batch that the sink has now does not need another one.
	q.soon = len(q.waiting) > q.held
	q.mu.Unlock()

	q.signal()
}

// next returns the batch for the sink: the one that it did not take, or the
// first records that wait. It returns nil when no record waits.
func (q *recordQueue) next() []Record {
	q.mu.Lock()
	defer q.mu.Unlock()

	if q.held == 0 {
		q.hurried = q.soon
		size := 0

		for i := range q.waiting {
			size += q.waiting[i].size
			if i == proxyrecord.MaxBatchRecords || (i > 0 && size > maxBatchBytes) {
				break
			}

			q.held = i + 1
		}
	}

	batch := make([]Record, q.held)
	for i := range batch {
		batch[i] = q.waiting[i].rec
	}

	if q.held == len(q.waiting) {
		q.soon = false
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

	final, result := q.settle(err)
	if !final {
		return true, result
	}

	// The stop is set before the sink reports it. The lock is free so new
	// requests can see the final error while the sink writes the log.
	told := q.sink.Stopped(err)

	q.mu.Lock()
	defer q.mu.Unlock()

	q.tell = told

	return true, result
}

// settle keeps the answer err of the sink to the batch. It reports whether the answer
// stopped the queue for good, and returns the error for drain.
func (q *recordQueue) settle(err error) (bool, error) {
	q.mu.Lock()
	defer q.mu.Unlock()

	switch {
	case err == nil:
		for i := range q.held {
			q.bytes -= q.waiting[i].size
		}

		q.waiting = slices.Delete(q.waiting, 0, q.held)
		q.used -= q.held
		q.held = 0
	case errors.Is(err, ErrRecordsLate) && q.held > 1:
		// The sink took nothing of the batch. A half has the earlier requests, so a
		// few tries find the last record that the sink takes.
		q.held /= 2
	case errors.Is(err, ErrRecordsLate):
		// The records after this one are newer, so they are lost too.
		q.end(ErrRecordsRefused)
	case errors.Is(err, ErrRecordsRefused), errors.Is(err, ErrRecordsEnded):
		q.end(err)
	default:
		return false, fmt.Errorf("write the records: %w", err)
	}

	return q.final != nil, q.final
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

	q.waiting, q.held, q.bytes = nil, 0, 0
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
			gap := q.gap()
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

// gap returns the shortest time to the next batch. After a batch that did not come from
// hurry there is none, so hurry sends the records of a phase that ends at once. After
// one that did, it is a part of the interval: a step that opens many connections to the
// server must not fill the log of the phase with small batches.
func (q *recordQueue) gap() time.Duration {
	q.mu.Lock()
	defer q.mu.Unlock()

	if q.hurried {
		return q.interval / flushGap
	}

	return 0
}

// urgent reports whether the next batch must not wait for the interval: hurry ran, or
// the records fill a batch.
func (q *recordQueue) urgent() bool {
	q.mu.Lock()
	defer q.mu.Unlock()

	return q.soon || q.fills()
}

// full reports whether the records fill a batch.
func (q *recordQueue) full() bool {
	q.mu.Lock()
	defer q.mu.Unlock()

	return q.fills()
}

// fills reports whether the records that wait reach a limit of a batch. The caller
// holds the lock.
func (q *recordQueue) fills() bool {
	return len(q.waiting) >= proxyrecord.MaxBatchRecords || q.bytes > maxBatchBytes
}

// rest waits for d, or until early is true after a wake. It returns false when
// the queue closes first.
func (q *recordQueue) rest(d time.Duration, early func() bool) bool {
	t := time.NewTimer(d)
	defer t.Stop()

	// A queue with full batches must see the close too, so that close has its limit.
	select {
	case <-q.done:
		return false
	default:
	}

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

// miss counts a request with no record: a refused one, or a tunnel to the server.
//
// After the end of the phase no log shows a request, so it counts none.
func (q *recordQueue) miss() {
	q.mu.Lock()
	defer q.mu.Unlock()

	if !errors.Is(q.final, ErrRecordsEnded) {
		q.missed++
	}
}

// endTries is the number of the calls of End after errors that are not final.
const endTries = 3

// close flushes the records, and then tells the sink how many are missing. It returns
// ErrRecordsLost also when a request with no record was refused or let through: the
// runner operator must see each omission.
func (q *recordQueue) close() error {
	err := errors.Join(q.flush(), q.mark())
	if missing := q.missing(); missing > 0 && !errors.Is(err, ErrRecordsLost) {
		err = errors.Join(err, lostError(int(missing)))
	}

	return err
}

// missingLocked returns the number of the records and of the requests with no record
// that no batch has. The caller holds the lock.
func (q *recordQueue) missingLocked() int64 {
	return int64(q.lost) + int64(q.missed) + int64(len(q.waiting))
}

// missing returns the number of the records and of the requests with no record that no
// batch has.
func (q *recordQueue) missing() int64 {
	q.mu.Lock()
	defer q.mu.Unlock()

	return q.missingLocked()
}

// mark gives the sink the number of the missing records. After the end of the phase of
// the sink nothing takes it.
func (q *recordQueue) mark() error {
	q.mu.Lock()
	missing := q.missingLocked()
	over := errors.Is(q.final, ErrRecordsEnded)
	q.mu.Unlock()

	if over {
		return nil
	}

	for try := 1; ; try++ {
		err := q.sink.End(missing)
		if err == nil {
			return nil
		}

		final := errors.Is(err, ErrRecordsRefused) || errors.Is(err, ErrRecordsEnded)
		if final || try == endTries {
			return fmt.Errorf("end the records with %d missing: %w", missing, err)
		}

		t := time.NewTimer(q.retry)
		<-t.C
	}
}

// flush stops the goroutine and tries one write for each batch that is left. After
// flushLimit it starts no more writes. A write that runs then still ends in its own
// time. It returns ErrRecordsLost when the sink does not take them all.
func (q *recordQueue) flush() error {
	q.mu.Lock()
	q.closed = true
	q.mu.Unlock()

	close(q.done)

	limit := time.NewTimer(flushLimit)
	defer limit.Stop()

	q.wg.Wait()

	for {
		// The final error comes first: it dropped the records, so left does not count
		// them.
		if q.ended() {
			return q.loss()
		}

		select {
		case <-limit.C:
			if n := q.left(); n > 0 {
				return lostError(n)
			}

			return nil
		default:
		}

		found, err := q.write()
		if q.ended() {
			continue
		}

		if err != nil {
			return errors.Join(lostError(q.left()), err)
		}

		if !found {
			return nil
		}
	}
}

// left returns the number of records that wait.
func (q *recordQueue) left() int {
	q.mu.Lock()
	defer q.mu.Unlock()

	return len(q.waiting)
}

// loss returns the error of a queue with a final error that lost a record or a request
// with no record, with the error of Stopped, or nil.
func (q *recordQueue) loss() error {
	q.mu.Lock()
	defer q.mu.Unlock()

	missing := q.lost + q.missed
	if missing == 0 {
		return q.tell
	}

	return errors.Join(lostError(missing), q.final, q.tell)
}

// lostError returns ErrRecordsLost with the number of lost records.
func lostError(n int) error { return fmt.Errorf("%w: %d", ErrRecordsLost, n) }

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

			return qs.lockedEndedOr(err)
		}
	}

	return nil
}

// lockedEndedOr is endedOr for a caller that holds no lock.
func (qs recordQueues) lockedEndedOr(err error) error {
	qs.lock()
	defer qs.unlock()

	return qs.endedOr(err)
}

// endedOr returns ErrRecordsEnded when the phase of a sink ended, or err. No request
// passes after that end, but a tunnel to the server passes after the other errors. So the
// order of the sinks must not hide it. The caller holds each lock.
func (qs recordQueues) endedOr(err error) error {
	for _, q := range qs {
		if errors.Is(q.final, ErrRecordsEnded) {
			return q.final
		}
	}

	return err
}

// phaseEnded reports whether the phase of a sink ended.
func (qs recordQueues) phaseEnded() bool {
	qs.lock()
	defer qs.unlock()

	return qs.endedOr(nil) != nil
}

// miss counts, for each sink, a request with no record: a refused one, or a tunnel to
// the server.
func (qs recordQueues) miss() {
	for _, q := range qs {
		q.miss()
	}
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
		if err := q.stopped(); err != nil {
			return qs.endedOr(err)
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

// hurry asks each queue for a batch that does not wait for the whole interval.
func (qs recordQueues) hurry() {
	for _, q := range qs {
		q.hurry()
	}
}

// close closes each queue, also after an error of another one.
func (qs recordQueues) close() error {
	errs := make([]error, 0, len(qs))
	for _, q := range qs {
		errs = append(errs, q.close())
	}

	return errors.Join(errs...)
}
