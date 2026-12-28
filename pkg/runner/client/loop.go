// Package client is the runner side of the runner protocol: the loop that
// polls for work, renews the claim after a third of the lease of the pool,
// sends a heartbeat every runner.HeartbeatEvery and stops the work when the
// server says that the claim is lost. It signs each call with the key of the
// runner, and replaces the key when the server asks for it.
//
// The loop holds no expiry that the server did not send, and no lease that
// the pool did not set.
//
// The answer to a claim holds a handoff token. When an answer has more bytes than
// its Content-Length, net/http writes these bytes to the default logger of the
// package log. This package does not change that logger, because it belongs to the
// program: a program that uses net/http for the calls must send its default
// logger to a place that keeps no text, for example log.SetOutput(io.Discard).
package client

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"math/big"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/pkg/launcher/session"
	"opendustpan.org/opendustpan/pkg/runner"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// Errors of the loop. An answer of the server wraps the sentinel of its
// code, and an *Error.
var (
	// ErrClaimLost reports the code claim-lost, or a claim that the server
	// does not know any more: the work stops.
	ErrClaimLost = errors.New("the claim of the runner is lost")
	// ErrClaimRefused reports the code claim-overlap: the server refused the
	// claim of the job because it shares an address with an accepted claim, and
	// blocked the job. The job stops, calls no provider step and is not retried.
	ErrClaimRefused = errors.New("the server refused the claim of the job")
	// ErrRetired reports the code retired: the server retired the runner.
	ErrRetired = errors.New("the runner is retired")
	// ErrBadProof reports the code bad-proof: the server does not accept the
	// key of the runner.
	ErrBadProof = errors.New("the server does not accept the proof of the runner")
	// ErrNotFound reports the code not-found.
	ErrNotFound = errors.New("the server does not know the object")
	// ErrRateLimited reports the code rate-limited. The loop waits for the
	// Retry-After of the answer.
	ErrRateLimited = errors.New("the server limits the rate of the runner")
	// ErrUnavailable reports a call with no answer, or the code unavailable.
	ErrUnavailable = errors.New("the server is not available")
	// ErrRefused reports an answer of 400 or above that no other sentinel
	// names.
	ErrRefused = errors.New("the server refused the call")
	// ErrCanceled reports a cancel of the work, from a renewal or a
	// heartbeat.
	ErrCanceled = errors.New("the work is canceled")
	// ErrInvalid reports a configuration or an answer that the client refuses.
	ErrInvalid = errors.New("the runner client input is not valid")
	// ErrAnswerTooLarge reports an answer body above maxAnswer. It wraps
	// ErrInvalid.
	ErrAnswerTooLarge = fmt.Errorf("%w: the answer body is too large", ErrInvalid)
)

// Error is the error body of an answer, with its status.
type Error struct {
	Status     int
	Code       string
	Message    string
	RetryAfter time.Duration
	codeLength int
	// supported is the checked range of releases that the server accepts, with
	// the code version-unsupported, or "".
	supported string
}

// Error returns the status, the code and the message of the answer. A code
// that is not a code of the runner protocol is printed as "unknown", never the
// code from the server. With the code version-unsupported, the text has the
// range of releases that the server accepts, before the message.
func (e *Error) Error() string {
	code := e.Code
	if !isProtocolCode(code) {
		code = unknownCode
	}

	if e.supported != "" {
		code += ", and accepts the releases " + e.supported
	}

	return fmt.Sprintf("the server answered %d %s: %s", e.Status, code, e.Message)
}

// Is matches the sentinel of the code of e. The code is matched as the server
// sent it: a code with a control or format character is not a protocol code.
func (e *Error) Is(target error) bool {
	// A status of 500 or more is a server fault: back off and keep the work,
	// whatever the code. A proxy or a broken server must not end the loop with
	// a forged body; a terminal code comes with its own 4xx status.
	if e.Status >= statusServerError {
		return target == ErrUnavailable
	}

	// A 429 with a code that is not a code of the runner protocol waits for
	// the delay and polls again: the loop treats it as rate-limited and the
	// log records code=unknown, never the code from the server.
	if e.Status == statusTooManyRequests && !isProtocolCode(e.Code) {
		return target == ErrRateLimited || target == ErrUnavailable
	}

	if target == ErrUnavailable {
		return e.Code == protocol.ErrorRateLimited || e.Code == protocol.ErrorUnavailable
	}
	if target == ErrRefused {
		return !isProtocolCode(e.Code) || !isMappedSentinelCode(e.Code)
	}

	return sentinelForCode(e.Code) == target
}

func sentinelForCode(code string) error {
	switch code {
	case protocol.ErrorClaimLost:
		return ErrClaimLost
	case protocol.ErrorClaimOverlap:
		return ErrClaimRefused
	case protocol.ErrorRetired:
		return ErrRetired
	case protocol.ErrorBadProof:
		return ErrBadProof
	case protocol.ErrorNotFound:
		return ErrNotFound
	case protocol.ErrorRateLimited:
		return ErrRateLimited
	case protocol.ErrorUnavailable:
		return ErrUnavailable
	default:
		return nil
	}
}

func isMappedSentinelCode(code string) bool {
	switch code {
	case protocol.ErrorClaimLost, protocol.ErrorClaimOverlap, protocol.ErrorRetired, protocol.ErrorBadProof,
		protocol.ErrorNotFound, protocol.ErrorRateLimited, protocol.ErrorUnavailable:
		return true
	default:
		return false
	}
}

// Limits of the loop.
const (
	// maxWait caps each wait of the loop that the server asks for, the
	// shortest claim lease.
	maxWait = runner.MinLease
	// pollGrace is the time that a poll has after its longest wait for the
	// answer to arrive.
	pollGrace = 10 * time.Second
	// retryWait is the wait after a rate limit with no Retry-After.
	retryWait = 5 * time.Second
	// minBackoff and maxBackoff bound the wait after a poll that got no
	// answer or a status of 500 or more. The wait doubles after each failure
	// and has a random part, so that many runners do not poll again at the
	// same time.
	minBackoff = time.Second
	maxBackoff = 30 * time.Second
	// maxDoublings is the count of failures after which the upper bound of
	// the backoff is maxBackoff: minBackoff doubled 5 times is above it. The
	// bound keeps the shift small.
	maxDoublings = 5
	// minRenewEvery is the shortest time between two renewals.
	minRenewEvery = time.Second
	// maxOperation is the longest operation ID that the loop puts in a path.
	maxOperation = 128
	// maxAnswer is the largest answer body that the loop reads. The answers
	// of poll, renew and heartbeat are small JSON documents, at most
	// protocol.MaxBody. A larger body comes from a hostile or broken server
	// or proxy. The loop reads the body stream itself, at most maxAnswer+1
	// bytes, and refuses a body above maxAnswer before it decodes it, so that
	// one answer cannot use up the memory of the runner. A transport cannot
	// skip this bound: it gives a stream, not the read body.
	maxAnswer = protocol.MaxBody
)

