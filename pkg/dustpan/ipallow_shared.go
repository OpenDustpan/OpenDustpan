package dustpan

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"opendustpan.org/opendustpan/pkg/namespace"
)

// allowReadTimeout bounds one shared read of the allowlist settings. A request
// waits for two reads at most, so a connection that hangs holds it for twice this
// time at most.
const allowReadTimeout = 3 * time.Second

var (
	// errAllowlistUndeclared reports a server that does not declare the settings
	// of the IP allowlists.
	errAllowlistUndeclared = errors.New("the settings of the IP allowlists are not declared")
	// errAllowReadStopped reports a shared read that ended with a panic.
	errAllowReadStopped = errors.New("the read of the IP allowlist settings stopped")
)

// allowRead is the stored allowlist settings of the installation.
type allowRead struct {
	list    string
	enabled bool
}

// sharedAllowRead lets requests that come at the same time share one read of the
// allowlist settings. A sign-in needs this read before the server knows the
// caller, so without it a flood of sign-ins takes each connection of the database.
//
// It is not a cache: a request gets only the result of a read that began after the
// request came. So a change of the settings holds for each request after it. At
// most one read runs, and at most one more waits.
type sharedAllowRead struct {
	// running is the last read that began. next is the read that waits for it, or
	// nil.
	running *allowReadCall
	next    *allowReadCall
	mu      sync.Mutex
}

// allowReadCall is one read. done closes when the result is there.
type allowReadCall struct {
	done   chan struct{}
	err    error
	result allowRead
}

// newSharedAllowRead returns a sharedAllowRead with no read.
func newSharedAllowRead() *sharedAllowRead {
	return &sharedAllowRead{running: nil, next: nil, mu: sync.Mutex{}}
}

// do returns the result of a read that begins after the call of do. The first
// request that asks for a read runs it, also when its client goes away, because
// other requests wait for the result.
func (s *sharedAllowRead) do(
	ctx context.Context, read func(context.Context) (allowRead, error),
) (allowRead, error) {
	if s == nil {
		return read(ctx)
	}

	s.mu.Lock()

	if call := s.next; call != nil {
		s.mu.Unlock()

		select {
		case <-call.done:
			return call.result, call.err
		case <-ctx.Done():
			// Nothing was read, so this is an outage and no refusal of the address.
			return allowRead{list: "", enabled: false}, fmt.Errorf(
				"%w: wait for the IP allowlist settings: %w", namespace.ErrUnavailable, ctx.Err(),
			)
		}
	}

	call := &allowReadCall{
		done: make(chan struct{}), err: errAllowReadStopped, result: allowRead{list: "", enabled: false},
	}
	before := s.running
	s.next = call
	s.mu.Unlock()

	if before != nil {
		<-before.done
	}

	s.mu.Lock()
	s.running, s.next = call, nil
	s.mu.Unlock()

	defer close(call.done)

	own, cancel := context.WithTimeout(context.WithoutCancel(ctx), allowReadTimeout)
	defer cancel()

	result, err := read(own)
	if errors.Is(err, context.DeadlineExceeded) {
		err = fmt.Errorf("%w: %w", namespace.ErrUnavailable, err)
	}

	call.result, call.err = result, err

	return result, err
}
