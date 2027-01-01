package bodygate_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"opendustpan.org/opendustpan/internal/bodygate"
)

var errBroken = errors.New("broken")

// clock is the time of a test. It moves only when the test or a client says so.
type clock struct{ at time.Time }

func newClock() *clock { return &clock{at: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)} }

func (c *clock) now() time.Time { return c.at }

func (c *clock) pass(d time.Duration) { c.at = c.at.Add(d) }

// client is a connection that sends size bytes every pause, count times, and then
// ends the body. It stops at the read deadline, as a real connection does.
type client struct {
	http.ResponseWriter
	*clock

	size     int
	pause    time.Duration
	count    int
	deadline time.Time
	// deadlines is false for a connection that cannot set one.
	deadlines bool
	err       error
	// wait runs at the start of each read, when it is not nil.
	wait func()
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
	if c.wait != nil {
		c.wait()
	}

	if !c.deadline.IsZero() && c.deadline.Sub(c.now()) < c.pause {
		c.pass(c.deadline.Sub(c.now()))

		return 0, os.ErrDeadlineExceeded
	}

	c.pass(c.pause)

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

	lease, err := bodygate.NewWithClock(0, c.now).Open(c, r, "a", 1)
	if err != nil {
		t.Fatal(err)
	}

	start := c.now()

	if finish != 0 {
		lease.FinishIn(finish)
		lease.FinishIn(2 * finish) // A later time changes nothing.
	}

	buf := make([]byte, 64<<10)

	for {
		if _, err = r.Body.Read(buf); err != nil {
			break
		}

		c.pass(work)
	}

	if _, again := r.Body.Read(buf); !errors.Is(again, err) {
		t.Errorf("a read after the end = %v, want %v", again, err)
	}

	return lease, c.now().Sub(start), err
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

			c := &client{
				ResponseWriter: httptest.NewRecorder(), clock: newClock(), wait: nil,
				deadline:  time.Time{},
				err:       nil,
				size:      tc.size,
				count:     tc.count,
				pause:     tc.pause,
				deadlines: !tc.noDeadlines,
			}
			lease, end, err := read(t, c, tc.finish, tc.work)

			if !errors.Is(err, tc.want) || end != tc.end {
				t.Errorf("the read ended with %v after %v, want %v after %v", err, end, tc.want, tc.end)
			}

			if slow := errors.Is(tc.want, bodygate.ErrSlow); errors.Is(lease.Refusal(), bodygate.ErrSlow) != slow {
				t.Errorf("Refusal() = %v, slow is %v", lease.Refusal(), slow)
			}

			if errors.Is(tc.want, io.EOF) && !c.deadline.IsZero() {
				t.Error("a deadline stays after the end of the body")
			}
		})
	}
}

// TestDeadlineFailureStopsTheRead proves that the server reads nothing when it
// cannot limit the time.
func TestDeadlineFailureStopsTheRead(t *testing.T) {
	t.Parallel()

	c := &client{
		ResponseWriter: httptest.NewRecorder(), clock: newClock(), wait: nil,
		pause:     0,
		deadline:  time.Time{},
		size:      1,
		count:     1,
		deadlines: true,
		err:       errBroken,
	}

	if _, _, err := read(t, c, 0, 0); !errors.Is(err, errBroken) || c.count != 1 {
		t.Errorf("the read = %v with %d chunks left, want the error and no read", err, c.count)
	}
}

// slow is a client that sends size bytes each half second.
func slow(size, count int) *client {
	return &client{
		ResponseWriter: httptest.NewRecorder(),
		clock:          newClock(),
		wait:           nil,
		size:           size,
		count:          count,
		pause:          500 * time.Millisecond,
		deadline:       time.Time{},
		deadlines:      true,
		err:            nil,
	}
}

// openBody reserves n bytes in g for the body of c, for the person "a".
func openBody(t *testing.T, g *bodygate.Gate, c *client, encoding string, n int64) (*bodygate.Lease, io.Reader) {
	t.Helper()

	r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", c)
	r.Header.Set("Content-Encoding", encoding)

	lease, err := g.Open(c, r, "a", n)
	if err != nil {
		t.Fatal(err)
	}

	return lease, r.Body
}