// Transport sends one request of the runner protocol and returns the answer.
// It returns an error only when it got no answer. It follows no redirect: the
// proof of a request is for one path of one server.
type Transport interface {
	Do(ctx context.Context, req *session.Request) (*Answer, error)
}

// Answer is the answer of the server to one request. The loop reads at most
// maxAnswer+1 bytes of Body and closes it.
type Answer struct {
	Status int
	// RetryAfter is the value of the header Retry-After, or 0.
	RetryAfter time.Duration
	// Body is the body stream of the answer. Nil is an empty body.
	Body io.ReadCloser
}

// The method and the statuses of the protocol that the loop reads. The
// domain imports no HTTP code; the transport is an adapter.
const (
	methodPost            = "POST"
	statusNoContent       = 204
	statusOK              = 200
	statusBadRequest      = 400
	statusTooManyRequests = 429
	statusServerError     = 500
)

// operationPattern is the allowlist of an operation ID in a path.
var operationPattern = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// Handler runs one claimed phase or sweep. Its context ends when the claim is
// lost, when a cancel arrives or when the loop ends. It returns when the work
// ends. The loop calls it on several goroutines at the same time, at most
// Config.Concurrency, and never twice at the same time for one operation.
//
// The context also ends with ErrClaimLost when no renewal of the runner succeeds
// for one lease. The loop learns only from a renewal that the launcher renews its
// own claim, so this can also stop work whose launcher still reaches the server.
type Handler func(ctx context.Context, work protocol.Work) error

// Config is the configuration of a loop.
type Config struct {
	// Server is the base URL of the server: http or https, with a host.
	Server string
	// Transport sends the requests to Server. It is required.
	Transport Transport
	// RunnerID is the ID of the runner, the subject of its proofs.
	RunnerID string
	// Key is the current key of the runner.
	Key ed25519.PrivateKey
	// NextKey is the key of a rotation that did not complete before a restart,
	// or empty. It needs Keys. Do not swap it with Key: the loop would rotate
	// from the new key back to the old one, and the server would accept that. A
	// damaged next key is dropped with a log record.
	NextKey ed25519.PrivateKey
	// Keys stores the keys of a rotation. Nil means that the loop never rotates
	// its key: the runner must join again when the key is older than
	// runner.MaxKeyAge.
	Keys KeyStore
	// Release is the release of the runner, as major.minor.patch.
	Release string
	// Lease is the lease of the pool of the runner, from the join answer,
	// from runner.MinLease to runner.MaxLease. The renewals of a claim use
	// only the lease that the claim and the answers to its renewals carry. A
	// claim with another lease writes a log record.
	Lease time.Duration
	// Concurrency is the number of claims that the loop runs at a time, from 1
	// to runner.MaxConcurrency: the concurrency of the join answer, or less.
	// Zero takes runner.DefaultConcurrency.
	Concurrency int
	// Wait is the longest wait of one poll, at most protocol.MaxPollWait.
	// Zero takes protocol.MaxPollWait.
	Wait time.Duration
	// BeforePoll runs before each poll, before the loop signs it: for example a
	// check that the host can start its sandbox. The loop does not poll while it
	// runs, and does not poll after an error: it writes a log record, waits with the
	// backoff of a failed poll and calls it again. The heartbeats and the running
	// claims go on. Its context ends when the loop drains or stops, and it must then
	// return. The loop sets no other time limit. Nil runs nothing.
	BeforePoll func(ctx context.Context) error
	// Ticker makes a ticker with the period d. It returns the channel and
	// the function that stops it. Nil takes time.Ticker.
	Ticker func(d time.Duration) (<-chan time.Time, func())
	// Now returns the time of a proof. Nil takes time.Now.
	Now func() time.Time
	// Random returns a number from 0 to n-1, for the random part of a
	// backoff. Nil takes crypto/rand.
	Random func(n int64) int64
	// Logger receives one record for each event of the loop, and each refused
	// answer of the server. Nil uses slog.Default, so that no refusal is dropped
	// without a caller choice.
	Logger *slog.Logger
}

// Loop is the poll loop of one runner. It has one open poll at most, and runs
// up to Config.Concurrency phases or sweeps at a time. Make it with New and call
// Run once.
type Loop struct {
	cfg  Config
	log  *slog.Logger
	keys *keyRing
	// storeFree holds one value while a call of the key store runs.
	storeFree chan struct{}

	// slots holds one value for the open poll and for each claim that runs.
	slots chan struct{}

	mu       sync.Mutex
	claims   map[string]*claim
	draining bool
	// endBeforePoll ends the context of the call of Config.BeforePoll that runs
	// now. It is nil when none runs.
	endBeforePoll context.CancelFunc
	// refusal is the error that Run returns after the running claims end: the
	// answer to a heartbeat that the loop does not accept. It is nil for a drain.
	refusal error
	// held is the number of slots of claims. It is above len(claims) while a
	// new claim of an operation waits for the end of the claim before.
	held int
}

// claim is one claim that the loop runs.
type claim struct {
	operation string
	stop      context.CancelCauseFunc
	// done is closed when the handler and the renewals of the claim ended.
	done chan struct{}
}

// New checks cfg and returns the loop. It returns an error that wraps
// ErrInvalid for a key that is not an ed25519 key, a lease outside
// runner.MinLease to runner.MaxLease, a concurrency above runner.MaxConcurrency, a server URL that is not http or https
// with a host, or a missing runner ID, release or transport.
func New(cfg Config) (*Loop, error) {
	if err := checkIdentity(cfg); err != nil {
		return nil, err
	}

	if err := checkLimits(cfg); err != nil {
		return nil, err
	}

	if cfg.Wait == 0 {
		cfg.Wait = protocol.MaxPollWait
	}

	if cfg.Concurrency == 0 {
		cfg.Concurrency = runner.DefaultConcurrency
	}

	if cfg.Ticker == nil {
		cfg.Ticker = realTicker
	}

	log := cfg.Logger
	if log == nil {
		log = slog.Default()
	}

	if cfg.Random == nil {
		cfg.Random = CryptoRandom(rand.Reader, log)
	}

	// The current key may still work, so a damaged next key does not stop the
	// runner. The loop would repeat its rotation until the current key expires.
	if len(cfg.NextKey) != 0 && !wholeKey(cfg.NextKey) {
		log.Error("the next key of the runner is damaged: the runner continues with its current key")
		cfg.NextKey = nil
	}

	return &Loop{
		cfg: cfg, log: log, keys: newKeyRing(cfg.Key, cfg.NextKey), storeFree: make(chan struct{}, 1),
		slots: make(chan struct{}, cfg.Concurrency),
		mu:    sync.Mutex{}, claims: map[string]*claim{}, draining: false, refusal: nil, held: 0,
		endBeforePoll: nil,
	}, nil
}

