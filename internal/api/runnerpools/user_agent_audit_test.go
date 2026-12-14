package runnerpools_test

import (
	"bytes"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
)

// TestHostileUserAgentIsEscapedInTheAuditEntry proves that a request with a
// User-Agent header that holds a hidden rune or invalid UTF-8 gets the normal
// answer, and that the audit entry of the change keeps the escaped text of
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

			e := newEnv(t)

			createPoolWithAgent(t, e, agent)

			listing, err := e.store.audit.List(t.Context(), "acme", audit.Page{Size: audit.MaxPageSize, Before: 0})
			if err != nil {
				t.Fatalf("list audit: %v", err)
			}

			if len(listing.Entries) != 1 {
				t.Fatalf("entries = %d, want 1", len(listing.Entries))
			}

			got, want := listing.Entries[0].UserAgent, "escaped-user-agent:"+strconv.QuoteToASCII(agent)
			if got != want || got == agent || !strings.HasPrefix(got, "escaped-user-agent:") {
				t.Fatalf("user agent of the entry = %q, want the escaped %q", got, want)
			}
		})
	}
}

// createPoolWithAgent creates a pool over HTTP with the User-Agent header
// agent and fails the test when the answer is not 201.
func createPoolWithAgent(t *testing.T, e *env, agent string) {
	t.Helper()

	req, err := http.NewRequestWithContext(
		t.Context(), http.MethodPost, e.server.URL+"/api/dustpan/v1/namespaces/acme/runner-pools",
		bytes.NewReader([]byte(`{"name":"prod","purpose":"jobs"}`)),
	)
	if err != nil {
		t.Fatalf("request: %v", err)
	}

	req.Header.Set("Authorization", "token "+adminToken)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", agent)

	if status, body := e.send(req); status != http.StatusCreated {
		t.Fatalf("create pool = %d %s, want 201", status, body)
	}
}
