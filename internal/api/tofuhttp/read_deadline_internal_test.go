package tofuhttp

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"opendustpan.org/opendustpan/internal/bodygate"
	"opendustpan.org/opendustpan/pkg/gate"
)

// readResult is what one request got from readInTime.
type readResult struct {
	plain []byte
	err   error
}

// testLease returns a lease that holds more than the bodies of the tests.
func testLease(w http.ResponseWriter, r *http.Request) (*bodygate.Lease, error) {
	lease, err := bodygate.New(1<<20).Open(w, r, "a person", 1)
	if err != nil {
		return nil, fmt.Errorf("open a lease: %w", err)
	}

	return lease, nil
}

// serveRead starts a server whose handler reads the body in timeout.
func serveRead(t *testing.T, timeout time.Duration) (string, <-chan readResult) {
	t.Helper()

	results := make(chan readResult, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		lease, err := testLease(w, r)
		if err != nil {
			results <- readResult{plain: nil, err: err}

			return
		}

		defer lease.Release()

		plain, err := readInTime(r, stateRead{limit: 8, timeout: timeout, lease: lease})
		results <- readResult{plain: plain, err: err}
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

// TestReadInTimeEndsASlowBody sends a part of the body and then nothing. The
// connection stays open, so only the deadline can end the read.
func TestReadInTimeEndsASlowBody(t *testing.T) {
	t.Parallel()

	addr, results := serveRead(t, 100*time.Millisecond)
	send(t, addr, "half")

	if res := <-results; !errors.Is(res.err, os.ErrDeadlineExceeded) || res.plain != nil {
		t.Errorf("readInTime = %q, %v, want a deadline error and no body", res.plain, res.err)
	}
}

// TestReadInTimeReadsAWholeBody sends a whole body on a connection that stays
// open.
func TestReadInTimeReadsAWholeBody(t *testing.T) {
	t.Parallel()

	addr, results := serveRead(t, time.Minute)
	send(t, addr, "01234567")

	if res := <-results; res.err != nil || string(res.plain) != "01234567" {
		t.Errorf("readInTime = %q, %v, want the body", res.plain, res.err)
	}
}

// TestReadInTimeNeedsADeadline gives a writer that cannot set a deadline on a real
// server. The read fails, and it reads no byte.
func TestReadInTimeNeedsADeadline(t *testing.T) {
	t.Parallel()

	body := strings.NewReader("0123")
	ctx := context.WithValue(t.Context(), http.ServerContextKey, new(http.Server))
	r := httptest.NewRequestWithContext(ctx, http.MethodPost, "/", body)

	lease, err := testLease(httptest.NewRecorder(), r)
	if err != nil {
		t.Fatal(err)
	}

	defer lease.Release()

	plain, err := readInTime(r, stateRead{limit: 8, timeout: time.Minute, lease: lease})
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

// setAndRemoved reports whether each deadline of reads has a removal after it.
func setAndRemoved(reads []time.Time) bool {
	for i, at := range reads {
		if at.IsZero() != (i%2 == 1) {
			return false
		}
	}

	return len(reads) > 0 && len(reads)%2 == 0
}

// TestReadInTimeSetsAndRemovesTheDeadline checks the calls at the writer, so that no
// removal by the HTTP server hides a missing one.
func TestReadInTimeSetsAndRemovesTheDeadline(t *testing.T) {
	t.Parallel()

	for failAt, want := range []error{nil, io.ErrClosedPipe, io.ErrClosedPipe} {
		w := &deadlineWriter{ResponseWriter: nil, reads: nil, failAt: failAt}
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", strings.NewReader("0123"))
		lease, err := testLease(w, req)
		if err != nil {
			t.Fatal(err)
		}

		plain, err := readInTime(req, stateRead{limit: 8, timeout: time.Minute, lease: lease})
		if !errors.Is(err, want) || (want == nil) != (string(plain) == "0123") {
			t.Errorf("failure at call %d: readInTime = %q, %v, want the error %v", failAt, plain, err, want)
		}

		lease.Release()

		if want == nil && !setAndRemoved(w.reads) {
			t.Errorf("deadlines = %v, want a time and then the zero time for each read", w.reads)
		}
	}
}

// TestReadInTimeKeepsTheDeadlineAfterAFailedRead checks that a body that fails,
// and a body over the size limit, leave a deadline at the connection. Without
// it the server waits for the rest of the body with no time limit.
func TestReadInTimeKeepsTheDeadlineAfterAFailedRead(t *testing.T) {
	t.Parallel()

	for name, body := range map[string]io.Reader{
		"a body that fails":   iotest.ErrReader(io.ErrUnexpectedEOF),
		"a body over 8 bytes": strings.NewReader("0123456789"),
	} {
		w := &deadlineWriter{ResponseWriter: nil, reads: nil, failAt: 0}
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", body)
		lease, err := testLease(w, req)
		if err != nil {
			t.Fatal(err)
		}

		if _, err = readInTime(req, stateRead{limit: 8, timeout: time.Minute, lease: lease}); err == nil {
			t.Errorf("%s: readInTime = nil, want an error", name)
		}

		lease.Release()

		if len(w.reads) == 0 || w.reads[len(w.reads)-1].IsZero() {
			t.Errorf("%s: deadlines = %v, want one at the end", name, w.reads)
		}
	}
}