// checkIdentity checks the key, the runner ID, the release and the transport
// of cfg.
func checkIdentity(cfg Config) error {
	if !wholeKey(cfg.Key) {
		return fmt.Errorf("%w: the key of the runner is not an ed25519 key", ErrInvalid)
	}

	if len(cfg.NextKey) != 0 && cfg.Keys == nil {
		return fmt.Errorf("%w: the next key of the runner has no key store", ErrInvalid)
	}

	if cfg.RunnerID == "" || cfg.Release == "" {
		return fmt.Errorf("%w: the runner ID and the release are required", ErrInvalid)
	}

	if cfg.Transport == nil {
		return fmt.Errorf("%w: the transport is required", ErrInvalid)
	}

	return nil
}

// checkLimits checks the lease, the concurrency, the server URL and the poll
// wait of cfg.
func checkLimits(cfg Config) error {
	if cfg.Lease < runner.MinLease || cfg.Lease > runner.MaxLease {
		return fmt.Errorf("%w: the lease must be from %v to %v", ErrInvalid, runner.MinLease, runner.MaxLease)
	}

	if cfg.Concurrency < 0 || cfg.Concurrency > runner.MaxConcurrency {
		return fmt.Errorf("%w: the concurrency must be from 0 to %d", ErrInvalid, runner.MaxConcurrency)
	}

	u, err := url.Parse(cfg.Server)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return fmt.Errorf("%w: the server URL is not an http or https URL with a host", ErrInvalid)
	}

	if cfg.Wait < 0 || cfg.Wait > protocol.MaxPollWait {
		return fmt.Errorf("%w: the poll wait must be from 0 to %v", ErrInvalid, protocol.MaxPollWait)
	}

	return nil
}

// Run makes a loop from cfg and runs it.
func Run(ctx context.Context, cfg Config, handle Handler) error {
	l, err := New(cfg)
	if err != nil {
		return err
	}

	return l.Run(ctx, handle)
}

func realTicker(d time.Duration) (<-chan time.Time, func()) {
	t := time.NewTicker(d)

	return t.C, t.Stop
}

// CryptoRandom returns the random source of a backoff that reads r: a
// function that returns a number from 0 to n-1. New takes it with
// crypto/rand.Reader when Config.Random is nil. The function returns 0 for n
// below 1. When r fails, it returns the upper bound n-1, so that the backoff
// takes its longest wait and does not poll faster, and writes a log record to
// log that names the error.
func CryptoRandom(r io.Reader, log *slog.Logger) func(n int64) int64 {
	return func(n int64) int64 {
		if n < 1 {
			return 0
		}

		v, err := rand.Int(r, big.NewInt(n))
		if err != nil {
			log.Warn("the random source failed: the backoff takes its upper bound",
				errorAttr("error", err), slog.Int64("upper", n-1))

			return n - 1
		}

		return v.Int64()
	}
}

// Run polls for work and calls handle for each claim until ctx ends, the
// server retires the runner, the server refuses the key or an answer, or the
// runner drains. It returns nil when the caller cancels ctx or the runner
// drains. When the deadline of ctx passes, it returns an error that wraps
// context.DeadlineExceeded. It returns the error that ends the loop
// otherwise. A claim that is lost stops its work and the loop goes on. A claim
// that the server refuses (ErrClaimRefused) ends that job as blocked, and the
// loop goes on and polls for the next job.
//
// To stop in two steps, call Drain first, and end ctx when the work that still
// runs must stop too. When the loop ends because it refused an answer to a poll
// or to a heartbeat, it takes no more work, and returns after the running claims
// end: the refused answer says nothing about them. When the server does not accept the runner
// any more, the running claims stop at once.
//
// Each wait of the loop is at most runner.MinLease (30 s), so that one wait
// never outlasts the shortest claim lease. A Retry-After above that cap
// writes a log record with the asked wait and the cap, and the loop waits for
// the cap.
func (l *Loop) Run(ctx context.Context, handle Handler) error {
	ctx, stop := context.WithCancelCause(ctx)
	defer stop(nil)

	// Before the first poll: after a restart only the server knows whether it
	// has the next key.
	l.repeatRotation(ctx)

	var wg sync.WaitGroup

	wg.Go(func() { l.heartbeats(ctx, stop) })

	var work sync.WaitGroup

	err := l.pollLoop(ctx, stop, &work, handle)

	// The server does not accept the runner for any claim after these answers.
	if !refusesRunner(err) {
		l.finishWork(ctx, &work)

		// The loop can end during the wait, for example with a retired runner.
		if err == nil {
			err = l.ended(ctx)
		}
	}

	stop(err)
	work.Wait()
	wg.Wait()

	if errors.Is(err, errStopped) {
		return nil
	}

	return err
}

// refusesRunner reports whether err is an answer after which the server accepts
// no request of the runner, so no renewal of a claim either.
func refusesRunner(err error) bool {
	e, found := errors.AsType[*Error](err)

	return errors.Is(err, ErrRetired) || errors.Is(err, ErrBadProof) ||
		(found && e.Code == protocol.ErrorKeyExpired)
}

// Drain makes the loop take no more work. Run then returns nil after the running
// claims end. An open poll ends first, after Config.Wait and pollGrace at most:
// the server can have given it a claim, and the loop runs that claim. A wait of
// the loop after a failed poll or a failed check also ends first, after maxWait at
// most. The context of a running Config.BeforePoll ends at once.
func (l *Loop) Drain() {
	l.endAfterWork(nil)
}

// finishWork waits for the running claims. The end of ctx stops them.
func (l *Loop) finishWork(ctx context.Context, work *sync.WaitGroup) {
	if n := len(l.running()); n > 0 && ctx.Err() == nil {
		l.log.InfoContext(ctx, "the loop takes no more work and waits for the running claims",
			slog.Int("claims", n))
	}

	work.Wait()
}

// running returns the claims that run now, in the order of their operations.
func (l *Loop) running() []*claim {
	l.mu.Lock()
	defer l.mu.Unlock()

	return slices.SortedFunc(maps.Values(l.claims), func(a, b *claim) int {
		return strings.Compare(a.operation, b.operation)
	})
}

// freeSlots returns the number of claims that the loop can still take.
func (l *Loop) freeSlots() int {
	l.mu.Lock()
	defer l.mu.Unlock()

	return cap(l.slots) - l.held
}

// takeSlot waits for a free slot. It returns the error that ends the loop.
func (l *Loop) takeSlot(ctx context.Context) error {
	select {
	case l.slots <- struct{}{}:
	case <-ctx.Done():
	}

	return l.ended(ctx)
}

// pollLoop is the main loop. It returns the error that ends the loop, and leaves
// the running claims in work.
func (l *Loop) pollLoop(
	ctx context.Context, stop context.CancelCauseFunc, work *sync.WaitGroup, handle Handler,
) error {
	failures := 0

	for {
		// The loop never polls for work that it has no slot for.
		if err := l.takeSlot(ctx); err != nil {
			return err
		}

		// Each turn checks the drain first, also after a poll with no work.
		l.mu.Lock()
		draining, refusal := l.draining, l.refusal
		l.mu.Unlock()

		if draining {
			l.log.InfoContext(ctx, "the runner drains: the loop ends")

			return refusal
		}

		w, found, end := l.tryPoll(ctx, &failures)
		if end != nil {
			return end
		}

		if !found {
			<-l.slots

			continue
		}

		l.startWork(ctx, stop, work, w, handle)
	}
}

