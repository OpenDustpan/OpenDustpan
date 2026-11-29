package run

import (
	"testing"

	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// TestLogSinkRefusesAChunkAboveTheCapOfTheStep gives the sink a stream that is
// broken, with chunks that wait in the queue, and sends one more chunk. The
// queue counts against each cap of the step. A chunk that goes over a cap sets
// capped and is not queued, and no later chunk is queued either. A control row
// just under each cap queues the chunk. The sink uploads nothing in each case:
// the stream is broken, so a chunk that the sink accepts only waits.
func TestLogSinkRefusesAChunkAboveTheCapOfTheStep(t *testing.T) {
	t.Parallel()

	const (
		queuedSize = 5
		chunkSize  = 4
	)

	two := make([][]byte, 2)
	one := [][]byte{make([]byte, queuedSize)}

	tests := []struct {
		name       string
		chunks     int
		bytes      int
		queued     [][]byte
		wantCapped bool
	}{
		{"chunks: the queue fills the cap", protocol.MaxLogChunksPerStep - 2, 0, two, true},
		{"chunks: the stored chunks fill the cap", protocol.MaxLogChunksPerStep, 0, nil, true},
		{"chunks: one under the cap with the queue", protocol.MaxLogChunksPerStep - 3, 0, two, false},
		{"bytes: the queue goes over the cap", 0, protocol.MaxLogBytesPerStep - queuedSize - chunkSize + 1, one, true},
		{"bytes: the stored bytes go over the cap", 0, protocol.MaxLogBytesPerStep - chunkSize + 1, nil, true},
		{"bytes: at the cap with the queue", 0, protocol.MaxLogBytesPerStep - queuedSize - chunkSize, one, false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			s, sent := brokenSink(t, tt.chunks, tt.bytes, tt.queued)
			before := len(s.pending)

			s.send(make([]byte, chunkSize))

			queuedNow := len(s.pending) - before
			if s.capped != tt.wantCapped || (queuedNow == 1) == tt.wantCapped {
				t.Fatalf("capped = %t, queued %d chunk; want capped %t", s.capped, queuedNow, tt.wantCapped)
			}

			// A sink that is capped queues no later chunk.
			s.send([]byte("x"))

			if tt.wantCapped && len(s.pending) != before {
				t.Fatalf("pending = %d after a capped sink got another chunk, want %d", len(s.pending), before)
			}

			if *sent != 0 || s.err != nil {
				t.Fatalf("sent = %d, err = %v; want no upload and no error", *sent, s.err)
			}
		})
	}
}

// brokenSink returns a sink with a broken stream. It has stored the number
// stored of chunks and the number storedBytes of bytes, and waiting holds the
// queue. It also returns the count of the uploads of the sink.
func brokenSink(t *testing.T, stored, storedBytes int, waiting [][]byte) (*logSink, *int) {
	t.Helper()

	r, _ := guardRun("token")

	sent := new(int)
	s := newLogSink(t.Context(), r, guardClaim, "build")
	s.put = func(int, []byte) error {
		*sent++

		return nil
	}
	s.broken = true
	s.chunks, s.bytes = stored, storedBytes

	for _, c := range waiting {
		s.pending = append(s.pending, c)
		s.queued += len(c)
	}

	return s, sent
}
