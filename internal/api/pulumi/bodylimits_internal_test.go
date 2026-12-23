package pulumi

import (
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"testing/synctest"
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

	defer first.Release()

	serveBody(h, w, bodyRequest(t, strings.NewReader(emptyValues(20_000))), valuesRoute(noValues(t)))

	if w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), bodygate.ErrOwnerFull.Error()) {
		t.Errorf("status %d: %s", w.Code, w.Body)
	}
}

// steadyBody sends 1 KiB in each pause and never ends.
type steadyBody struct{ pause time.Duration }

func (b steadyBody) Read(p []byte) (int, error) {
	<-time.After(b.pause)

	return min(len(p), 1<<10), nil
}

// TestRefusedBodyEnds proves that the rest of a refused body holds the request for
// at most 10 seconds, and does not change the answer when it is slow.
func TestRefusedBodyEnds(t *testing.T) {
	t.Parallel()

	for pause, want := range map[time.Duration]time.Duration{
		10 * time.Millisecond: 10 * time.Second, time.Second: bodygate.StallTime,
	} {
		synctest.Test(t, func(t *testing.T) {
			h, w, r := listHandler(t, 0), httptest.NewRecorder(), bodyRequest(t, steadyBody{pause: pause})

			lease, err := h.gate.Open(w, r, "a", 1)
			if err != nil {
				t.Fatal(err)
			}

			start := time.Now()
			h.refuseBody(w, r, lease, 1<<30, errInvalidBody)

			if end := time.Since(start); end != want || w.Code != http.StatusBadRequest {
				t.Errorf("1 KiB each %v: status %d after %v, want 400 after %v", pause, w.Code, end, want)
			}
		})
	}
}

// stalledClient is a client that sends the header of its request and then stops. It
// also takes nothing of its answer.
type stalledClient struct {
	*httptest.ResponseRecorder

	read, write time.Time
	// err is the answer to each new deadline.
	err error
}

func (c *stalledClient) SetReadDeadline(at time.Time) error {
	c.read = at

	return c.err
}

func (c *stalledClient) SetWriteDeadline(at time.Time) error {
	c.write = at

	return c.err
}

func (c *stalledClient) Read([]byte) (int, error) {
	<-time.After(time.Until(c.read))

	return 0, os.ErrDeadlineExceeded
}

func (c *stalledClient) Write([]byte) (int, error) {
	<-time.After(time.Until(c.write))

	return 0, os.ErrDeadlineExceeded
}

// TestStalledCompressedBodyIsBusy proves that a compressed body that stops before
// its first byte is one to try again, and not an invalid one.
func TestStalledCompressedBodyIsBusy(t *testing.T) {
	t.Parallel()

	for _, encoding := range []string{"", "gzip"} {
		synctest.Test(t, func(t *testing.T) {
			h, w := listHandler(t, 0), httptest.NewRecorder()
			c := &stalledClient{ResponseRecorder: w, read: time.Time{}, write: time.Time{}, err: nil}
			r := bodyRequest(t, c)
			r.Header.Set("Content-Encoding", encoding)

			// The answer of a refusal is small, so only the read uses the client.
			conn := struct {
				http.ResponseWriter
				readDeadliner
			}{w, c}

			serveBody(h, conn, r, valuesRoute(noValues(t)))

			if w.Code != http.StatusServiceUnavailable || w.Header().Get("Retry-After") == "" {
				t.Errorf("encoding %q: status %d: %s", encoding, w.Code, w.Body)
			}
		})
	}
}

type readDeadliner interface{ SetReadDeadline(at time.Time) error }

// TestUnreadAnswerEndsTheReservation proves that a client that does not read its
// answer holds the memory only for the time of one stall.
func TestUnreadAnswerEndsTheReservation(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		h := listHandler(t, 0)
		c := &stalledClient{ResponseRecorder: httptest.NewRecorder(), read: time.Time{}, write: time.Time{}, err: nil}
		start := time.Now()

		serveBody(h, c, bodyRequest(t, strings.NewReader(`{"values":["YQ=="]}`)),
			valuesRoute(func(w http.ResponseWriter, _ [][]byte) {
				h.writeJSON(t.Context(), w, http.StatusOK, strings.Repeat("a", 1<<20))
			}))

		if end := time.Since(start); end != bodygate.StallTime || h.gate.InFlight() != 0 {
			t.Errorf(
				"the route ended after %v with %d bytes, want %v and 0",
				end,
				h.gate.InFlight(),
				bodygate.StallTime,
			)
		}
	})
}