// tryPoll runs Config.BeforePoll and then one poll, and reports whether the poll
// found work. After a failure it waits. It returns the error that ends the loop.
func (l *Loop) tryPoll(ctx context.Context, failures *int) (protocol.Work, bool, error) {
	var none protocol.Work

	if ready, end := l.beforePoll(ctx, failures); !ready {
		return none, false, end
	}

	w, found, err := l.poll(ctx)
	if err != nil {
		return none, false, l.pollFailed(ctx, err, failures)
	}

	*failures = 0

	if !found {
		l.log.InfoContext(ctx, "the poll found no work: the loop polls again")
	}

	return w, found, nil
}

// beforePoll runs Config.BeforePoll and reports whether the loop can poll now. After
// an error it waits with the backoff of a failed poll. It returns the error that
// ends the loop.
func (l *Loop) beforePoll(ctx context.Context, failures *int) (bool, error) {
	if l.cfg.BeforePoll == nil {
		return true, nil
	}

	hookCtx, end := context.WithCancel(ctx)
	defer end()

	l.mu.Lock()
	draining := l.draining
	l.endBeforePoll = end
	l.mu.Unlock()

	// A drain between the check of the loop and here has no context to end.
	if draining {
		return false, nil
	}

	err := l.cfg.BeforePoll(hookCtx)

	l.mu.Lock()
	draining = l.draining
	l.endBeforePoll = nil
	l.mu.Unlock()

	switch {
	case ctx.Err() != nil:
		return false, l.ended(ctx)
	case draining:
		// The next turn of the loop ends it, also when BeforePoll returned nil.
		return false, nil
	case err == nil:
		return true, nil
	}

	d := l.backoff(*failures)
	*failures++

	l.log.WarnContext(ctx, "the check before the poll failed: the loop waits and checks again",
		errorAttr("error", err), slog.Duration("wait", d))

	l.wait(ctx, d)

	return false, l.ended(ctx)
}

// pollFailed waits after a poll that failed with err and returns nil, or
// returns the error that ends the loop. failures counts the polls in a row
// that got no answer or a status of 500 or more.
func (l *Loop) pollFailed(ctx context.Context, err error, failures *int) error {
	switch {
	case ctx.Err() != nil:
		// The poll failed because ctx ended: the end of ctx ends the loop,
		// with no warning and no backoff.
		return l.ended(ctx)
	case errors.Is(err, ErrRateLimited):
		*failures = 0

		l.log.WarnContext(ctx, "the server limits the polls of the runner", errorAttr("error", err))

		l.wait(ctx, retryAfter(err))
	case errors.Is(err, ErrUnavailable):
		d := l.backoff(*failures)
		*failures++

		l.log.WarnContext(ctx, "the poll failed: the loop waits and polls again",
			errorAttr("error", err), slog.Duration("wait", d))

		l.wait(ctx, d)
	default:
		// The poll already wrote a refusal record for a code it does not
		// know and for work it refuses: do not write a second record for
		// those. A terminal code that ends the loop writes the same record
		// as the heartbeat path, so that each automatic end has a record.
		if !errors.Is(err, ErrRefused) && !errors.Is(err, ErrInvalid) {
			l.log.WarnContext(ctx, "the server does not accept the runner: the loop ends",
				errorAttr("error", err))
		}

		return fmt.Errorf("poll: %w", err)
	}

	return nil
}

// ended returns the error that ended ctx, or nil when ctx is live. A cancel
// of the caller is not an error.
func (l *Loop) ended(ctx context.Context) error {
	if ctx.Err() == nil {
		return nil
	}

	cause := context.Cause(ctx)
	if errors.Is(cause, context.Canceled) {
		return errStopped
	}

	return fmt.Errorf("the loop ended: %w", cause)
}

// errStopped is the end of the loop by the caller. Run returns nil for it.
var errStopped = errors.New("the loop is stopped")

// wait waits for d, or until ctx ends. d is from 1 s to maxWait. A d above
// maxWait writes a log record with both values.
func (l *Loop) wait(ctx context.Context, d time.Duration) {
	if d > maxWait {
		l.log.WarnContext(ctx, "the wait that the server asks for is above the cap: the loop waits for the cap",
			slog.Duration("asked", d), slog.Duration("cap", maxWait))
	}

	d = min(max(d, time.Second), maxWait)

	c, stopTicker := l.cfg.Ticker(d)
	defer stopTicker()

	select {
	case <-ctx.Done():
	case <-c:
	}
}

// backoff returns the wait after failures earlier failed polls in a row: a
// random time from minBackoff to an upper bound that doubles with each
// failure, from minBackoff to maxBackoff.
func (l *Loop) backoff(failures int) time.Duration {
	upper := maxBackoff
	if failures < maxDoublings {
		upper = min(minBackoff<<failures, maxBackoff)
	}

	spread := int64(upper - minBackoff)

	r := l.cfg.Random(spread + 1)
	// Defense in depth: Random is a caller hook; this check stays so that a
	// bad value never makes the wait leave the bounds.
	if r < 0 || r > spread {
		r = spread
	}

	return minBackoff + time.Duration(r)
}

// retryAfter returns the Retry-After of err, or retryWait.
func retryAfter(err error) time.Duration {
	var e *Error
	if errors.As(err, &e) && e.RetryAfter > 0 {
		return e.RetryAfter
	}

	return retryWait
}

// post sends a signed POST with a JSON body (nil sends none). It returns the
// answer as a value, so that no caller can read a nil answer: each call of
// the poll, the renewal and the heartbeat reads its body with no nil check.
//
// When the server refuses the proof, a rotation can be the reason: the key
// changed while the request was on its way, or the answer of the rotation got
// lost. Then post sends the request again with the other key. The
// server checks the proof before it does any work, so a refused request has no
// effect. No other refusal is sent again.
func (l *Loop) post(ctx context.Context, path string, body any) (session.Response, error) {
	resp, _, err := l.postSigned(ctx, path, body)

	return resp, err
}

// postWithin is postSigned with a limit for the time of the answer. A request
// with no answer in this time is ErrUnavailable.
func (l *Loop) postWithin(
	ctx context.Context, limit time.Duration, path string, body any,
) (session.Response, ed25519.PrivateKey, error) {
	limited, cancel := context.WithTimeout(ctx, limit)
	defer cancel()

	resp, signer, err := l.postSigned(limited, path, body)
	// The end of ctx is not a missing answer: the caller sees its own cause.
	if err != nil && limited.Err() != nil && ctx.Err() == nil {
		err = fmt.Errorf("%w: no answer in %v: %w", ErrUnavailable, limit, err)
	}

	return resp, signer, err
}

