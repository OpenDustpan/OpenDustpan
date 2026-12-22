package tofuhttp

import (
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/bodygate"
	"opendustpan.org/opendustpan/pkg/gate"
)

// readResult is what one request saw in readInTime.
type readResult struct {
	plain []byte
	err   error
	// canceled is true when the context of the request ended after the read,
	// while the handler still worked.
	canceled bool
}

// testLease returns a lease that holds more than the bodies of the tests.
func testLease(t *testing.T) *bodygate.Lease {
	t.Helper()

	lease, ok := bodygate.NewLease(bodygate.New(1<<20), 1)
	if !ok {
		t.Error("no lease")
	}

	return lease
}

// serveRead starts a server whose handler reads the body in timeout and then
// works for work.
func serveRead(t *testing.T, timeout, work time.Duration) (string, <-chan readResult) {
	t.Helper()

	results := make(chan readResult, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var res readResult

		lease := testLease(t)
		defer lease.Release()

		res.plain, res.err = readInTime(w, r, stateRead{limit: 8, timeout: timeout, lease: lease})
		if res.err == nil {
			select {
			case <-r.Context().Done():
				res.canceled = true
			case <-time.After(work):
			}
		}

		results <- res
	}))
	t.Cleanup(srv.Close)

	return strings.TrimPrefix(srv.URL, "http://"), results
}

// send opens a connection and sends the head of a POST with a body of 8 bytes,
// and then body.
func send(t *testing.T, addr, body string) {
	t.Helper()

	var d net.Dialer

	c, err := d.DialContext(t.Context(), "tcp", addr)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		if closeErr := c.Close(); closeErr != nil {
			t.Errorf("close: %v", closeErr)
		}
	})

	if _, err = io.WriteString(c, "POST / HTTP/1.1\r\nHost: x\r\nContent-Length: 8\r\n\r\n"+body); err != nil {
		t.Fatal(err)
	}
}

// TestReadInTimeEndsASlowBody sends a part of the body and then nothing.
func TestReadInTimeEndsASlowBody(t *testing.T) {
	t.Parallel()

	addr, results := serveRead(t, 100*time.Millisecond, 0)
	send(t, addr, "half")

	select {
	case res := <-results:
		if !errors.Is(res.err, os.ErrDeadlineExceeded) || res.plain != nil {
			t.Errorf("readInTime = %q, %v, want a deadline error and no body", res.plain, res.err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the read of a slow body did not end")
	}
}

// TestReadInTimeRemovesTheDeadline sends a whole body to a handler that works
// longer than the timeout. The deadline of the read does not cancel the work.
func TestReadInTimeRemovesTheDeadline(t *testing.T) {
	t.Parallel()

	addr, results := serveRead(t, 200*time.Millisecond, time.Second)
	send(t, addr, "01234567")

	if res := <-results; res.err != nil || string(res.plain) != "01234567" || res.canceled {
		t.Errorf("readInTime = %q, %v, canceled %v, want the body and a live request", res.plain, res.err, res.canceled)
	}
}

// TestReadInTimeNeedsADeadline gives a writer that cannot set a deadline. The
// read fails, and it reads no byte.
func TestReadInTimeNeedsADeadline(t *testing.T) {
	t.Parallel()

	body := strings.NewReader("0123")
	lease := testLease(t)
	defer lease.Release()

	plain, err := readInTime(
		httptest.NewRecorder(),
		httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", body),
		stateRead{limit: 8, timeout: time.Minute, lease: lease},
	)
	if !errors.Is(err, http.ErrNotSupported) || plain != nil || body.Len() != 4 {
		t.Errorf("readInTime = %q, %v with %d bytes left, want ErrNotSupported and no read", plain, err, body.Len())
	}

	if errors.Is(err, gate.ErrLimit) {
		t.Error("the error names a limit, want a fault")
	}
}

// deadlineWriter keeps each read deadline that it gets. It fails the call with
// the number failAt, counted from 1.
type deadlineWriter struct {
	http.ResponseWriter

	reads  []time.Time
	failAt int
}

func (w *deadlineWriter) SetReadDeadline(t time.Time) error {
	w.reads = append(w.reads, t)
	if len(w.reads) == w.failAt {
		return io.ErrClosedPipe
	}

	return nil
}

// TestReadInTimeSetsAndRemovesTheDeadline checks the two calls at the writer,
// so that no removal by the HTTP server hides a missing one.
func TestReadInTimeSetsAndRemovesTheDeadline(t *testing.T) {
	t.Parallel()

	for failAt, want := range []error{nil, io.ErrClosedPipe, io.ErrClosedPipe} {
		w := &deadlineWriter{ResponseWriter: nil, reads: nil, failAt: failAt}
		lease := testLease(t)
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", strings.NewReader("0123"))

		plain, err := readInTime(w, req, stateRead{limit: 8, timeout: time.Minute, lease: lease})
		if !errors.Is(err, want) || (want == nil) != (string(plain) == "0123") {
			t.Errorf("failure at call %d: readInTime = %q, %v, want the error %v", failAt, plain, err, want)
		}

		if want == nil && (len(w.reads) != 2 || w.reads[0].IsZero() || !w.reads[1].IsZero()) {
			t.Errorf("deadlines = %v, want one time and then the zero time", w.reads)
		}

		lease.Release()
	}
}
