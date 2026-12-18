package postgres

import (
	"sync"
	"testing"
)

// sever closes every connection that the proxy forwards, and refuses each new
// connection until restore. It models a database that stopped.
func (p *holdProxy) sever() {
	p.mu.Lock()
	defer p.mu.Unlock()

	p.held = true

	for _, conn := range p.conns {
		closeQuietly(conn)
	}

	p.conns = nil
}

// restore makes the proxy forward new connections again.
func (p *holdProxy) restore() {
	p.mu.Lock()
	defer p.mu.Unlock()

	p.held = false
}

// TestPingAfterOutageLeavesNoStaleConnection proves that, once Ping answers
// after an outage, no connection of the old session stays in the pool: the
// next statements all succeed. One connection is in use during the outage, so
// it looks open and returns to the pool after the ping. A probe that answered
// before made the first request after the outage answer 503.
func TestPingAfterOutageLeavesNoStaleConnection(t *testing.T) {
	t.Parallel()

	proxy, proxied := startHoldProxy(t, testURL(t))
	s := openStoreURL(t, proxied)

	size := int(min(s.pool.Config().MaxConns, 6))
	if size < 2 {
		t.Skip("the pool holds fewer than two connections")
	}

	busy, err := s.pool.Acquire(t.Context())
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}

	proxy.sever()

	if pingErr := s.Ping(t.Context()); pingErr == nil {
		t.Fatal("Ping answered while the database was down")
	}

	proxy.restore()

	waitFor(t, func() bool { return s.Ping(t.Context()) == nil })

	// The connection that was in use during the outage returns after the ping.
	busy.Release()

	var wg sync.WaitGroup

	errs := make(chan error, size)

	for range size {
		wg.Go(func() {
			if _, execErr := s.pool.Exec(t.Context(), "SELECT 1"); execErr != nil {
				errs <- execErr
			}
		})
	}

	wg.Wait()
	close(errs)

	for execErr := range errs {
		t.Errorf("statement after a Ping that answered: %v", execErr)
	}

	if s.PoolResets() == 0 {
		t.Error("the failed ping did not reset the pool")
	}
}

// TestPingChecksIdleConnections proves that Ping does not answer while an idle
// connection of the old session is in the pool, even when another connection
// of the pool is good. The first Ping fails and closes the stale connection,
// and the next one answers.
func TestPingChecksIdleConnections(t *testing.T) {
	t.Parallel()

	proxy, proxied := startHoldProxy(t, testURL(t))
	s := openStoreURL(t, proxied)

	if s.pool.Config().MaxConns < 2 {
		t.Skip("the pool holds fewer than two connections")
	}

	stale, err := s.pool.Acquire(t.Context())
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}

	proxy.sever()
	proxy.restore()

	fresh, err := s.pool.Acquire(t.Context())
	if err != nil {
		t.Fatalf("acquire the second connection: %v", err)
	}

	// The pool hands out the connection that it released last, so the next Ping
	// takes the good one first.
	fresh.Release()
	stale.Release()

	if pingErr := s.Ping(t.Context()); pingErr == nil {
		t.Fatal("Ping answered while an idle connection was stale")
	}

	if pingErr := s.Ping(t.Context()); pingErr != nil {
		t.Fatalf("Ping after the stale connection closed: %v", pingErr)
	}
}
