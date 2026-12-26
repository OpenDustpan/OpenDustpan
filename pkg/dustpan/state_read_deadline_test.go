package dustpan_test

import (
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/api/tofuhttp"
	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/dustpan"
)

// deadlineListener records each read deadline that the server sets on a
// connection, with the time that was left at that moment.
type deadlineListener struct {
	net.Listener

	mu    sync.Mutex
	reads []time.Duration
}

func (l *deadlineListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, fmt.Errorf("accept: %w", err)
	}

	return &deadlineConn{Conn: c, listener: l}, nil
}

// add records the deadline t. A zero time is recorded as 0.
func (l *deadlineListener) add(t time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()

	left := time.Duration(0)
	if !t.IsZero() {
		left = time.Until(t)
	}

	l.reads = append(l.reads, left)
}

type deadlineConn struct {
	net.Conn

	listener *deadlineListener
}

func (c *deadlineConn) SetReadDeadline(t time.Time) error {
	c.listener.add(t)

	if err := c.Conn.SetReadDeadline(t); err != nil {
		return fmt.Errorf("set read deadline: %w", err)
	}

	return nil
}

// TestStateReadDeadlineReachesTheConnection sends an unlocked state write
// through the whole server. The read of the state for the gates has a deadline
// on the connection, and the server removes it after the read.
func TestStateReadDeadlineReachesTheConnection(t *testing.T) {
	t.Parallel()

	// This fixture has the store of the gates, so the server reads the state
	// for them.
	f := setupJobGate(t, func(*sqlite.Store) (time.Time, []dustpan.Option) {
		return time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), nil
	}).f

	ts := httptest.NewUnstartedServer(f.srv.Handler())
	rec := &deadlineListener{Listener: ts.Listener, mu: sync.Mutex{}, reads: nil}
	ts.Listener = rec
	ts.Start()
	t.Cleanup(ts.Close)

	f.server = ts

	const next = `{"version":4,"terraform_version":"1.10.0","serial":2,"lineage":"l1","outputs":{},"resources":[]}`
	if code, body := tofuDo(t, f, http.MethodPost, next); code != http.StatusOK {
		t.Fatalf("unlocked state write = %d, want 200: %s", code, body)
	}

	rec.mu.Lock()
	defer rec.mu.Unlock()

	set := -1

	for i, left := range rec.reads {
		if left > tofuhttp.StateReadTimeout-10*time.Second && left <= tofuhttp.StateReadTimeout {
			set = i
		}
	}

	if set < 0 {
		t.Fatalf("read deadlines = %v, want one of %s", rec.reads, tofuhttp.StateReadTimeout)
	}

	if set+1 >= len(rec.reads) || rec.reads[set+1] != 0 {
		t.Errorf("read deadlines = %v, want the deadline removed after the read", rec.reads)
	}
}
