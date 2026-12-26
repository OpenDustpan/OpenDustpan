package bodygate_test

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/bodygate"
)

// reader is the connection of a client that needs pause for each write of an answer.
type reader struct {
	http.ResponseWriter
	*clock

	pause    time.Duration
	deadline time.Time
	taken    int
	err      error
}

func (r *reader) SetWriteDeadline(t time.Time) error {
	if r.err == nil {
		r.deadline = t
	}

	return r.err
}

func (r *reader) Write(p []byte) (int, error) {
	if left := r.deadline.Sub(r.now()); !r.deadline.IsZero() && left < r.pause {
		r.pass(left)

		return 0, os.ErrDeadlineExceeded
	}

	r.pass(r.pause)

	r.taken += len(p)

	return len(p), nil
}

// TestAnswerMustBeTakenInTime proves the limits of an answer under a reservation.
func TestAnswerMustBeTakenInTime(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]answerCase{
		"fast":                 {chunks: 100, pause: 0, err: nil, ok: true, end: 0},
		"steady":               {chunks: 100, pause: 2 * time.Second, err: nil, ok: true, end: 200 * time.Second},
		"takes nothing":        {chunks: 1, pause: time.Hour, err: nil, ok: false, end: bodygate.StallTime},
		"steady for too long":  {chunks: 999, pause: 2 * time.Second, err: nil, ok: false, end: bodygate.BodyTime},
		"no deadline possible": {chunks: 9, pause: 0, err: errBroken, ok: false, end: 0},
		"no deadline supported, too long": {
			chunks: 999, pause: 2 * time.Second, err: http.ErrNotSupported, ok: false, end: bodygate.BodyTime,
		},
		"no deadline supported": {chunks: 9, pause: 0, err: http.ErrNotSupported, ok: true, end: 0},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			tc.run(t)
		})
	}
}

// answerCase is an answer of some chunks to a client that needs pause for each.
type answerCase struct {
	chunks int
	pause  time.Duration
	err    error
	ok     bool
	end    time.Duration
}

func (tc answerCase) run(t *testing.T) {
	t.Helper()

	c := &reader{
		ResponseWriter: httptest.NewRecorder(),
		clock:          newClock(),
		pause:          tc.pause,
		deadline:       time.Time{},
		taken:          0,
		err:            tc.err,
	}

	lease, err := open(t, bodygate.NewWithClock(0, c.now), "a", 1)
	if err != nil {
		t.Fatal(err)
	}

	w, size, start := lease.Paced(c), tc.chunks*bodygate.ProgressBytes, c.now()

	n, err := w.Write(make([]byte, size))
	if (err == nil) != tc.ok || c.now().Sub(start) != tc.end || n != c.taken || (tc.ok && n != size) {
		t.Errorf("write = %d of %d, %v after %v, want ok %v after %v", n, size, err, c.now().Sub(start), tc.ok, tc.end)
	}

	if tc.ok && !c.deadline.IsZero() {
		t.Error("a deadline stays after the write")
	}

	c.pause, start = 0, c.now()

	if _, again := w.Write([]byte("x")); (again == nil) != tc.ok || c.now().Sub(start) != 0 {
		t.Errorf("the next write = %v, want ok %v", again, tc.ok)
	}
}

// TestClientThatReadsNothing sends a good request to a real server and does not read
// the answer. The reservation must end.
func TestClientThatReadsNothing(t *testing.T) {
	t.Parallel()

	for name, http2 := range map[string]bool{"HTTP/1.1": false, "HTTP/2": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			g, ended := bodygate.New(0), make(chan error, 1)

			srv := httptest.NewUnstartedServer(largeAnswer(t, g, ended))
			srv.EnableHTTP2 = http2
			srv.StartTLS()
			t.Cleanup(srv.Close)

			req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, srv.URL, strings.NewReader("body"))
			if err != nil {
				t.Fatal(err)
			}

			resp, err := srv.Client().Do(req)
			if err != nil {
				t.Fatal(err)
			}

			defer func() { _ = resp.Body.Close() == nil }()

			if err := <-ended; !errors.Is(err, os.ErrDeadlineExceeded) || g.InFlight() != 0 {
				t.Errorf("write = %v, %d bytes held, want a deadline error and 0", err, g.InFlight())
			}
		})
	}
}

// largeAnswer answers 64 MiB under a reservation, and gives the error of the write to
// ended after the release.
func largeAnswer(t *testing.T, g *bodygate.Gate, ended chan<- error) http.HandlerFunc {
	t.Helper()

	return func(w http.ResponseWriter, r *http.Request) {
		lease, err := g.Open(w, r, "a", 1<<20)
		if err != nil {
			t.Error(err)

			return
		}

		if _, err = io.Copy(io.Discard, r.Body); err != nil {
			t.Error(err)
		}

		_, err = lease.Paced(w).Write(make([]byte, 64<<20))
		lease.Release()
		ended <- err
	}
}