// TestBodyHoldsWhatArrived proves that a body has only the bytes that arrived, up to
// its declared size.
func TestBodyHoldsWhatArrived(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		encoding string
		declared int64
		// extra is what the server charges for its own use of the body.
		extra int64
		want  []int64
	}{
		"plain":           {"", 2500, 0, []int64{0, 1000, 2000, 2500, 2500}},
		"far below":       {"", 1 << 30, 0, []int64{0, 1000, 2000, 3000, 4000}},
		"compressed":      {"GZIP", 1 << 30, 0, []int64{0, 8000, 16000, 24000, 32000}},
		"with other cost": {"", 1 << 30, 7, []int64{7, 1007, 2007, 3007, 4007}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			c := slow(1000, 9)

			lease, body := openBody(t, bodygate.NewWithClock(4<<30, c.now), c, tc.encoding, tc.declared)
			if err := lease.Charge(tc.extra); err != nil {
				t.Fatal(err)
			}

			for i, want := range tc.want {
				if lease.Held() != want {
					t.Errorf("after %d reads: %d bytes, want %d", i, lease.Held(), want)
				}

				if _, err := body.Read(make([]byte, 1000)); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

// TestBodyWithNoRoom proves that a body stops when its next bytes do not fit, and that its rest is still readable for a
// refusal.
func TestBodyWithNoRoom(t *testing.T) {
	t.Parallel()

	// The body has 2,000 of the 10,000 bytes when the other request comes.
	for name, tc := range map[string]struct {
		other string
		n     int64
		want  error
	}{
		"same person":    {"a", 3000, bodygate.ErrOwnerFull},
		"another person": {"b", 8000, bodygate.ErrFull},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			bodyWithNoRoom(t, tc.other, tc.n, tc.want)
		})
	}
}

func bodyWithNoRoom(t *testing.T, other string, n int64, want error) {
	t.Helper()

	c := slow(1000, 5)
	g := bodygate.NewWithClock(10_000, c.now)
	lease, body := openBody(t, g, c, "", 5000)
	buf := make([]byte, 1000)

	for range 2 {
		if _, err := body.Read(buf); err != nil {
			t.Fatal(err)
		}
	}

	if _, err := open(t, g, other, n); err != nil {
		t.Fatal(err)
	}

	if got, err := body.Read(buf); got != 0 || !errors.Is(err, want) || !errors.Is(lease.Refusal(), want) {
		t.Errorf("read = %d, %v, refusal %v, want %v", got, err, lease.Refusal(), want)
	}

	if err := lease.Discard(1 << 20); err != nil || c.count != 0 || g.InFlight() != n {
		t.Errorf("discard = %v, %d chunks left, %d bytes held, want none and %d", err, c.count, g.InFlight(), n)
	}
}

// TestDiscardOfASlowBody proves that a slow body gets no more time after its refusal.
func TestDiscardOfASlowBody(t *testing.T) {
	t.Parallel()

	c := slow(1, 99)

	lease, end, err := read(t, c, 0, 0)
	if lease == nil || !errors.Is(err, bodygate.ErrSlow) {
		t.Fatal(err)
	}

	left := c.count
	if err := lease.Discard(1 << 20); !errors.Is(err, bodygate.ErrSlow) || c.count != left {
		t.Errorf("discard after %v = %v with %d reads, want ErrSlow and none", end, err, left-c.count)
	}
}

// TestDeadlineOfASlowBodyStays proves that the server does not wait after the handler
// for the rest of a body that stopped, and that the release gives it no more time.
func TestDeadlineOfASlowBodyStays(t *testing.T) {
	t.Parallel()

	c := slow(1, 99)
	c.pause = time.Hour

	lease, _, err := read(t, c, 0, 0)
	if lease == nil {
		t.Fatal(err)
	}

	end := c.deadline

	lease.Release()

	if !errors.Is(err, bodygate.ErrSlow) || end.IsZero() || !c.deadline.Equal(end) {
		t.Errorf("read = %v, deadline %v, want ErrSlow and still %v", err, c.deadline, end)
	}
}

// TestReadAfterRelease proves that a store that still reads the body after the end of
// the handler does not touch the connection.
func TestReadAfterRelease(t *testing.T) {
	t.Parallel()

	reading, resume, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	c := slow(1000, 9)
	c.pause = 0
	c.wait = func() {
		close(reading)
		<-resume
	}

	lease, body := openBody(t, bodygate.NewWithClock(0, newClock().now), c, "", 1000)

	go func() {
		defer close(done)

		_, err := body.Read(make([]byte, 1000))
		if err != nil {
			t.Errorf("a read that runs at the release = %v", err)
		}

		if _, err = body.Read(make([]byte, 1000)); !errors.Is(err, http.ErrBodyReadAfterClose) {
			t.Errorf("a read after the release = %v, want ErrBodyReadAfterClose", err)
		}
	}()

	<-reading
	lease.Release()

	if left := c.deadline.Sub(newClock().now()); left != 10*time.Second {
		t.Errorf("the rest of the body has %v, want 10 seconds", left)
	}

	// The next request of the connection sets its own deadline.
	next := newClock().now().Add(time.Hour)
	c.deadline = next

	close(resume)
	<-done

	if !c.deadline.Equal(next) || c.count != 8 {
		t.Errorf("deadline %v, %d chunks left, want no change after the release", c.deadline, c.count)
	}
}

// TestWriterThatHidesTheDeadline proves that a request of a real server fails when a
// layer hides the deadlines of the connection. Else the time limits would end nothing.
func TestWriterThatHidesTheDeadline(t *testing.T) {
	t.Parallel()

	hidden := struct{ http.ResponseWriter }{httptest.NewRecorder()}
	ctx := context.WithValue(t.Context(), http.ServerContextKey, new(http.Server))
	r := httptest.NewRequestWithContext(ctx, http.MethodPost, "/", strings.NewReader("body"))

	lease, err := bodygate.New(0).Open(hidden, r, "a", 1)
	if err != nil {
		t.Fatal(err)
	}

	if n, err := r.Body.Read(make([]byte, 4)); n != 0 || !errors.Is(err, http.ErrNotSupported) {
		t.Errorf("read = %d, %v, want no byte and ErrNotSupported", n, err)
	}

	if n, err := lease.Paced(hidden).Write([]byte("answer")); n != 0 || !errors.Is(err, http.ErrNotSupported) {
		t.Errorf("write = %d, %v, want no byte and ErrNotSupported", n, err)
	}
}

// TestBodyThatNeverFits proves that a body gets its own error when the server needs more
// memory for it than the whole gate has. A retry cannot help then.
func TestBodyThatNeverFits(t *testing.T) {
	t.Parallel()

	c := slow(1000, 5)
	lease, body := openBody(t, bodygate.NewWithClock(4000, c.now), c, "", 4000)

	if err := lease.Charge(2500); err != nil {
		t.Fatal(err)
	}

	chunk := make([]byte, 1000)

	if _, err := body.Read(chunk); err != nil {
		t.Fatal(err)
	}

	if _, err := body.Read(chunk); !errors.Is(err, bodygate.ErrNeverFits) ||
		!errors.Is(lease.Refusal(), bodygate.ErrNeverFits) {
		t.Errorf("read = %v, refusal %v, want ErrNeverFits", err, lease.Refusal())
	}

	if err := lease.Cover(1501); !errors.Is(err, bodygate.ErrNeverFits) {
		t.Errorf("cover = %v, want ErrNeverFits", err)
	}

	if err := lease.Discard(1 << 20); err != nil || c.count != 0 {
		t.Errorf("discard = %v with %d chunks left, want none", err, c.count)
	}
}

// TestUnreadRestHasADeadline proves that the HTTP server does not wait for ever for the
// rest of a body that the handler did not read. A whole body leaves no deadline.
func TestUnreadRestHasADeadline(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		bytes int64
		want  bool
	}{
		"no read": {0, true}, "a part": {2000, true}, "all bytes and no end": {3000, true}, "all": {4000, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			c := slow(1000, 3)
			lease, body := openBody(t, bodygate.NewWithClock(0, c.now), c, "", 3000)

			if _, err := io.CopyN(io.Discard, body, tc.bytes); err != nil && !errors.Is(err, io.EOF) {
				t.Fatal(err)
			}

			lease.Release()

			if got := c.deadline.Sub(c.now()) == 10*time.Second; got != tc.want || c.deadline.IsZero() == tc.want {
				t.Errorf("deadline %v at %v, want one: %t", c.deadline, c.now(), tc.want)
			}

			// A second release must not touch the next request of the connection.
			c.deadline = time.Time{}
			lease.Release()

			if !c.deadline.IsZero() {
				t.Error("a second release sets a deadline")
			}
		})
	}
}

// errWrappedEnd is a failure of the body that wraps io.EOF.
var errWrappedEnd = fmt.Errorf("the connection ended: %w", io.EOF)

// TestWrappedEndIsNoEnd proves that only the exact io.EOF ends the body: an error that
// wraps it stays an error.
func TestWrappedEndIsNoEnd(t *testing.T) {
	t.Parallel()

	c := slow(1, 0)
	r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", iotest.ErrReader(errWrappedEnd))

	lease, err := bodygate.NewWithClock(0, c.now).Open(c, r, "a", 1)
	if err != nil {
		t.Fatal(err)
	}

	defer lease.Release()

	for range 2 {
		if _, err := io.ReadAll(r.Body); !errors.Is(err, errWrappedEnd) {
			t.Errorf("read = %v, want the failure", err)
		}
	}
}
