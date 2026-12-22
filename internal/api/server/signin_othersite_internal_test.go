package server

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"
	"time"
)

// TestOtherSiteLogIsBounded proves that the server names the public URL in its
// log when it refuses a sign-in of another site, writes one line for each
// window.
func TestOtherSiteLogIsBounded(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer

	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)

	h := new(Handler)
	h.logger = slog.New(slog.NewTextHandler(&buf, nil))
	h.now = func() time.Time { return now }
	h.signIn = new(signInState)
	h.signIn.origins = []string{"https://dustpan.example", "https://console.example"}
	h.signIn.otherSite = new(otherSiteLog)

	for range 50 {
		h.logOtherSite(t.Context(), "sign-in:local")
	}

	if n := strings.Count(buf.String(), "\n"); n != 1 {
		t.Fatalf("log has %d lines after 50 refusals, want 1: %s", n, buf.String())
	}

	if !strings.Contains(buf.String(), "publicURL=https://dustpan.example") ||
		!strings.Contains(buf.String(), "route=sign-in:local") {
		t.Fatalf("log = %s, want the public URL and the route", buf.String())
	}

	now = now.Add(otherSiteLogWindow)

	h.logOtherSite(t.Context(), "sign-in:local")

	if n := strings.Count(buf.String(), "\n"); n != 2 {
		t.Fatalf("log has %d lines after the window, want 2", n)
	}
}

// TestPublicOriginWithNoOrigin proves that a sign-in with no allowed origin
// has a text for the records, and does not panic.
func TestPublicOriginWithNoOrigin(t *testing.T) {
	t.Parallel()

	if got := new(signInState).publicOrigin(); got != noPublicURL {
		t.Fatalf("publicOrigin() = %q, want %q", got, noPublicURL)
	}
}
