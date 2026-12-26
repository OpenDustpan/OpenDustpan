package dustpan_test

import (
	"bufio"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/bodygate"
)

// stall declares a body of 32 MiB on a real connection and sends only its first byte.
// The result gives the answer, or an empty text when the connection fails.
func (r budgetRoute) stall(t *testing.T, f fixture) <-chan string {
	t.Helper()

	conn, err := new(net.Dialer).DialContext(t.Context(), "tcp", f.server.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = conn.Close() == nil })

	auth := ""
	if r.auth != "" {
		auth = "Authorization: " + r.auth + "\r\n"
	}

	_, err = fmt.Fprintf(conn, "%s %s HTTP/1.1\r\nHost: x\r\n%sAccept: application/vnd.pulumi+8\r\n"+
		"Content-Length: %d\r\n\r\n{", r.method, r.target, auth, 32<<20)
	if err != nil {
		t.Fatal(err)
	}

	answer := make(chan string, 1)

	go func() {
		resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
		if err != nil {
			answer <- ""

			return
		}

		text, err := io.ReadAll(resp.Body)
		if closeErr := resp.Body.Close(); err != nil || closeErr != nil {
			answer <- ""

			return
		}

		answer <- resp.Status + " " + string(text)
	}()

	return answer
}

// wantStalled checks the answer of a stalled body.
func wantStalled(t *testing.T, name, answer string) {
	t.Helper()

	if !strings.HasPrefix(answer, "503 ") || !strings.Contains(answer, bodygate.ErrSlow.Error()) {
		t.Errorf("%s: a stalled body = %q, want 503 with %q", name, answer, bodygate.ErrSlow)
	}
}

// TestStalledBodiesTakeNoBudget proves that people who declare the whole budget and
// then stop make nobody else wait, and that their requests end.
func TestStalledBodiesTakeNoBudget(t *testing.T) {
	t.Parallel()

	f, _ := budgetRoutes(t, 0)
	r := budgetRoute{routeCase{"", http.MethodPost, "/api/stacks/acme/proj/stk/batch-encrypt"}, ""}
	stalled := make(map[string]<-chan string)

	for _, person := range []string{"mallory", "trudy", "peggy", "victor", "walter"} {
		r.auth = "token " + person
		stalled[person] = r.stall(t, f)
	}

	r.auth = "token bob"
	if rec := r.serve(t, f, strings.NewReader(`{"plaintexts":["YQ=="]}`), ""); rec.Code != http.StatusOK {
		t.Errorf("another person = %d, want 200 at once: %s", rec.Code, rec.Body)
	}

	for person, answer := range stalled {
		wantStalled(t, person, <-answer)
	}
}

// TestStalledConnectionEndsOnEachRoute proves that no layer of the server hides the
// deadline of the read from a route: a client that stops gets its answer.
func TestStalledConnectionEndsOnEachRoute(t *testing.T) {
	t.Parallel()

	f, routes := budgetRoutes(t, 0)
	answers := make([]<-chan string, 0, len(routes))

	for _, r := range routes {
		answers = append(answers, r.stall(t, f))
	}

	for i, r := range routes {
		wantStalled(t, r.name, <-answers[i])
	}
}
