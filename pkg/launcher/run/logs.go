package run

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"log/slog"
	"sync"
	"time"

	"opendustpan.org/opendustpan/pkg/launcher/session"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// minChunkEvery is the shortest time between the start of two log chunks of
// one step: at most maxChunksPerSecond chunks per second.
const (
	maxChunksPerSecond = 100
	minChunkEvery      = time.Second / maxChunksPerSecond
)

// errLogRateEnded reports a wait for the log rate that the step ended.
var errLogRateEnded = errors.New("the wait for the log rate ended")

// logSink cuts the masked output of a step into chunks and stores each
// chunk through the session, in order. A failed chunk stops the sequence:
// a later chunk would leave a gap that the server refuses, so the sink
// drops the rest and the end of the step carries errLogNotStored. The
// count and the hash of the end then name what the server holds. A failed
// store of the next sequence also ends the step: a later chunk could repeat
// a sequence after a restart.
type logSink struct {
	// put stores the chunk seq, with its retries.
	put func(seq int, chunk []byte) error
	// persist stores the next log sequence, the chunk count and the running
	// hash after the server acknowledged a chunk.
	persist func(seq, chunks int, sum string) error
	run     *phaseRun
	step    string
	size    int
	// now reads the clock of the rate, and wait waits for it. A test
	// replaces both.
	now    func() time.Time
	wait   func(d time.Duration) bool
	refuse func(reason string) error
	// logRefusal writes the error of a refusal that the audit sink refused.
	logRefusal func(err error)

	mu        sync.Mutex
	buf       []byte
	chunks    int
	bytes     int
	hash      hash.Hash
	err       error
	capped    bool
	lastChunk time.Time
}

// newLogSink returns the sink of the log of step.
func newLogSink(ctx context.Context, r *phaseRun, step string) *logSink {
	size := r.cfg.ChunkSize
	if size <= 0 {
		size = DefaultChunkSize
	}

	// The server takes at most protocol.MaxSessionLogChunk bytes in one
	// chunk. A configuration above that bound is cut at the bound.
	if size > protocol.MaxSessionLogChunk {
		size = protocol.MaxSessionLogChunk
	}

	return &logSink{
		put: func(seq int, chunk []byte) error {
			return r.retryReport(ctx, func() error { return r.sess.PutLog(ctx, step, seq, chunk) })
		},
		persist: nil,
		run:     r, step: step, size: size, now: time.Now,
		wait:       func(d time.Duration) bool { return waitTimer(ctx, d) },
		refuse:     func(reason string) error { return r.refuse(ctx, step, reason) },
		logRefusal: func(err error) { r.logRefusal(ctx, err) },
		mu:         sync.Mutex{}, buf: nil, chunks: 0, bytes: 0,
		hash: sha256.New(), err: nil, capped: false, lastChunk: time.Time{},
	}
}

// waitTimer waits for d and reports false when ctx ends first.
func waitTimer(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()

	select {
	case <-t.C:
		return true
	case <-ctx.Done():
		return false
	}
}

// add adds the masked bytes p to the log and sends each full chunk. It
// never fails, so the output of the step keeps flowing after a failed
// upload. The sink is not an io.Writer: only the masker of the step sends
// it bytes.
func (s *logSink) add(p []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.buf = append(s.buf, p...)

	for len(s.buf) >= s.size {
		s.send(s.buf[:s.size])
		s.buf = s.buf[s.size:]
	}

	return nil
}

// flush sends what the sink holds.
func (s *logSink) flush() {
	s.mu.Lock()
	defer s.mu.Unlock()

	if len(s.buf) > 0 {
		s.send(s.buf)
		s.buf = nil
	}
}

// flushEvery flushes the sink at each tick of every, until the returned
// function is called.
func (s *logSink) flushEvery(every time.Duration) func() {
	done := make(chan struct{})
	ended := make(chan struct{})

	go func() {
		defer close(ended)

		t := time.NewTicker(every)
		defer t.Stop()

		for {
			select {
			case <-done:
				return
			case <-t.C:
				s.flush()
			}
		}
	}()

	return func() {
		close(done)
		<-ended
	}
}

// send stores one chunk. The caller holds mu.
func (s *logSink) send(chunk []byte) {
	if s.err != nil || s.capped {
		return
	}

	if s.chunks >= protocol.MaxLogChunksPerStep || s.bytes+len(chunk) > protocol.MaxLogBytesPerStep {
		s.capped = true
		s.run.log.Warn("the log of the step is above its cap: the rest is not stored", slog.String("step", s.step))

		return
	}

	// Defense in depth: the server checks the claim of each chunk; this
	// check stays so that a step whose claim the session no longer names
	// sends no more work.
	if err := s.run.authorizeClaimAtUse(s.run.claim); err != nil {
		s.err = fmt.Errorf("%w: %w", errLogNotStored, err)
		s.run.markLost()
		s.logRefusal(s.refuse(claimLostReason))

		return
	}

	if !s.rateWait() {
		s.err = errLogRateEnded

		return
	}

	data := append([]byte(nil), chunk...)

	if err := s.put(s.chunks, data); err != nil {
		s.err = fmt.Errorf("%w: %w", errLogNotStored, err)

		if errors.Is(err, session.ErrClaimLost) {
			s.run.markLost()
		} else {
			s.run.log.Warn("store the log of the step", slog.String("step", s.step), slog.Any("error", err))
		}

		return
	}

	s.chunks++
	s.bytes += len(data)
	// The SHA-256 of the log is the check of the protocol that the server
	// stores the log that the launcher sent. It is not a password hash: it
	// covers the masked log, which holds no secret value.
	s.hash.Write(data)

	if s.persist == nil {
		return
	}

	sum := hex.EncodeToString(s.hash.Sum(nil))
	if err := s.persist(s.chunks, s.chunks, sum); err != nil {
		s.err = fmt.Errorf("%w: %w", errStepState, err)
		// The next sequence of the log is not durable, so a chunk after this
		// one could repeat a sequence after a restart. End the step now: the
		// wait loop kills its process group on this mark.
		s.run.markLogStateStopped()
	}
}

// rateWait waits for the shortest gap before the next chunk. It reports
// false when the step ends first. The caller holds mu.
func (s *logSink) rateWait() bool {
	now := s.now()
	if !s.lastChunk.IsZero() {
		if gap := minChunkEvery - now.Sub(s.lastChunk); gap > 0 {
			if !s.wait(gap) {
				return false
			}
		}
	}

	s.lastChunk = s.now()

	return true
}

// errValue returns the first error of the log, or nil.
func (s *logSink) errValue() error {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.err
}

// sum returns the hex SHA-256 of the stored log, or "" for a log with no
// chunk.
func (s *logSink) sum() string {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.chunks == 0 {
		return ""
	}

	return hex.EncodeToString(s.hash.Sum(nil))
}