// postSigned is post that also returns the key that signed the last try.
func (l *Loop) postSigned(
	ctx context.Context, path string, body any,
) (session.Response, ed25519.PrivateKey, error) {
	raw, err := encodeBody(path, body)
	if err != nil {
		return session.Response{Status: 0, Body: nil, RetryAfter: 0}, nil, err
	}

	by := l.keys.key()
	resp, err := l.postWith(ctx, by.key, path, raw)

	// The third try is for a rotation that the server stores between the first
	// try with the new key and the second try with the old one.
	for range proofTries - 1 {
		if err != nil || !errors.Is(answerError(resp), ErrBadProof) {
			break
		}

		other, ok := l.keys.other(by)
		if !ok {
			break
		}

		by = other

		resp, err = l.postWith(ctx, by.key, path, raw)
		if err == nil && (resp.Status == statusNoContent || answerError(resp) == nil) {
			l.keys.prefer(by.key)
		}
	}

	return resp, by.key, err
}

// encodeBody returns the JSON of the body of a request to path, or nil for no
// body.
func encodeBody(path string, body any) ([]byte, error) {
	if body == nil {
		return nil, nil
	}

	raw, err := json.Marshal(body)
	if err != nil {
		return nil, fmt.Errorf("encode the body of %s: %w", path, err)
	}

	return raw, nil
}

// postWith sends one POST with the body raw and a proof of key.
func (l *Loop) postWith(
	ctx context.Context, key ed25519.PrivateKey, path string, raw []byte,
) (session.Response, error) {
	var none session.Response

	sum := sha256.Sum256(raw)

	proof, err := session.Sign(key, l.cfg.RunnerID,
		runner.Signed{Method: methodPost, PathQuery: path, BodySHA256: sum[:]}, l.now())
	if err != nil {
		return none, fmt.Errorf("sign %s: %w", path, err)
	}

	ans, err := l.cfg.Transport.Do(ctx, &session.Request{
		Method: methodPost, Path: path, Body: raw, Header: map[string]string{
			"Content-Type": "application/json", protocol.HeaderProof: proof, protocol.HeaderRelease: l.cfg.Release,
		},
		NewConn: false,
	})
	if err != nil {
		return none, l.noAnswer(ctx, path, err)
	}

	// The one guard of a transport that breaks its contract, for each call.
	if ans == nil {
		l.refused(ctx, path, "the transport gave no answer and no error")

		return none, fmt.Errorf("%w: %s: the transport gave no answer and no error", ErrInvalid, path)
	}

	data, err := l.readBody(ctx, path, ans.Body)
	if err != nil {
		return none, err
	}

	return session.Response{Status: ans.Status, Body: data, RetryAfter: ans.RetryAfter}, nil
}

// noAnswer returns the error of a call to path that got no answer. A call
// that the end of ctx cut short is not a fault of the server: it returns the
// cause of the end of ctx, not ErrUnavailable, so that the loop neither warns
// nor backs off.
func (l *Loop) noAnswer(ctx context.Context, path string, err error) error {
	if ctx.Err() != nil {
		return fmt.Errorf("%s: %w", path, context.Cause(ctx))
	}

	return fmt.Errorf("%w: %s: %w", ErrUnavailable, path, err)
}

// readBody reads at most maxAnswer+1 bytes of the answer body of path, closes
// it, and refuses a body above maxAnswer.
func (l *Loop) readBody(ctx context.Context, path string, rc io.ReadCloser) ([]byte, error) {
	if rc == nil {
		return nil, nil
	}

	body, readErr := io.ReadAll(io.LimitReader(rc, maxAnswer+1))
	if err := errors.Join(readErr, rc.Close()); err != nil {
		return nil, l.noAnswer(ctx, path, err)
	}

	if len(body) > maxAnswer {
		l.refused(ctx, path, "the answer body is above the limit", slog.Int("limit", maxAnswer))

		return nil, fmt.Errorf("%w: %s: more than %d bytes", ErrAnswerTooLarge, path, maxAnswer)
	}

	return body, nil
}

// refused writes the log record of an answer that the loop refuses, with its
// reason.
func (l *Loop) refused(ctx context.Context, path, reason string, attrs ...slog.Attr) {
	all := append([]slog.Attr{slog.String("path", path), slog.String("reason", reason)}, attrs...)

	l.log.LogAttrs(ctx, slog.LevelWarn, "the runner refused an answer of the server", all...)
}

// answerError returns nil when resp is an answer that the loop accepts, and
// an error otherwise. A 200 with work is a success; a 204 is a success only
// for the poll, which checks it before calling answerError. A renewal and a
// heartbeat accept a 200. Any other status is an error, and the loop fails
// closed.
func answerError(resp session.Response) error {
	var body protocol.Error

	e := &Error{
		Status: resp.Status, Code: "", Message: "the answer has the status " + strconv.Itoa(resp.Status),
		RetryAfter: resp.RetryAfter, codeLength: 0, supported: "",
	}

	// The code stays as the server sent it: Is and isProtocolCode match it
	// exactly. Only the message is cut and cleaned, because it goes into text.
	if json.Unmarshal(resp.Body, &body) == nil && body.Code != "" {
		e.codeLength = len(body.Code)
		e.Code, e.Message = body.Code, logText(body.Message)
		e.supported = body.SupportedRange()
	}

	switch {
	case resp.Status == statusNoContent:
		// A 204 is a success only for the poll, which checks it before
		// calling answerError. A renewal or a heartbeat that gets a 204
		// fails closed with ErrInvalid.
		// Defense in depth: renewed and the heartbeat path also refuse an
		// undecodable body, so a 204 without this guard still ends with
		// ErrInvalid but with the wrong reason; this guard keeps the status
		// in the reason and the error.
		return fmt.Errorf("%w: the status %d is not valid: only a poll accepts 204", ErrInvalid, resp.Status)
	case resp.Status == statusOK:
		// A 200 is a success: with a code, a refusal; without, the answer.
		if e.Code == "" {
			return nil
		}

		return e
	case resp.Status == statusTooManyRequests:
		// A proxy in front of the server answers 429 with no protocol body. A
		// body with a code keeps its code. A 429 with an unknown or invalid
		// code waits for the delay and polls again: Is treats it as
		// rate-limited, and the log records code=unknown, never the value from
		// the server.
		if e.Code == "" {
			// Defense in depth: Is already treats an empty 429 code as
			// rate-limited through the status rule; this default keeps the
			// code name in the log and in Error().
			e.Code = protocol.ErrorRateLimited
		}

		return e
	case resp.Status >= statusServerError:
		// A 5xx is a fault of the server: the loop backs off, keeps the work,
		// and polls again, whatever the body code. The code stays as the server
		// sent it; the log records code=unknown when it is not a protocol code.
		if e.Code == "" {
			// Defense in depth: Is already treats a 5xx as unavailable; this
			// default keeps the code name in the log and in Error().
			e.Code = protocol.ErrorUnavailable
		}

		return e
	case resp.Status < statusBadRequest:
		// A status below 400 that is not a success of the loop: fail closed.
		return e
	default:
		return e
	}
}

