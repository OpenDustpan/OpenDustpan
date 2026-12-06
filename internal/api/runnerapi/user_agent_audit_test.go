package runnerapi_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
)

// TestClaimRegisterStoresTheEscapedUserAgent sends a hostile user agent with
// a claim register. The request gets its normal status, and each stored entry
// holds the escaped form once.
func TestClaimRegisterStoresTheEscapedUserAgent(t *testing.T) {
	t.Parallel()

	agents := map[string]string{
		"right-to-left override": "curl/8.0" + string(rune(0x202e)) + "0.8/lruc",
		"invalid UTF-8":          "curl/8.0\xff",
		"value with the prefix":  `escaped-user-agent:"curl/8.0"`,
	}

	for name, agent := range agents {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			w := newClaimWorld(t, allowAllAuthorizer{})

			registerWithAgent(t, w, agent)

			entries := w.store.Entries()
			if len(entries) == 0 {
				t.Fatal("the store holds no entry, want the register entry")
			}

			want := audit.UserAgentFromHeader(agent)

			for _, e := range entries {
				if e.UserAgent != want || e.UserAgent == agent {
					t.Errorf("entry %q has user agent %q, want %q", e.Action, e.UserAgent, want)
				}
			}
		})
	}
}

// registerWithAgent registers a claim of job-1 with the given user agent and
// expects an accepted answer.
func registerWithAgent(t *testing.T, w *claimWorld, agent string) {
	t.Helper()

	raw, err := json.Marshal(registerBody(w, "job-1", "aws_instance.a"))
	if err != nil {
		t.Fatalf("encode body: %v", err)
	}

	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost,
		w.env.server.URL+claimPath(w.wsID), bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("request: %v", err)
	}

	req.Header.Set("Dustpan-Release", "0.4.0")
	req.Header.Set("Authorization", w.bearer("job-1"))
	req.Header.Set("User-Agent", agent)

	if status, body := w.env.send(req); status != http.StatusOK && status != http.StatusCreated {
		t.Fatalf("register = %d %s, want 200 or 201", status, body)
	}
}
