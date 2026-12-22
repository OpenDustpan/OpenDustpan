//go:build e2e

package e2e

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

const (
	proxyFirstPart = "first part,"
	proxyLastPart  = "last part"
	// proxyEarlyCall is the time that a proxy without the buffer gets to call
	// the backend too early. A correct proxy passes for each value.
	proxyEarlyCall = 300 * time.Millisecond
)

// TestBufferedHandlerKeepsTheBodyAfterTheAnswer proves that the next handler
// can read the whole request body after it sent the start of the answer. The
// transport of the proxy reads the body at that time.
func TestBufferedHandlerKeepsTheBodyAfterTheAnswer(t *testing.T) {
	t.Parallel()

	const want = proxyFirstPart + proxyLastPart

	got := make(chan string, 1)
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := http.NewResponseController(w).Flush(); err != nil {
			t.Errorf("flush the answer: %v", err)
		}

		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read the body after the start of the answer: %v", err)
		}

		got <- string(body)
	})

	server := httptest.NewServer(bufferedHandler(next))
	t.Cleanup(server.Close)

	sendToProxy(t, server, strings.NewReader(want))

	if body := <-got; body != want {
		t.Errorf("body = %q, want %q", body, want)
	}
}

// TestBufferedHandlerLeavesABodyThatWaits proves that the buffer does not read
// the body of a client that waits for the decision of the backend.
func TestBufferedHandlerLeavesABodyThatWaits(t *testing.T) {
	t.Parallel()

	next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusRequestEntityTooLarge)
	})

	body := strings.NewReader(proxyFirstPart)
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", body)
	req.Header.Set("Expect", "100-Continue")

	rec := httptest.NewRecorder()
	bufferedHandler(next).ServeHTTP(rec, req)

	if rec.Code != http.StatusRequestEntityTooLarge || body.Len() != len(proxyFirstPart) {
		t.Errorf("status = %d, unread body = %d bytes, want 413 and %d", rec.Code, body.Len(), len(proxyFirstPart))
	}
}

// TestRecordingProxyReadsTheBodyBeforeItCallsTheBackend proves that the
// recording proxy uses the buffer: the backend gets no request before the
// client sent the last part of the body, and then gets the whole body.
func TestRecordingProxyReadsTheBodyBeforeItCallsTheBackend(t *testing.T) {
	t.Parallel()

	called := make(chan struct{})
	got := make(chan string, 1)
	backend := httptest.NewTLSServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		close(called)

		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read the body in the backend: %v", err)
		}

		got <- string(body)
	}))
	t.Cleanup(backend.Close)

	proxy := startRecordingProxy(t, new(Recorder), backend.URL, nil)
	body, send := io.Pipe()

	go func() {
		sendPart(send, proxyFirstPart)

		select {
		case <-called:
			t.Error("the proxy called the backend before the end of the request body")
		case <-time.After(proxyEarlyCall):
		}

		sendPart(send, proxyLastPart)
		send.CloseWithError(io.EOF)
	}()

	sendToProxy(t, proxy, body)

	if all := <-got; all != proxyFirstPart+proxyLastPart {
		t.Errorf("the backend read the body %q, want %q", all, proxyFirstPart+proxyLastPart)
	}
}

// sendToProxy sends body with PATCH and wants the status 200.
func sendToProxy(t *testing.T, server *httptest.Server, body io.Reader) {
	t.Helper()

	req, err := http.NewRequestWithContext(t.Context(), http.MethodPatch, server.URL, body)
	if err != nil {
		t.Fatalf("request: %v", err)
	}

	resp, err := server.Client().Do(req)
	if err != nil {
		t.Fatalf("PATCH: %v", err)
	}

	if err = resp.Body.Close(); err != nil {
		t.Errorf("close the answer: %v", err)
	}

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
}

// sendPart writes one part of a request body. A failed write also fails the
// request, which reports it.
func sendPart(w *io.PipeWriter, part string) {
	if _, err := io.WriteString(w, part); err != nil {
		w.CloseWithError(err)
	}
}
