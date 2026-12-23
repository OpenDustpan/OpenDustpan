package bodygate_test

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"testing/synctest"
	"time"

	"opendustpan.org/opendustpan/internal/bodygate"
)

var errBroken = errors.New("broken")

// client is a connection that sends size bytes every pause, count times, and then
// ends the body. It stops at the read deadline, as a real connection does.
type client struct {
	http.ResponseWriter

	size     int
	pause    time.Duration
	count    int
	deadline time.Time
	// deadlines is false for a connection that cannot set one.
	deadlines bool
	err       error
}

func (c *client) SetReadDeadline(t time.Time) error {
	if !c.deadlines {
		return http.ErrNotSupported
	}

	if c.err != nil {
		return c.err
	}

	c.deadline = t

	return nil
}

func (c *client) Read(p []byte) (int, error) {
	if !c.deadline.IsZero() && time.Until(c.deadline) < c.pause {
		<-time.After(time.Until(c.deadline))

		return 0, os.ErrDeadlineExceeded
	}

	<-time.After(c.pause)

	if c.count == 0 {
		return 0, io.EOF
	}

	c.count--

	return min(c.size, len(p)), nil
}

func (c *client) Close() error { return nil }

// read opens a lease for c and reads the body with work of the server after each
// read. It returns the time until the read ended.
func read(t *testing.T, c *client, finish, work time.Duration) (*bodygate.Lease, time.Duration, error) {
	t.Helper()

	r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", c)

	lease, err := bodygate.New(0).Open(c, r, "a", 1)
	if err != nil {
		t.Fatal(err)
	}

	start := time.Now()

	if finish != 0 {
		lease.FinishBy(start.Add(finish))
		lease.FinishBy(start.Add(2 * finish)) // A later time changes nothing.
	}

	buf := make([]byte, 64<<10)

	for {
		if _, err = r.Body.Read(buf); err != nil {
			break
		}

		<-time.After(work)
	}

	if _, again := r.Body.Read(buf); !errors.Is(again, err) {
		t.Errorf("a read after the end = %v, want %v", again, err)
	}

	return lease, time.Since(start), err
}

// TestBodyMustArriveInTime proves the limits of a body that holds a reservation.
func TestBodyMustArriveInTime(t *testing.T) {
	t.Parallel()

	const chunk = bodygate.ProgressBytes

	for _, tc := range []struct {
		name         string
		size, count  int
		pause        time.Duration
		finish, work time.Duration
		noDeadlines  bool
		want         error
		end          time.Duration
	}{
		{name: "stops at once", size: chunk, count: 0, pause: time.Hour, finish: 0, work: 0, noDeadlines: false, want: bodygate.ErrSlow, end: bodygate.StallTime},
		{name: "one byte each second", size: 1, count: 99, pause: time.Second, finish: 0, work: 0, noDeadlines: false, want: bodygate.ErrSlow, end: bodygate.StallTime},
		{name: "small body in time", size: 10, count: 2, pause: 900 * time.Millisecond, finish: 0, work: 0, noDeadlines: false, want: io.EOF, end: 2700 * time.Millisecond},
		{name: "steady body", size: chunk, count: 100, pause: 2 * time.Second, finish: 0, work: 0, noDeadlines: false, want: io.EOF, end: 202 * time.Second},
		{name: "steady body for too long", size: chunk, count: 999, pause: 2 * time.Second, finish: 0, work: 0, noDeadlines: false, want: bodygate.ErrSlow, end: bodygate.BodyTime},
		{name: "slow server", size: 10, count: 5, pause: time.Millisecond, work: time.Minute, finish: 0, noDeadlines: false, want: io.EOF, end: 5*time.Minute + 6*time.Millisecond},
		{name: "finish time", size: chunk, count: 99, pause: 2 * time.Second, finish: 9 * time.Second, work: 0, noDeadlines: false, want: os.ErrDeadlineExceeded, end: 9 * time.Second},
		{name: "no deadlines", size: 1, count: 99, pause: time.Second, noDeadlines: true, finish: 0, work: 0, want: bodygate.ErrSlow, end: bodygate.StallTime},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			synctest.Test(t, func(t *testing.T) {
				c := &client{
					ResponseWriter: httptest.NewRecorder(),
					deadline:       time.Time{},
					err:            nil,
					size:           tc.size,
					count:          tc.count,
					pause:          tc.pause,
					deadlines:      !tc.noDeadlines,
				}
				lease, end, err := read(t, c, tc.finish, tc.work)

				if !errors.Is(err, tc.want) || end != tc.end {
					t.Errorf("the read ended with %v after %v, want %v after %v", err, end, tc.want, tc.end)
				}

				if slow := errors.Is(tc.want, bodygate.ErrSlow); lease.Slow() != slow {
					t.Errorf("Slow() = %v, want %v", lease.Slow(), slow)
				}

				if errors.Is(tc.want, io.EOF) && !c.deadline.IsZero() {
					t.Error("a deadline stays after the end of the body")
				}
			})
		})
	}
}

// TestDeadlineFailureStopsTheRead proves that the server reads nothing when it
// cannot limit the time.
func TestDeadlineFailureStopsTheRead(t *testing.T) {
	t.Parallel()

	c := &client{
		ResponseWriter: httptest.NewRecorder(),
		pause:          0,
		deadline:       time.Time{},
		size:           1,
		count:          1,
		deadlines:      true,
		err:            errBroken,
	}

	if _, _, err := read(t, c, 0, 0); !errors.Is(err, errBroken) || c.count != 1 {
		t.Errorf("the read = %v with %d chunks left, want the error and no read", err, c.count)
	}
}
