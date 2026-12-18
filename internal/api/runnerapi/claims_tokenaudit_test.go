package runnerapi_test

import (
	"net/http"
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/jobtoken"
)

// refusedTokenEntries returns the entries of a refused job token.
func refusedTokenEntries(log *testAudit) []audit.Entry {
	log.mu.Lock()
	defer log.mu.Unlock()

	var out []audit.Entry

	for i := range log.entries {
		if log.entries[i].Action == "runner.claim.token-refused" {
			out = append(out, log.entries[i])
		}
	}

	return out
}

// unknownTokenAuth returns the bearer value of a well-formed job token that
// the server does not know.
func unknownTokenAuth(t *testing.T, _ *claimWorld) string {
	t.Helper()

	secret, err := jobtoken.NewSecret()
	if err != nil {
		t.Fatalf("new secret: %v", err)
	}

	return "Bearer " + secret.Reveal()
}

// takenOverAuth returns the bearer value of the token of job-1 after another
// claim replaced its claim.
func takenOverAuth(_ *testing.T, w *claimWorld) string {
	for d := range w.tokens.matches {
		m := w.tokens.matches[d]
		if m.Token.JobID == "job-1" {
			m.Claim.OperationClaimToken++
			w.tokens.matches[d] = m
		}
	}

	return w.bearer("job-1")
}

// checkRefusedTokenEntry fails the test unless entries holds one denied
// installation entry for reason, with the client address and a time.
func checkRefusedTokenEntry(t *testing.T, got []audit.Entry, reason string) {
	t.Helper()

	if len(got) != 1 {
		t.Fatalf("entries = %d, want 1 for a flood of one reason: %+v", len(got), got)
	}

	e := got[0]
	want := "job token refused on the claims routes: " + reason + " on GET /runner/v1/workspaces/{id}/claims"

	if e.Outcome != audit.OutcomeDenied || e.Namespace != audit.ServerScope ||
		e.Subject != "unverified-launcher" || e.SourceIP == "" || e.At.IsZero() || e.Reason != want {
		t.Fatalf("entry = %+v, want a denied installation entry with reason %q", e, want)
	}
}

// TestClaimRefusedJobTokenWritesAuditEntry sends hostile job tokens to the
// claims routes: a token that the server does not know, a value that is not
// a job token, and the token of a claim that another claim replaced. Each
// answer is 401 and writes one denied entry in the installation scope with a
// fixed reason, no token text, and the client address. The test fails when the
// record in authenticateJobToken is removed.
func TestClaimRefusedJobTokenWritesAuditEntry(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		reason string
		auth   func(t *testing.T, w *claimWorld) string
	}{
		{"unknown token", "job-token-ended", unknownTokenAuth},
		{
			"not a job token", "job-token-invalid",
			func(*testing.T, *claimWorld) string { return "Bearer not-a-job-token" },
		},
		{"taken over claim", "job-token-ended", takenOverAuth},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			log := newTestAudit()
			w := newClaimWorldAudited(t, allowAllAuthorizer{}, log)
			auth := tt.auth(t, w)

			for range 20 {
				status, raw := w.call(t, http.MethodGet, claimPath(w.wsID), auth, nil)
				if status != http.StatusUnauthorized {
					t.Fatalf("list = %d %s, want 401", status, raw)
				}
			}

			checkRefusedTokenEntry(t, refusedTokenEntries(log), tt.reason)
		})
	}
}
