//go:build e2e

package e2e_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/e2e"
)

func TestRecorderKeepsHeaderNamesAndMarksACutAnswer(t *testing.T) {
	t.Parallel()

	rec := new(e2e.Recorder)
	handler := rec.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Set-Cookie", "session=secret-value")
		w.Header().Set("Location", "/somewhere-secret")
		w.Header().Set("Date", "today")

		if r.URL.Path == "/long" {
			writeBody(w, `{"a":"`+strings.Repeat("x", 5000)+`"}`)

			return
		}

		writeBody(w, `{"a":1}`)
	}))

	for _, path := range []string{"/short", "/long"} {
		handler.ServeHTTP(
			httptest.NewRecorder(),
			httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, http.NoBody),
		)
	}

	entries := rec.Entries()
	if len(entries) != 2 {
		t.Fatalf("entries = %d, want 2", len(entries))
	}

	want := []string{"Content-Type: application/json", "Location", "Set-Cookie"}
	if !slices.Equal(entries[0].ResponseHeaders, want) {
		t.Errorf("headers = %v, want %v (names only, no Date)", entries[0].ResponseHeaders, want)
	}

	for _, entry := range entries {
		for _, header := range entry.ResponseHeaders {
			if strings.Contains(header, "secret") {
				t.Errorf("header %q holds a value", header)
			}
		}
	}

	if entries[0].ResponseCut || !entries[1].ResponseCut {
		t.Errorf("cut = %t and %t, want false and true", entries[0].ResponseCut, entries[1].ResponseCut)
	}
}

// TestRecorderRecordsWhileTheBodyIsStillRead proves that the recorder can log
// a request while another goroutine still reads its body. The transport of
// the proxy does this when the server answers before it reads the whole body.
// The race detector fails this test when the recorder reads the captured
// bytes without the lock.
func TestRecorderRecordsWhileTheBodyIsStillRead(t *testing.T) {
	t.Parallel()

	const body = "a body that the server does not wait for"

	readErr := make(chan error, 1)
	rec := new(e2e.Recorder)
	handler := rec.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		go func() {
			_, err := io.Copy(io.Discard, r.Body)
			readErr <- err
		}()

		w.WriteHeader(http.StatusForbidden)
	}))

	handler.ServeHTTP(
		httptest.NewRecorder(),
		httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/early", strings.NewReader(body)),
	)

	if err := <-readErr; err != nil {
		t.Fatalf("read the body: %v", err)
	}

	entries := rec.Entries()
	if len(entries) != 1 {
		t.Fatalf("entries = %d, want 1", len(entries))
	}

	// The recorder keeps what was read when the answer ended: a start of the
	// body, with the count of the same bytes.
	got := entries[0]
	if !strings.HasPrefix(body, got.RequestBody) || got.RequestBytes != int64(len(got.RequestBody)) {
		t.Errorf("recorded %d bytes %q, want a start of %q and its length", got.RequestBytes, got.RequestBody, body)
	}
}

func writeBody(w http.ResponseWriter, body string) {
	if _, err := w.Write([]byte(body)); err != nil {
		panic(err)
	}
}