// poll asks for one phase or sweep. It returns false and no error for an
// answer of 204.
func (l *Loop) poll(ctx context.Context) (protocol.Work, bool, error) {
	var none protocol.Work

	// A poll with no answer must not hold a drain.
	resp, _, err := l.postWithin(ctx, l.cfg.Wait+pollGrace, protocol.PathPoll, protocol.PollRequest{
		Wait: protocol.FromStd(l.cfg.Wait), AssignmentVersion: runner.AssignmentVersion,
	})
	if err != nil {
		return none, false, err
	}

	// A 204 is a success only for the poll: the poll checks it here, before
	// answerError, which refuses a 204 for any other call.
	if resp.Status == statusNoContent {
		return none, false, nil
	}

	if aerr := answerError(resp); aerr != nil {
		if errors.Is(aerr, ErrRefused) {
			// Fail closed: a code that the loop does not know ends the poll with an error.
			l.refused(ctx, protocol.PathPoll, "the code of the answer is not known", errorAttr("error", aerr))
		}

		return none, false, aerr
	}

	return l.pollWork(ctx, resp.Body)
}

// pollWork reads the work in the answer body of a poll, and refuses work that
// the loop cannot renew.
func (l *Loop) pollWork(ctx context.Context, body []byte) (protocol.Work, bool, error) {
	var none, w protocol.Work

	if json.Unmarshal(body, &w) != nil {
		l.refused(ctx, protocol.PathPoll, "the answer is not work")

		return none, false, fmt.Errorf("%w: the answer to the poll is not work", ErrInvalid)
	}

	// Defense in depth: the server makes the operation ID; this check stays
	// so that a hostile answer never changes the path of a renewal.
	if len(w.Operation) > maxOperation || !operationPattern.MatchString(w.Operation) {
		l.refused(ctx, protocol.PathPoll, "the operation ID of the work is not valid",
			slog.Int("length", len(w.Operation)))

		return none, false, fmt.Errorf("%w: the operation ID of the work is not valid", ErrInvalid)
	}

	// The loop holds no expiry that the server did not send: work with no
	// expiry is refused.
	if w.ExpiresAt.IsZero() {
		l.refused(ctx, protocol.PathPoll, "the work has no expiry", slog.String("operation", w.Operation))

		return none, false, fmt.Errorf("%w: the work has no expiry", ErrInvalid)
	}

	// Defense in depth: renewals check the lease of the claim too; this check
	// stays so that the handler never runs with a lease out of range.
	if lease := w.Lease.Std(); lease < runner.MinLease || lease > runner.MaxLease {
		l.refused(ctx, protocol.PathPoll, "the lease of the claim is out of range",
			slog.String("operation", w.Operation), slog.Duration("lease", lease))

		return none, false, fmt.Errorf("%w: the lease %v of the claim is not from %v to %v",
			ErrInvalid, lease, runner.MinLease, runner.MaxLease)
	}

	return w, true, nil
}

// startWork runs handle for w on its own goroutine, in the slot that the caller
// took. The claim is in l.claims when startWork returns.
func (l *Loop) startWork(
	ctx context.Context, stop context.CancelCauseFunc, work *sync.WaitGroup, w protocol.Work, handle Handler,
) {
	wctx, stopWork := context.WithCancelCause(ctx)
	c := &claim{operation: w.Operation, stop: stopWork, done: make(chan struct{})}

	l.mu.Lock()
	before := l.claims[w.Operation]
	l.claims[w.Operation] = c
	l.held++
	l.mu.Unlock()

	work.Go(func() {
		defer func() {
			stopWork(nil)

			l.mu.Lock()
			l.held--
			// A newer claim of the same operation has its own entry.
			if l.claims[w.Operation] == c {
				delete(l.claims, w.Operation)
			}
			l.mu.Unlock()

			close(c.done)
			<-l.slots
		}()

		l.runWork(ctx, wctx, stops{loop: stop, work: stopWork}, w, afterClaim(before, handle))
	})
}

// afterClaim returns handle for a new claim of the operation of before. The
// server gives an operation again only when the claim before lapsed or was released, so the work
// of that claim stops, and handle waits for its end: two runs of one operation
// would share its files. A nil before returns handle.
func afterClaim(before *claim, handle Handler) Handler {
	if before == nil {
		return handle
	}

	before.stop(ErrClaimLost)

	return func(ctx context.Context, w protocol.Work) error {
		// The end of ctx does not end this wait: a third claim waits for the end
		// of this one only, and the first can still run then.
		<-before.done

		if ctx.Err() != nil {
			return fmt.Errorf("the claim ended before its work started: %w", context.Cause(ctx))
		}

		return handle(ctx, w)
	}
}

// runWork runs handle for w with wctx and renews the claim while it runs.
func (l *Loop) runWork(ctx, wctx context.Context, end stops, w protocol.Work, handle Handler) {
	l.log.InfoContext(ctx, "the runner holds a claim", slog.String("operation", w.Operation))

	var wg sync.WaitGroup

	wg.Go(func() { l.renewals(wctx, end.loop, end.work, w) })

	err := handle(wctx, w)

	cause := context.Cause(wctx)

	end.work(nil)
	wg.Wait()

	switch {
	case cause != nil && !errors.Is(cause, context.Canceled):
		l.log.WarnContext(ctx, "the work stopped", slog.String("operation", w.Operation), errorAttr("cause", cause))
	case err != nil:
		l.log.WarnContext(ctx, "the work failed", slog.String("operation", w.Operation), errorAttr("error", err))
	default:
	}

	// A refused claim ends this job only: the server blocked the job, so the
	// runner calls no provider step for it and does not register again. The
	// loop goes on and polls for the next job.
	if errors.Is(err, ErrClaimRefused) {
		l.log.WarnContext(ctx, "the server refused the claim: the job ends as blocked",
			slog.String("operation", w.Operation), errorAttr("error", err))
	}
}

// renewals renews the claim of w every third of its lease, until wctx ends. The
// answer to a renewal carries the lease for the next one.
func (l *Loop) renewals(
	wctx context.Context, stop, stopWork context.CancelCauseFunc, w protocol.Work,
) {
	// The first renewal uses the lease of the claim only, as the server sent it.
	// A lease outside the bounds of a pool is a hostile or broken answer: the
	// work stops, with no lease of another source.
	// Defense in depth: poll refuses such a claim before the handler runs; this
	// check stays so that a renewal never uses a lease out of range.
	lease := w.Lease.Std()
	if lease < runner.MinLease || lease > runner.MaxLease {
		l.refused(wctx, renewPath(w.Operation), "the lease of the claim is out of range",
			slog.String("operation", w.Operation), slog.Duration("lease", lease))
		stopWork(fmt.Errorf("%w: the lease %v of the claim is not from %v to %v",
			ErrInvalid, lease, runner.MinLease, runner.MaxLease))

		return
	}

	if lease != l.cfg.Lease {
		l.log.InfoContext(wctx, "the lease of the claim is not the lease of the pool from the join",
			slog.String("operation", w.Operation), slog.Duration("lease", lease),
			slog.Duration("pool_lease", l.cfg.Lease))
	}

	// The work must end with the lease, because another runner can get the
	// operation then. The timer does not compare the clocks of the runner and the
	// server, and it runs also while a renewal waits for its answer. For the first
	// lease it starts at the answer of the poll: an answer that came late ends the
	// work late by the same time.
	end := time.AfterFunc(lease, func() {
		l.log.WarnContext(wctx, "the lease of the claim ended with no renewal", slog.String("operation", w.Operation))
		stopWork(fmt.Errorf("%w: the lease ended with no renewal", ErrClaimLost))
	})
	defer end.Stop()

	for lease > 0 {
		lease = l.renewWithLease(wctx, stops{loop: stop, work: stopWork}, w.Operation, lease, end)
	}
}

