package dustpan_test

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/bodygate"
	"opendustpan.org/opendustpan/pkg/identity"
)

// people signs in each token as an administrator of the same name.
type people struct{}

func (people) AuthenticateToken(_ context.Context, credential string) (identity.Principal, error) {
	var p identity.Principal

	p.Subject, p.Admin = credential, true

	return p, nil
}

const encryptPath = "/api/stacks/acme/demo/dev/batch-encrypt"

// stall starts a batch of 32 MiB as person and sends only its first bytes. The
// result gives the status of the answer.
func stall(t *testing.T, f fixture, person string) <-chan int {
	t.Helper()

	conn, err := new(net.Dialer).DialContext(t.Context(), "tcp", f.server.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = conn.Close() == nil })

	_, err = fmt.Fprintf(conn, "POST %s HTTP/1.1\r\nHost: x\r\nAuthorization: token %s\r\n"+
		"Accept: application/vnd.pulumi+8\r\nContent-Type: application/json\r\n"+
		"Content-Length: %d\r\n\r\n{\"plaintexts\":[", encryptPath, person, 32<<20)
	if err != nil {
		t.Fatal(err)
	}

	status := make(chan int, 1)

	go func() {
		resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
		if err != nil {
			status <- 0

			return
		}

		_ = resp.Body.Close() == nil
		status <- resp.StatusCode
	}()

	return status
}

// encrypt sends one small batch as person.
func encrypt(t *testing.T, f fixture, person string) int {
	t.Helper()

	req, err := http.NewRequestWithContext(
		t.Context(), http.MethodPost, f.server.URL+encryptPath, strings.NewReader(`{"plaintexts":["YQ=="]}`),
	)
	if err != nil {
		t.Fatal(err)
	}

	req.Header.Set("Authorization", "token "+person)
	req.Header.Set("Accept", "application/vnd.pulumi+8")

	resp, err := f.server.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}

	_, err = io.Copy(io.Discard, resp.Body)
	if closeErr := resp.Body.Close(); err != nil || closeErr != nil {
		t.Fatalf("read the answer: %v, %v", err, closeErr)
	}

	return resp.StatusCode
}

func newStallFixture(t *testing.T) fixture {
	t.Helper()

	f := newBudgetFixture(t, people{}, 0)
	f.createNamespace(t, "acme", installationName)

	status, body := f.do(
		t,
		http.MethodPost,
		"/api/stacks/acme/demo",
		"alice",
		`{"stackName":"dev"}`,
	)
	if status != http.StatusOK {
		t.Fatalf("create the stack = %d: %s", status, body)
	}

	if status = encrypt(t, f, "alice"); status != http.StatusOK {
		t.Fatalf("encrypt with a free budget = %d, want 200", status)
	}

	return f
}

// TestStalledBodiesOfOnePerson proves that four stalled bodies of one person make
// nobody else wait.
func TestStalledBodiesOfOnePerson(t *testing.T) {
	t.Parallel()

	f := newStallFixture(t)

	refused := 0

	answers := make([]<-chan int, 0, 4)
	for range 4 {
		answers = append(answers, stall(t, f, "mallory"))
	}

	// Two of the four bodies are above the part of one person. Their answer comes
	// at once, and it shows that the other two have the budget.
	timer := time.NewTimer(bodygate.StallTime / 2)
	defer timer.Stop()

	merged := make(chan int, len(answers))
	for _, a := range answers {
		go func() { merged <- <-a }()
	}

	for refused < 2 {
		select {
		case status := <-merged:
			if status != http.StatusServiceUnavailable {
				t.Fatalf("a body above the part of one person = %d, want 503", status)
			}

			refused++
		case <-timer.C:
			t.Fatalf("%d bodies got an answer at once, want 2", refused)
		}
	}

	if status := encrypt(t, f, "mallory"); status != http.StatusServiceUnavailable {
		t.Errorf("another body of the same person = %d, want 503", status)
	}

	if status := encrypt(t, f, "alice"); status != http.StatusOK {
		t.Errorf("a body of another person = %d, want 200 at once", status)
	}

	for range 2 {
		if status := <-merged; status != http.StatusServiceUnavailable {
			t.Errorf("a stalled body = %d, want 503", status)
		}
	}
}

// TestStalledBodiesOfTwoPeople proves that a budget that is full of stalled bodies is
// free again when they end, and that they end before a CLI stops its tries, which
// takes about 7 seconds.
func TestStalledBodiesOfTwoPeople(t *testing.T) {
	t.Parallel()

	if bodygate.DeclaredTime+bodygate.StallTime > 5*time.Second {
		t.Error("a client that stops can hold the budget for longer than a CLI tries")
	}

	f := newStallFixture(t)
	stalled := make([]<-chan int, 0, 4)

	for _, person := range []string{"mallory", "mallory", "trudy", "trudy"} {
		stalled = append(stalled, stall(t, f, person))
	}

	for _, answer := range stalled {
		if status := <-answer; status != http.StatusServiceUnavailable {
			t.Errorf("a stalled body = %d, want 503", status)
		}
	}

	if status := encrypt(t, f, "alice"); status != http.StatusOK {
		t.Errorf("another person after the stalled bodies = %d, want 200", status)
	}
}
