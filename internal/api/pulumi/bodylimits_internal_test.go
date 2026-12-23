package pulumi

import (
	"net/http"
	"net/http/httptest"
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
// at most refusedBodyTime, and does not change the answer when it is slow.
func TestRefusedBodyEnds(t *testing.T) {
	t.Parallel()

	for pause, want := range map[time.Duration]time.Duration{
		10 * time.Millisecond: refusedBodyTime, time.Second: bodygate.StallTime,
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