// renewWithLease renews the claim of op every third of lease, and moves end after
// each renewal. It returns the new lease when an answer has another one, and 0
// when the renewals end.
func (l *Loop) renewWithLease(
	ctx context.Context, stop stops, op string, lease time.Duration, end *time.Timer,
) time.Duration {
	every := max(runner.RenewEvery(lease), minRenewEvery)

	tick, stopTicker := l.cfg.Ticker(every)
	defer stopTicker()

	for {
		select {
		case <-ctx.Done():
			return 0
		case <-tick:
		}

		start := time.Now()

		state, next := l.renew(ctx, stop, op, every)
		if state == renewalDone {
			return 0
		}

		if state == renewalFailed {
			continue
		}

		// The server counts the lease from a time after start.
		end.Reset(next - time.Since(start))

		if next != lease {
			l.log.InfoContext(ctx, "the lease of the claim changed", slog.String("operation", op),
				slog.Duration("lease", next), slog.Duration("before", lease))

			return next
		}
	}
}

// renewPath is the path of the renewal of the claim of op.
func renewPath(op string) string {
	return strings.NewReplacer("{operation}", op).Replace(protocol.PathClaimRenew)
}

// renewalState is the result of one renewal.
type renewalState int

const (
	// renewalFailed is a renewal that the loop tries again.
	renewalFailed renewalState = iota
	// renewalStored is a renewal that the server stored.
	renewalStored
	// renewalDone is the end of the renewals of the claim.
	renewalDone
)

// renew sends one renewal of the claim of op, and waits for the answer for
// limit at most. The timer of renewals ends the work when no renewal succeeds.
// For renewalStored it returns also the lease of the answer.
func (l *Loop) renew(
	ctx context.Context, end stops, op string, limit time.Duration,
) (renewalState, time.Duration) {
	path := renewPath(op)

	resp, _, err := l.postWithin(ctx, limit, path, nil)
	if err == nil {
		err = answerError(resp)
	}

	switch {
	case err == nil:
		return l.renewed(ctx, end.work, op, resp.Body)
	case ctx.Err() != nil:
		return renewalDone, 0
	case errors.Is(err, ErrRetired), errors.Is(err, ErrBadProof):
		end.loop(err)
		end.work(err)

		return renewalDone, 0
	case errors.Is(err, ErrInvalid):
		if resp.Status == statusNoContent {
			l.refused(ctx, path,
				fmt.Sprintf("the status %d is not valid for a renewal: only a poll accepts 204", resp.Status),
				slog.String("operation", op), errorAttr("error", err))
		}

		// The answer is about this claim only: the other claims go on.
		end.work(err)

		return renewalDone, 0
	case errors.Is(err, ErrClaimLost), errors.Is(err, ErrNotFound):
		end.work(fmt.Errorf("%w: %w", ErrClaimLost, err))

		return renewalDone, 0
	case !errors.Is(err, ErrUnavailable):
		// Fail closed: a code that the loop does not know stops the work.
		l.refused(ctx, path, "the code of the answer is not known",
			slog.String("operation", op), errorAttr("error", err))
		end.work(err)

		return renewalDone, 0
	default:
	}

	l.log.WarnContext(ctx, "the renewal failed", slog.String("operation", op), errorAttr("error", err))

	return renewalFailed, 0
}

// stops holds the functions that end the loop and the work of one claim.
type stops struct {
	loop context.CancelCauseFunc
	work context.CancelCauseFunc
}

// renewed reads the body of a renewal answer of 200 for the claim of op. It
// returns the state of the renewal and, for renewalStored, the lease.
func (l *Loop) renewed(
	ctx context.Context, stopWork context.CancelCauseFunc, op string, body []byte,
) (renewalState, time.Duration) {
	path := strings.NewReplacer("{operation}", op).Replace(protocol.PathClaimRenew)

	var rr protocol.RenewResponse
	if json.Unmarshal(body, &rr) != nil {
		l.refused(ctx, path, "the answer is not a renewal", slog.String("operation", op))

		stopWork(fmt.Errorf("%w: the answer to the renewal is not valid", ErrInvalid))

		return renewalDone, 0
	}

	// Fail closed: an answer with no expiry does not say that the server holds the
	// claim.
	if rr.ExpiresAt.IsZero() {
		l.refused(ctx, path, "the renewal has no expiry", slog.String("operation", op))
		stopWork(fmt.Errorf("%w: the renewal of the claim has no expiry", ErrInvalid))

		return renewalDone, 0
	}

	if rr.Canceled {
		stopWork(ErrCanceled)

		return renewalDone, 0
	}

	if rr.SessionOpen {
		// With an open session, the launcher renews its own claim now.
		l.log.InfoContext(ctx, "the runner stops the renewals of the claim",
			slog.String("operation", op), slog.String("reason", "the launcher opened the job session"))

		return renewalDone, 0
	}

	// Fail closed: with no valid lease the loop does not know when the claim ends.
	lease := rr.Lease.Std()
	if lease < runner.MinLease || lease > runner.MaxLease {
		l.refused(ctx, path, "the lease of the renewal is out of range",
			slog.String("operation", op), slog.Duration("lease", lease))
		stopWork(fmt.Errorf("%w: the lease %v of the renewal is not from %v to %v",
			ErrInvalid, lease, runner.MinLease, runner.MaxLease))

		return renewalDone, 0
	}

	return renewalStored, lease
}

// maxLogText is the longest text from outside the loop that one log
// attribute holds: the message of a server answer or the text of an error. A
// longer text is cut at this length.
const maxLogText = 256

// unknownCode is the logged value of a code that is not a code of the runner
// protocol.
const unknownCode = "unknown"

// isProtocolCode reports whether code is exactly a code of the runner protocol:
// the allowlist of the codes that a log record names. The code is not cleaned
// first, so a code with a control or format character is not a protocol code.
func isProtocolCode(code string) bool {
	switch code {
	case protocol.ErrorInvalid, protocol.ErrorBadProof, protocol.ErrorKeyExpired, protocol.ErrorRetired,
		protocol.ErrorGrantLost, protocol.ErrorTokenUsed, protocol.ErrorTokenExpired, protocol.ErrorNotFound,
		protocol.ErrorClaimLost, protocol.ErrorCanceled, protocol.ErrorConflict, protocol.ErrorSourceNotReady,
		protocol.ErrorPlanStale, protocol.ErrorVersionUnsupported, protocol.ErrorVersionAhead,
		protocol.ErrorRateLimited, protocol.ErrorUnavailable, protocol.ErrorClaimOverlap:
		return true
	default:
		return false
	}
}

