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
// result gives the answer, or an empty text when the connection fails.
func stall(t *testing.T, f fixture, person string) <-chan string {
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

	// No large body runs before the test: its reservation can end a moment after its
	// answer, and the bodies of the tests need the whole budget.
	return f
}

// TestStalledBodiesOfOnePerson proves that four stalled bodies of one person make
// nobody else wait.
func TestStalledBodiesOfOnePerson(t *testing.T) {
	t.Parallel()

	f := newStallFixture(t)

	answers := make(chan string, 4)

	for range cap(answers) {
		answer := stall(t, f, "mallory")

		go func() { answers <- <-answer }()
	}

	// Two of the four bodies are above the part of one person. Their answer comes
	// at once, while the other two have the budget.
	wantStalled(t, <-answers, bodygate.ErrOwnerFull)
	wantStalled(t, <-answers, bodygate.ErrOwnerFull)

	if status := encrypt(t, f, "alice"); status != http.StatusOK {
		t.Errorf("a body of another person = %d, want 200 at once", status)
	}

	wantStalled(t, <-answers, bodygate.ErrSlow)
	wantStalled(t, <-answers, bodygate.ErrSlow)
}

// wantStalled checks the answer of a stalled body.
func wantStalled(t *testing.T, answer string, want error) {
	t.Helper()

	if !strings.HasPrefix(answer, "503 ") || !strings.Contains(answer, want.Error()) {
		t.Errorf("a stalled body = %q, want 503 with %q", answer, want)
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
	stalled := make([]<-chan string, 0, 4)

	for _, person := range []string{"mallory", "mallory", "trudy", "trudy"} {
		stalled = append(stalled, stall(t, f, person))
	}

	for _, answer := range stalled {
		wantStalled(t, <-answer, bodygate.ErrSlow)
	}

	if status := encrypt(t, f, "alice"); status != http.StatusOK {
		t.Errorf("another person after the stalled bodies = %d, want 200", status)
	}
}
