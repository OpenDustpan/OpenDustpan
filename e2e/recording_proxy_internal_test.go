//go:build e2e

package e2e

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

const (
	proxyFirstPart = "first part,"
	proxyLastPart  = "last part"
	// proxyLargeBody is larger than the socket buffers between the client and
	// the backend together.
	proxyLargeBody = 64 << 20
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
// recording proxy uses the buffer: the client sent the end of the body before
// the backend gets the request. A proxy without the buffer must call the
// backend first, because the body does not fit in the socket buffers.
func TestRecordingProxyReadsTheBodyBeforeItCallsTheBackend(t *testing.T) {
	t.Parallel()

	var sent atomic.Bool

	// The last reader runs only when the client sent all bytes before it.
	body := io.MultiReader(io.LimitReader(zeroReader{}, proxyLargeBody), endReader{ended: &sent})
	got := make(chan int64, 1)
	backend := httptest.NewTLSServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		if !sent.Load() {
			t.Error("the proxy called the backend before the end of the request body")
		}

		n, err := io.Copy(io.Discard, r.Body)
		if err != nil {
			t.Errorf("read the body in the backend: %v", err)
		}

		got <- n
	}))
	t.Cleanup(backend.Close)

	sendToProxy(t, startRecordingProxy(t, new(Recorder), backend.URL, nil), body)

	if n := <-got; n != proxyLargeBody {
		t.Errorf("the backend read %d bytes, want %d", n, proxyLargeBody)
	}
}

// endReader holds no bytes and records that a client reached it.
type endReader struct {
	ended *atomic.Bool
}

// Read implements io.Reader.
func (e endReader) Read([]byte) (int, error) {
	e.ended.Store(true)

	return 0, io.EOF
}

// zeroReader gives zero bytes without end.
type zeroReader struct{}

// Read implements io.Reader.
func (zeroReader) Read(p []byte) (int, error) {
	clear(p)

	return len(p), nil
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
