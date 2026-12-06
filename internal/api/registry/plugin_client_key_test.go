package registry_test

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// TestPluginUnauthenticatedRefusalOfOneClientDoesNotHideAnother sends a flood
// of downloads with no token from one client, and then one from a second
// client in the same window. Every anonymous caller has the same subject, so
// the key of the limiter holds the client address: the flood writes one entry,
// and the second client gets its own entry with its own source address. It
// fails when the entry is keyed by the subject alone.
func TestPluginUnauthenticatedRefusalOfOneClientDoesNotHideAnother(t *testing.T) {
	t.Parallel()

	p := newPublishedPlugin(t)

	send := func(addr string) {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, p.target, http.NoBody)
		req.RemoteAddr = addr

		p.f.served.ServeHTTP(httptest.NewRecorder(), req)
	}

	for range 5 {
		send("198.51.100.1:4000")
	}

	if got := unauthenticatedEntries(t, p.f); len(got) != 1 {
		t.Fatalf("entries after a flood of one client = %d, want 1", len(got))
	}

	send("203.0.113.9:4000")

	got := unauthenticatedEntries(t, p.f)
	if len(got) != 2 {
		t.Fatalf("entries = %+v, want 2", got)
	}

	found := false

	for i := range got {
		found = found || got[i].SourceIP == "203.0.113.9"
	}

	if !found {
		t.Fatalf("no entry names the source address of the second client: %+v", got)
	}
}
