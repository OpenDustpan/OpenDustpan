//go:build e2e

package e2e

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

const (
	// proxyAnswerSize is larger than the buffers of net/http, as the answer
	// of the settings resource is.
	proxyAnswerSize = 1 << 20
	// proxyTestLimit ends a request that a broken proxy blocks.
	proxyTestLimit = 10 * time.Second
	proxyFirstPart = "first part,"
	proxyLastPart  = "last part"
)

// TestRecordingProxyPassesAnAnswerBeforeTheEndOfTheBody proves that the proxy
// does not touch the request body when the answer starts. The backend answers
// after the first part of the body, and the client sends the last part only
// when it has the status of the answer. Each side must get all bytes. In half
// duplex, the server of the proxy waits for the last part before it sends the
// status, so the request ends at its time limit.
func TestRecordingProxyPassesAnAnswerBeforeTheEndOfTheBody(t *testing.T) {
	t.Parallel()

	received := make(chan string, 1)
	backend := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		received <- answerEarly(t, w, r)
	}))
	t.Cleanup(backend.Close)

	proxy := startRecordingProxy(t, new(Recorder), backend.URL, nil)

	ctx, cancel := context.WithTimeout(t.Context(), proxyTestLimit)
	defer cancel()

	body, send := io.Pipe()
	// The client waits for its read of the body, also after the time limit.
	context.AfterFunc(ctx, func() { send.CloseWithError(context.Cause(ctx)) })

	req, err := http.NewRequestWithContext(ctx, http.MethodPatch, proxy.URL, body)
	if err != nil {
		t.Fatalf("request: %v", err)
	}

	go func() { sendPart(send, proxyFirstPart) }()

	resp, err := proxy.Client().Do(req)
	if err != nil {
		t.Fatalf("PATCH through the proxy: %v", err)
	}

	sendPart(send, proxyLastPart)

	if err = send.Close(); err != nil {
		t.Errorf("end the request body: %v", err)
	}

	answer, err := io.ReadAll(resp.Body)
	if closeErr := resp.Body.Close(); err != nil || closeErr != nil {
		t.Fatalf("read the answer: %v, close: %v", err, closeErr)
	}

	if len(answer) != proxyAnswerSize {
		t.Errorf("answer = %d bytes, want %d", len(answer), proxyAnswerSize)
	}

	if got := <-received; got != proxyFirstPart+proxyLastPart {
		t.Errorf("the backend read the body %q, want %q", got, proxyFirstPart+proxyLastPart)
	}
}

// sendPart writes one part of a request body. A failed write also fails the
// request, which reports it.
func sendPart(w *io.PipeWriter, part string) {
	if _, err := io.WriteString(w, part); err != nil {
		w.CloseWithError(err)
	}
}

// answerEarly reads the first part of the body, sends a large answer and then
// reads the rest. It returns the body.
func answerEarly(t *testing.T, w http.ResponseWriter, r *http.Request) string {
	t.Helper()

	control := http.NewResponseController(w)
	if err := control.EnableFullDuplex(); err != nil {
		t.Errorf("full duplex of the backend: %v", err)
	}

	first := make([]byte, len(proxyFirstPart))
	if _, err := io.ReadFull(r.Body, first); err != nil {
		t.Errorf("read the first part: %v", err)
	}

	if _, err := io.WriteString(w, strings.Repeat("x", proxyAnswerSize)); err != nil {
		t.Errorf("write the answer: %v", err)
	}

	if err := control.Flush(); err != nil {
		t.Errorf("flush the answer: %v", err)
	}

	rest, err := io.ReadAll(r.Body)
	if err != nil {
		t.Errorf("read the last part: %v", err)
	}

	return string(first) + string(rest)
}
