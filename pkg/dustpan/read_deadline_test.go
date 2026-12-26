package dustpan_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// deadlineRecorder is a connection that records the last deadline of the read. The
// server also removes a deadline, which is no deadline.
type deadlineRecorder struct {
	*httptest.ResponseRecorder

	deadline time.Time
	err      error
}

func (d *deadlineRecorder) SetReadDeadline(at time.Time) error {
	if !at.IsZero() {
		d.deadline = at
	}

	return d.err
}

// TestRefusedBodyHasADeadlineInTheServer sends a refused body through all the layers
// of the server. Each layer must pass the deadline of the read on to the connection,
// else a client that stops in the middle of the body holds the request open.
func TestRefusedBodyHasADeadlineInTheServer(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	f.createNamespace(t, "acme", installationName)

	code, answer := f.do(t, http.MethodPost, "/api/stacks/acme/web", adminToken, `{"stackName":"prod"}`)
	if code != http.StatusOK {
		t.Fatalf("create the stack: %d %s", code, answer)
	}

	conn := &deadlineRecorder{ResponseRecorder: httptest.NewRecorder(), deadline: time.Time{}, err: nil}

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/stacks/acme/web/prod/batch-encrypt",
		io.MultiReader(strings.NewReader(`{"plaintexts":[]}{}`), strings.NewReader("the rest")))
	req.Header.Set("Authorization", "token "+adminToken)
	f.srv.Handler().ServeHTTP(conn, req)

	if conn.Code != http.StatusBadRequest || conn.deadline.IsZero() {
		t.Errorf("status %d, deadline %s, want 400 and a deadline: %s", conn.Code, conn.deadline, conn.Body)
	}
}
