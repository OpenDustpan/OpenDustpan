package sqlite

import (
	"context"
	"io"
	"path/filepath"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/store/codec"
	"opendustpan.org/opendustpan/pkg/idempotency"
	"opendustpan.org/opendustpan/pkg/idempotency/idempotencytest"
	"opendustpan.org/opendustpan/pkg/secret"
)

// lockProbe reports whether the restore swap could start now.
type lockProbe struct {
	secret.Wrapper

	store *Store
	free  []bool
}

// Wrap runs in the transaction that reserves the key.
func (p *lockProbe) Wrap(ctx context.Context, key, aad []byte) ([]byte, error) {
	p.sample()
	return p.Wrapper.Wrap(ctx, key, aad)
}

func (p *lockProbe) sample() {
	free := p.store.mu.TryLock()
	if free {
		p.store.mu.Unlock()
	}
	p.free = append(p.free, free)
}

type bodyProbe struct {
	io.Reader

	probe *lockProbe
}

func (r bodyProbe) Read(p []byte) (int, error) {
	r.probe.sample()
	return r.Reader.Read(p) //nolint:wrapcheck // The io.Reader contract needs a bare io.EOF.
}

// TestBeginStreamLocksOutTheRestoreSwap proves that a restore cannot swap the
// database during a transaction of a stream, and that it can during the read of
// the body.
func TestBeginStreamLocksOutTheRestoreSwap(t *testing.T) {
	t.Parallel()

	s, err := Open(t.Context(), filepath.Join(t.TempDir(), "dustpan.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() {
		if closeErr := s.Close(); closeErr != nil {
			t.Errorf("close store: %v", closeErr)
		}
	})

	probe := &lockProbe{Wrapper: idempotencytest.TestWrapper(t, 1), store: s, free: nil}
	in := codec.Stream{Body: bodyProbe{Reader: strings.NewReader("body"), probe: probe}, Limit: 8, Now: nil}
	r := idempotency.Ref{Principal: "alice", Method: "POST", Path: "/api/dustpan/v1/p", Key: "k"}
	got, err := s.Idempotency(probe).BeginStream(t.Context(), r, in)
	if err != nil || got.Outcome != idempotency.Started {
		t.Fatalf("outcome %d, error %v", got.Outcome, err)
	}
	if len(probe.free) < 2 || probe.free[0] {
		t.Fatalf("the swap could start in the reservation: %v", probe.free)
	}
	for _, free := range probe.free[1:] {
		if !free {
			t.Fatal("the read of the body blocks a restore")
		}
	}
}
