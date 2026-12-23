package tofuhttp_test

import (
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"testing/synctest"
	"time"

	"opendustpan.org/opendustpan/internal/api/tofuhttp"
	"opendustpan.org/opendustpan/internal/bodygate"
	"opendustpan.org/opendustpan/pkg/gate"
)

// pacedBody sends 64 KiB in each pause and never ends. A pause of 0 stops at once.
type pacedBody struct{ pause time.Duration }

func (b pacedBody) Read(p []byte) (int, error) {
	if b.pause == 0 {
		return 0, os.ErrDeadlineExceeded
	}

	<-time.After(b.pause)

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
			name: "a body for too long", pause: 2 * time.Second, end: tofuhttp.StateReadTimeout,
			status: http.StatusForbidden,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			synctest.Test(t, func(t *testing.T) {
				bodies := bodygate.New(0)
				g := newGuardedHandlerGate(t, newFakeGuard(gate.ResultAllow, nil), bodies)
				r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, unitPath, pacedBody{pause: tc.pause})
				r.Header.Set("Authorization", bearer(adminToken)["Authorization"])

				start, rec := time.Now(), httptest.NewRecorder()
				g.h.ServeHTTP(rec, r)

				if end := time.Since(start); rec.Code != tc.status || end != tc.end {
					t.Errorf("status %d after %v, want %d after %v: %s", rec.Code, end, tc.status, tc.end, rec.Body)
				}

				if g.units.reached() != 0 || bodies.InFlight() != 0 {
					t.Errorf("writes %d, %d bytes reserved, want 0 and 0", g.units.reached(), bodies.InFlight())
				}
			})
		})
	}
}