// errorAttr returns the log attribute key of err. It is the one way that the
// loop puts an error in a log record, because the code, the message and the
// text of an error can come from the server or the network. For an answer of
// the server, the group holds the status, the code when it is a code of the
// protocol (else "unknown" and the length of the code), the message, and the
// checked range of releases that the server accepts when it has one. For
// any other error, it holds the text. Each text has no control character and
// is at most maxLogText long, so that it cannot forge or flood a record.
func errorAttr(key string, err error) slog.Attr {
	if err == nil {
		return slog.GroupAttrs(key)
	}

	e, found := errors.AsType[*Error](err)
	if !found {
		return slog.GroupAttrs(key, slog.String("text", logText(err.Error())))
	}

	message := slog.String("message", logText(e.Message))

	if !isProtocolCode(e.Code) {
		return slog.GroupAttrs(key, slog.Int("status", e.Status), slog.String("code", unknownCode),
			slog.Int("code_length", e.codeLength), message)
	}

	attrs := []slog.Attr{slog.Int("status", e.Status), slog.String("code", e.Code), message}
	if e.supported != "" {
		attrs = append(attrs, slog.String("supported", e.supported))
	}

	return slog.GroupAttrs(key, attrs...)
}

// logText returns s with no hidden rune (a control character such as CR or
// LF, a format character, a line or a paragraph separator), cut to at most
// maxLogText bytes at a rune boundary.
func logText(s string) string {
	var b strings.Builder

	for _, r := range s {
		if ident.IsHiddenRune(r) {
			continue
		}

		if b.Len()+utf8.RuneLen(r) > maxLogText {
			break
		}

		b.WriteRune(r)
	}

	return b.String()
}

func (l *Loop) now() time.Time {
	if l.cfg.Now != nil {
		return l.cfg.Now()
	}

	return time.Now()
}

func stopsWorkOnHeartbeat(err error) bool {
	return errors.Is(err, ErrClaimLost) || errors.Is(err, ErrNotFound)
}

func (l *Loop) heartbeatAnswer(ctx context.Context, sent []*claim, free int) (
	session.Response, ed25519.PrivateKey, error,
) {
	claims := make([]string, 0, len(sent))
	for _, c := range sent {
		claims = append(claims, c.operation)
	}

	resp, signer, err := l.postWithin(ctx, runner.HeartbeatEvery, protocol.PathHeartbeat,
		protocol.Heartbeat{Claims: claims, Free: free})
	if err != nil {
		return resp, signer, err
	}

	return resp, signer, answerError(resp)
}

// heartbeats sends a heartbeat every runner.HeartbeatEvery until ctx ends.
func (l *Loop) heartbeats(ctx context.Context, stop context.CancelCauseFunc) {
	tick, stopTicker := l.cfg.Ticker(runner.HeartbeatEvery)
	defer stopTicker()

	for {
		select {
		case <-ctx.Done():
			return
		case <-tick:
		}

		l.repeatRotation(ctx)

		sent := l.running()

		resp, signer, err := l.heartbeatAnswer(ctx, sent, l.freeSlots())
		if stopsWorkOnHeartbeat(err) {
			l.stopSentClaims(ctx, sent, err)

			continue
		}

		if err != nil {
			if ctx.Err() != nil || l.heartbeatFailed(ctx, resp, err, stop) {
				return
			}

			continue
		}

		var hr protocol.HeartbeatResponse
		if json.Unmarshal(resp.Body, &hr) != nil {
			// The answer names no claim, so no work stops. The renewals tell
			// whether a claim is lost.
			l.refused(ctx, protocol.PathHeartbeat, "the answer is not a heartbeat answer")

			continue
		}

		l.applyHeartbeat(hr, sent)
		l.checkKeys(ctx, hr, signer)
	}
}

// heartbeatFailed handles the error of a heartbeat that is about no claim. It
// reports whether the heartbeats end.
func (l *Loop) heartbeatFailed(
	ctx context.Context, resp session.Response, err error, stop context.CancelCauseFunc,
) bool {
	if errors.Is(err, ErrUnavailable) {
		l.log.WarnContext(ctx, "the heartbeat failed", errorAttr("error", err))

		return false
	}

	switch {
	case errors.Is(err, ErrRetired), errors.Is(err, ErrBadProof):
		l.log.WarnContext(ctx, "the server does not accept the runner: the loop ends", errorAttr("error", err))
	case resp.Status == statusNoContent:
		l.refused(ctx, protocol.PathHeartbeat,
			fmt.Sprintf("the status %d is not valid for a heartbeat: only a poll accepts 204", resp.Status),
			errorAttr("error", err))
	case errors.Is(err, ErrInvalid):
		l.refused(ctx, protocol.PathHeartbeat, "the answer is not valid", errorAttr("error", err))
	default:
		l.refused(ctx, protocol.PathHeartbeat, "the code of the answer is not known", errorAttr("error", err))
	}

	if refusesRunner(err) {
		stop(err)

		return true
	}

	// Fail closed: the loop takes no more work after an answer that it does not
	// know. The answer can come from a proxy and names no claim, so the running
	// claims go on: their renewals tell whether a claim is lost.
	l.endAfterWork(fmt.Errorf("heartbeat: %w", err))

	return false
}

// endAfterWork makes the loop take no more work. Run then returns err after the
// running claims end, or nil for a drain.
func (l *Loop) endAfterWork(err error) {
	l.mu.Lock()
	defer l.mu.Unlock()

	l.draining = true
	if l.refusal == nil {
		l.refusal = err
	}

	if l.endBeforePoll != nil {
		l.endBeforePoll()
	}
}

// stopSentClaims stops the work of the claims that the heartbeat sent, when they
// still run: the answer does not say which of them it is about. A claim that
// started after the heartbeat was sent goes on, also a new claim of the same
// operation. The loop goes on in both cases.
func (l *Loop) stopSentClaims(ctx context.Context, sent []*claim, err error) {
	stopped := 0

	for _, c := range sent {
		select {
		case <-c.done:
		default:
			c.stop(err)

			stopped++
		}
	}

	if stopped > 0 {
		l.refused(ctx, protocol.PathHeartbeat, "the work stopped", slog.Int("claims", stopped),
			errorAttr("error", err))

		return
	}

	l.refused(ctx, protocol.PathHeartbeat, "the claim of the answer is not running: the work goes on",
		errorAttr("error", err))
}

// applyHeartbeat stops the work that the heartbeat answer names, of the claims
// that the heartbeat sent, and records a drain.
func (l *Loop) applyHeartbeat(hr protocol.HeartbeatResponse, sent []*claim) {
	if hr.Draining {
		l.Drain()
	}

	for _, c := range sent {
		switch {
		case slices.Contains(hr.Lost, c.operation):
			c.stop(ErrClaimLost)
		case slices.Contains(hr.Cancel, c.operation):
			c.stop(ErrCanceled)
		default:
		}
	}
}
