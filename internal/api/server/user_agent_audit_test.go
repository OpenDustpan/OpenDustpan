package server_test

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
)

// TestHostileUserAgentIsEscapedInTheAuditEntry proves that a request with a
// User-Agent header that holds a hidden rune or invalid UTF-8 gets the normal
// answer, and that the audit entry of the request keeps the escaped text of
// the header, not the raw bytes.
func TestHostileUserAgentIsEscapedInTheAuditEntry(t *testing.T) {
	t.Parallel()

	agents := map[string]string{
		"right-to-left override": "curl/8.0" + string(rune(0x202e)) + "0.8/lruc",
		"invalid UTF-8":          "curl/8.0\xff",
	}

	for name, agent := range agents {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			svc, st := newLimitedPrincipalStore(t)
			h := newAuditedPrincipalHandler(t, svc, st)

			body := strings.NewReader(`{"subject":"dusty","kind":"person"}`)
			req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/server/principals", body)
			req.Header.Set("Authorization", "Bearer test-token")
			req.Header.Set("User-Agent", agent)

			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)

			if rec.Code != http.StatusBadRequest {
				t.Fatalf("answer = %d %s, want 400", rec.Code, rec.Body.String())
			}

			got := principalFailureAgents(t, st)
			if len(got) != 1 {
				t.Fatalf("failure entries on principals = %d, want 1", len(got))
			}

			if want := "escaped-user-agent:" + strconv.QuoteToASCII(agent); got[0] != want || got[0] == agent {
				t.Errorf("user agent of the entry = %q, want the escaped %q", got[0], want)
			}
		})
	}
}

// principalFailureAgents returns the user agent of each failure entry on
// principals in the server scope of st.
func principalFailureAgents(t *testing.T, st audit.Store) []string {
	t.Helper()

	listing, err := st.List(t.Context(), audit.ServerScope, audit.Page{Size: audit.DefaultPageSize, Before: 0})
	if err != nil {
		t.Fatalf("list server entries: %v", err)
	}

	var agents []string

	for i := range listing.Entries {
		if e := &listing.Entries[i]; e.Object == "principals" && e.Outcome == audit.OutcomeFailure {
			agents = append(agents, e.UserAgent)
		}
	}

	return agents
}
