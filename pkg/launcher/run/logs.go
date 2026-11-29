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

// logSink cuts the masked output of a step into chunks and stores each
// chunk through the session, in order. After a failed upload it keeps the
// chunks and sends them again from the next sequence of the step state, so
// the count and the hash of the end of the step name what the server holds.
type logSink struct {
	// put stores the chunk seq, with its retries.
	put  func(seq int, chunk []byte) error
	run  *phaseRun
	step string
	size int

	// claim is the claim key of the step, the key of its step state.
	claim string

	mu  sync.Mutex
	buf []byte
	// pending holds the chunks that the server did not accept yet, and
	// queued their size in bytes. broken is true after a failed upload: the
	// next flush sends the pending chunks again.
	pending [][]byte
	queued  int
	broken  bool
	chunks  int
	bytes   int
	hash    hash.Hash
	err     error
	capped  bool
}

// newLogSink returns the sink of the log of step.
func newLogSink(ctx context.Context, r *phaseRun, claim, step string) *logSink {
	size := r.cfg.ChunkSize
	if size <= 0 {
		size = DefaultChunkSize
	}

	return &logSink{
		put: func(seq int, chunk []byte) error {
			return r.retry(ctx, func() error { return r.sess.PutLog(ctx, step, seq, chunk) })
		},
		run: r, step: step, size: size, claim: claim, mu: sync.Mutex{}, buf: nil, pending: nil, queued: 0,
		broken: false, chunks: 0, bytes: 0, hash: sha256.New(), err: nil, capped: false,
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

	if s.broken && s.err == nil {
		s.drain()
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

// maxPendingChunks is the most chunks that the sink keeps while the stream is
// broken. A longer break fails the log of the step.
const maxPendingChunks = 64

// finish sends what the sink holds, tries the chunks of a broken stream one
// last time, and fails the log when a chunk is still not stored.
func (s *logSink) finish() {
	s.flush()

	s.mu.Lock()
	defer s.mu.Unlock()

	if s.err == nil && len(s.pending) > 0 {
		s.err = errLogNotStored
		s.run.log.Warn("the log of the step is not stored", slog.String("step", s.step))
	}
}

// failure returns the error that stopped the log of the step, or nil.
func (s *logSink) failure() error {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.err
}

// errLogNotStored reports chunks that the server did not accept before the
// step ended.
var errLogNotStored = errors.New("the log of the step is not stored")

// errLogCountMismatch reports a step state whose chunk count is not the count
// of the chunks that the sink stored.
var errLogCountMismatch = errors.New("the chunk count of the step state does not match the log")

// send queues one chunk and stores the queue, unless the stream is broken.
// The caller holds mu.
func (s *logSink) send(chunk []byte) {
	if s.err != nil || s.capped {
		return
	}

	if s.chunks+len(s.pending) >= protocol.MaxLogChunksPerStep ||
		s.bytes+s.queued+len(chunk) > protocol.MaxLogBytesPerStep {
		s.capped = true
		s.run.log.Warn("the log of the step is above its cap: the rest is not stored", slog.String("step", s.step))

		return
	}

	if len(s.pending) >= maxPendingChunks {
		s.err = errLogNotStored
		s.run.log.Warn("the stream of the log of the step stays broken", slog.String("step", s.step))

		return
	}

	s.pending = append(s.pending, append([]byte(nil), chunk...))
	s.queued += len(chunk)

	if !s.broken {
		s.drain()
	}
}

// fail stops the log of the step with err.
func (s *logSink) fail(err error) {
	s.err = err

	if errors.Is(err, session.ErrClaimLost) {
		s.run.markLost()
	} else {
		s.run.log.Warn("store the log of the step", slog.String("step", s.step), slog.Any("error", err))
	}
}

// drain stores the queued chunks in order. Each chunk goes to the sequence
// that the step state holds as NextLogSeq, and the state moves on after the
// server accepts the chunk, so a chunk is never sent twice and no sequence is
// skipped. A chunk that the server does not accept stays in the queue and the
// stream is broken until the next flush. The caller holds mu.
func (s *logSink) drain() {
	for len(s.pending) > 0 {
		st, err := s.run.steps.Load(s.claim, s.step)
		if err != nil {
			s.fail(fmt.Errorf("read the next log sequence: %w", err))

			return
		}

		// Fail closed: the running SHA-256 covers only the chunks that this
		// sink stored. A state that holds another count would get a count and
		// a sum that do not agree, so the log stops here.
		if st.LogChunks != s.chunks {
			s.fail(fmt.Errorf("%w: the state holds %d chunks, the sink %d",
				errLogCountMismatch, st.LogChunks, s.chunks))

			return
		}

		seq, data := st.NextLogSeq, s.pending[0]

		if err = s.put(seq, data); err != nil {
			if errors.Is(err, session.ErrClaimLost) {
				s.fail(err)

				return
			}

			s.broken = true
			s.run.log.Warn("the stream of the log of the step is broken: it continues from the next sequence",
				slog.String("step", s.step), slog.Int("seq", seq), slog.Any("error", err))

			return
		}

		// The SHA-256 of the log is the check of the protocol that the server
		// stores the log that the launcher sent. It is not a password hash: it
		// covers the masked log, which holds no secret value.
		s.hash.Write(data)

		sum := hex.EncodeToString(s.hash.Sum(nil))

		// Fail closed: when the launcher cannot store the progress, the next
		// chunk could repeat a sequence, so the log stops here. The state holds
		// the chunk count and the running SHA-256 with the sequence, so that a
		// restart reports what the server holds.
		err = s.run.steps.Update(s.claim, s.step, func(cur *StepState) {
			cur.NextLogSeq = seq + 1
			cur.LogChunks++
			cur.LogSHA256 = sum
		})
		if err != nil {
			s.fail(fmt.Errorf("store the next log sequence: %w", err))

			return
		}

		s.pending = s.pending[1:]
		s.queued -= len(data)
		s.chunks++
		s.bytes += len(data)
	}

	s.broken = false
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
