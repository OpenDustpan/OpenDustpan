package pulumi

import (
	"bytes"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/bodygate"
)

// TestGrowthAboveThePartOfOnePerson proves that a body that grows above the part of
// its sender gets the answer that names this limit.
func TestGrowthAboveThePartOfOnePerson(t *testing.T) {
	t.Parallel()

	h, w := listHandler(t, 64<<20), httptest.NewRecorder()

	first, err := h.gate.Open(w, bodyRequest(t, strings.NewReader("")), "a", 31<<20)
	if err != nil {
		t.Fatal(err)
	}

	if err := first.Charge(31 << 20); err != nil {
		t.Fatal(err)
	}

	defer first.Release()

	serveBody(h, w, bodyRequest(t, strings.NewReader(emptyValues(20_000))), valuesRoute(noValues(t)))

	if w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), bodygate.ErrOwnerFull.Error()) {
		t.Errorf("status %d: %s", w.Code, w.Body)
	}
}

// slowClient is a client of a test with its own time. It sends size bytes of spaces in
// each pause and never ends its body. It takes nothing of a large answer.
type slowClient struct {
	*httptest.ResponseRecorder

	at          time.Time
	pause       time.Duration
	size        int
	read, write time.Time
	// err is the answer to each new deadline.
	err error
}

func newSlowClient(pause time.Duration) *slowClient {
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

	return &slowClient{
		ResponseRecorder: httptest.NewRecorder(), at: at, pause: pause, size: 1 << 10,
		read: time.Time{}, write: time.Time{}, err: nil,
	}
}

func (c *slowClient) SetReadDeadline(at time.Time) error {
	c.read = at

	return c.err
}

func (c *slowClient) SetWriteDeadline(at time.Time) error {
	c.write = at

	return c.err
}

func (c *slowClient) Read(p []byte) (int, error) {
	if c.read.Sub(c.at) < c.pause {
		c.at = c.read

		return 0, os.ErrDeadlineExceeded
	}

	c.at = c.at.Add(c.pause)

	return copy(p, bytes.Repeat([]byte(" "), c.size)), nil
}

func (c *slowClient) Write(p []byte) (int, error) {
	if len(p) < c.size {
		n, err := c.ResponseRecorder.Write(p)

		return n, errors.Join(err)
	}

	c.at = c.write

	return 0, os.ErrDeadlineExceeded
}

// handler returns a handler whose gate has the time of the client, and that time now.
func (c *slowClient) handler(t *testing.T) (*Handler, time.Time) {
	t.Helper()

	h := listHandler(t, 0)
	h.gate = bodygate.NewWithClock(0, func() time.Time { return c.at })

	return h, c.at
}

// TestRefusedBodyEnds proves that the rest of a refused body holds the request for
// at most 10 seconds, and does not change the answer when it is slow.
func TestRefusedBodyEnds(t *testing.T) {
	t.Parallel()

	for pause, want := range map[time.Duration]time.Duration{
		10 * time.Millisecond: 10 * time.Second, time.Second: bodygate.StallTime,
	} {
		c := newSlowClient(pause)
		h, start := c.handler(t)
		r := bodyRequest(t, c)

		lease, err := h.gate.Open(c, r, "a", 1)
		if err != nil {
			t.Fatal(err)
		}

		h.refuseBody(c, r, lease, 1<<30, errInvalidBody)

		if end := c.at.Sub(start); end != want || c.Code != http.StatusBadRequest {
			t.Errorf("1 KiB each %v: status %d after %v, want 400 after %v", pause, c.Code, end, want)
		}
	}
}

// TestStalledCompressedBodyIsBusy proves that a compressed body that stops before
// its first byte is one to try again, and not an invalid one.
func TestStalledCompressedBodyIsBusy(t *testing.T) {
	t.Parallel()

	for _, encoding := range []string{"", "gzip"} {
		c := newSlowClient(time.Hour)
		h, start := c.handler(t)
		r := bodyRequest(t, c)
		r.Header.Set("Content-Encoding", encoding)

		serveBody(h, c, r, valuesRoute(noValues(t)))

		if c.Code != http.StatusServiceUnavailable || c.Header().Get("Retry-After") == "" ||
			c.at.Sub(start) != bodygate.StallTime {
			t.Errorf("encoding %q: status %d after %v: %s", encoding, c.Code, c.at.Sub(start), c.Body)
		}
	}
}

// TestUnreadAnswerEndsTheReservation proves that a client that does not read its
// answer holds the memory only for the time of one stall.
func TestUnreadAnswerEndsTheReservation(t *testing.T) {
	t.Parallel()

	c := newSlowClient(0)
	h, start := c.handler(t)

	serveBody(h, c, bodyRequest(t, strings.NewReader(`{"values":["YQ=="]}`)),
		valuesRoute(func(w http.ResponseWriter, _ [][]byte) {
			h.writeJSON(t.Context(), w, http.StatusOK, strings.Repeat("a", 1<<20))
		}))

	if end := c.at.Sub(start); end != bodygate.StallTime || h.gate.InFlight() != 0 {
		t.Errorf("the route ended after %v with %d bytes, want %v and 0", end, h.gate.InFlight(), bodygate.StallTime)
	}
}
