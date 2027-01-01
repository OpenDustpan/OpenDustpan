package tofuhttp_test

import (
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/api/stategate"
	"opendustpan.org/opendustpan/internal/bodygate"
	"opendustpan.org/opendustpan/pkg/gate"
)

// pacedBody sends 64 KiB in each pause and never ends. A pause of 0 stops at once.
type pacedBody struct {
	pause time.Duration
	// at is the time of the test. Only the body moves it.
	at *time.Time
}

func (b pacedBody) Read(p []byte) (int, error) {
	if b.pause == 0 {
		return 0, os.ErrDeadlineExceeded
	}

	*b.at = b.at.Add(b.pause)

	return min(len(p), 64<<10), nil
}

// TestSlowStateForTheGates proves the two limits in time of a state that the
// server reads before the gates decide: a body that stops is worth another try, and
// a body that takes too long in all is a state that the server cannot read.
func TestSlowStateForTheGates(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name   string
		pause  time.Duration
		end    time.Duration
		status int
	}{
		{name: "a body that stops", pause: 0, end: 0, status: http.StatusServiceUnavailable},
		{
			name: "a body for too long", pause: 2 * time.Second, end: stategate.StateReadTimeout,
			status: http.StatusForbidden,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
			now := start
			bodies := bodygate.NewWithClock(0, func() time.Time { return now })
			g := newGuardedHandlerGate(t, newFakeGuard(gate.ResultAllow, nil), bodies)
			body := pacedBody{pause: tc.pause, at: &now}
			r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, unitPath, body)
			r.Header.Set("Authorization", bearer(adminToken)["Authorization"])

			rec := httptest.NewRecorder()
			g.h.ServeHTTP(rec, r)

			if end := now.Sub(start); rec.Code != tc.status || end != tc.end {
				t.Errorf("status %d after %v, want %d after %v: %s", rec.Code, end, tc.status, tc.end, rec.Body)
			}

			if g.units.reached() != 0 || bodies.InFlight() != 0 {
				t.Errorf("writes %d, %d bytes reserved, want 0 and 0", g.units.reached(), bodies.InFlight())
			}
		})
	}
}
