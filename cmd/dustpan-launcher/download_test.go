package main

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/launcher/session"
	"opendustpan.org/opendustpan/pkg/tlspolicy"
)

// downloadHandler answers the paths of TestDownload.
func downloadHandler(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/ok":
		w.Header().Set("Dustpan-Commit", "abc")

		if _, err := w.Write([]byte("0123456789")); err != nil {
			return
		}
	case "/slow":
		w.WriteHeader(http.StatusOK)

		if err := http.NewResponseController(w).Flush(); err != nil {
			return
		}

		// Longer than the limit of a call in this test.
		wait := time.NewTimer(300 * time.Millisecond)
		defer wait.Stop()

		<-wait.C

		if _, err := w.Write([]byte("late")); err != nil {
			return
		}
	case "/cut":
		w.Header().Set("Content-Length", "100")

		if _, err := w.Write([]byte("short")); err != nil {
			return
		}
	case "/redirect":
		http.Redirect(w, r, "https://elsewhere.example.com/", http.StatusFound)
	default:
		w.Header().Set("Retry-After", "5")
		http.Error(w, "refused", http.StatusConflict)
	}
}

// newDownloader returns a transport to a server with downloadHandler. Its limit of a call
// is 100 milliseconds.
func newDownloader(t *testing.T) *httpTransport {
	t.Helper()

	srv := httptest.NewTLSServer(http.HandlerFunc(downloadHandler))
	t.Cleanup(srv.Close)

	tr, err := newTransport(srv.URL, tlspolicy.Policy{})
	if err != nil {
		t.Fatalf("newTransport: %v", err)
	}

	tr.client.Transport = srv.Client().Transport
	tr.client.Timeout = 100 * time.Millisecond

	return tr
}

// getFrom is a request for path.
func getFrom(path string) *session.Request {
	return &session.Request{Method: http.MethodGet, Path: path, Body: nil, Header: nil}
}

// TestDownload proves that a body goes to the writer with no limit of time and with the
// limit of its size.
func TestDownload(t *testing.T) {
	t.Parallel()

	tr := newDownloader(t)

	for _, tc := range []struct {
		path   string
		limit  int64
		want   string
		commit string
	}{
		{"/ok", 10, "0123456789", "abc"},
		{"/ok", 4, "01234", "abc"},
		{"/slow", 10, "late", ""},
	} {
		var out bytes.Buffer

		got, err := tr.Download(t.Context(), getFrom(tc.path), &out, tc.limit)
		if err != nil {
			t.Errorf("Download(%q): %v", tc.path, err)

			continue
		}

		if got.Response.Status != http.StatusOK || out.String() != tc.want || got.Written != int64(len(tc.want)) ||
			got.Header("Dustpan-Commit") != tc.commit {
			t.Errorf("Download(%q) = %+v with %q, want %q", tc.path, got, out.String(), tc.want)
		}
	}
}

// TestDownloadRefusal proves that a refusal comes back with its body and its wait, and
// that a cut body, a redirect and a path of another host are errors.
func TestDownloadRefusal(t *testing.T) {
	t.Parallel()

	tr := newDownloader(t)

	var out bytes.Buffer

	got, err := tr.Download(t.Context(), getFrom("/refused"), &out, 10)
	if err != nil {
		t.Fatalf("Download: %v", err)
	}

	if got.Response.Status != http.StatusConflict || !strings.Contains(string(got.Response.Body), "refused") ||
		got.Response.RetryAfter != 5*time.Second || out.Len() != 0 {
		t.Errorf("Download = %+v with %q, want 409 with its body and its wait", got, out.String())
	}

	for _, path := range []string{"/cut", "/redirect", "//elsewhere.example.com/x"} {
		if got, err := tr.Download(t.Context(), getFrom(path), &out, 1000); err == nil {
			t.Errorf("Download(%q) = %+v, want an error", path, got)
		}
	}
}
