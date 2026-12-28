package runnerapi_test

import (
	"net/http"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/api/runnerapi"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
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
// a job token, the token of a claim that another claim replaced, and a live token
// in the form of an access token. Each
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
		{
			"live token as an access token", "job-token-wrong-form",
			func(_ *testing.T, w *claimWorld) string { return "token " + w.secret["job-1"] },
		},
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

// callFrom sends a list call with the bearer value auth from the client
// address addr and returns the status.
func callFrom(t *testing.T, w *claimWorld, auth, addr string) int {
	t.Helper()

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, w.env.server.URL+claimPath(w.wsID), http.NoBody)
	if err != nil {
		t.Fatalf("request: %v", err)
	}

	req.Header.Set("Dustpan-Release", "0.4.0")
	req.Header.Set("Authorization", auth)
	req.Header.Set(testClientHeader, addr)

	status, _ := w.env.send(req)

	return status
}

// TestClaimRefusedJobTokenKeyedByReasonAndClient proves that the limit of the
// refused-token entries cannot hide a refusal. A flood of one reason from one
// client does not hide another reason from that client, and it does not hide
// the same reason from a client in another network. The test fails when the
// key drops the reason or the client.
func TestClaimRefusedJobTokenKeyedByReasonAndClient(t *testing.T) {
	t.Parallel()

	log := newTestAudit()
	w := newClaimWorldAudited(t, allowAllAuthorizer{}, log)
	invalid := "Bearer not-a-job-token"
	ended := unknownTokenAuth(t, w)

	steps := []struct{ auth, addr string }{
		{invalid, "198.51.100.7:4000"},
		{invalid, "198.51.100.7:4000"},
		{ended, "198.51.100.7:4000"},
		{invalid, "203.0.113.9:4000"},
	}
	for i, s := range steps {
		if status := callFrom(t, w, s.auth, s.addr); status != http.StatusUnauthorized {
			t.Fatalf("step %d: status = %d, want 401", i, status)
		}
	}

	got := refusedTokenEntries(log)
	want := []struct{ ip, reason string }{
		{"198.51.100.7", "job-token-invalid"},
		{"198.51.100.7", "job-token-ended"},
		{"203.0.113.9", "job-token-invalid"},
	}

	if len(got) != len(want) {
		t.Fatalf("entries = %d, want %d: %+v", len(got), len(want), got)
	}

	for i, wt := range want {
		if got[i].SourceIP != wt.ip || !strings.Contains(got[i].Reason, wt.reason) {
			t.Fatalf("entry %d = %+v, want client %s and reason %s", i, got[i], wt.ip, wt.reason)
		}
	}
}

// TestClaimBearerWithoutJobTokensWritesAuditEntry proves that a server that
// issues no job tokens still writes the entry of a bearer value that it
// refuses on the claims routes. The test fails when that path skips the record.
func TestClaimBearerWithoutJobTokensWritesAuditEntry(t *testing.T) {
	t.Parallel()

	log := newTestAudit()
	w := newClaimWorldWith(t, allowAllAuthorizer{}, func(b runnerapi.JobBlocker) runnerapi.JobBlocker { return b },
		func(cfg *runnerapi.Config) {
			cfg.Audit = log
			cfg.JobTokens = nil
		})

	for range 5 {
		status, raw := w.call(t, http.MethodGet, claimPath(w.wsID), "Bearer not-a-job-token", nil)
		if status != http.StatusUnauthorized {
			t.Fatalf("list = %d %s, want 401", status, raw)
		}
	}

	checkRefusedTokenEntry(t, refusedTokenEntries(log), "job-token-invalid")
}

// TestClaimRefusalOfALiveTokenWritesAuditEntry proves that each refusal of a claim call
// that a live job token makes writes one denied entry, with an authorizer that allows
// every action. The entry has the cause.
func TestClaimRefusalOfALiveTokenWritesAuditEntry(t *testing.T) {
	t.Parallel()

	const (
		otherUnit = "the job token is for another workspace"
		otherJob  = "the caller is not the job of the claim"
	)

	for _, tc := range []struct {
		name   string
		action identity.Action
		reason string
		send   func(t *testing.T, w *claimWorld) (int, []byte)
	}{
		{"a renewal", identity.ActionUnitClaimRegister, "a job token renews no claim", func(t *testing.T, w *claimWorld) (int, []byte) {
			t.Helper()

			return w.call(t, http.MethodPost, renewPath(w.wsID, "clm-x"), w.bearer("job-1"), nil)
		}},
		{"a list of another workspace", identity.ActionUnitRead, otherUnit, func(t *testing.T, w *claimWorld) (int, []byte) {
			t.Helper()

			return w.call(t, http.MethodGet, claimPath(w.wsID), w.otherWorkspaceToken(t), nil)
		}},
		{"a claim on another workspace", identity.ActionUnitClaimRegister, otherUnit, func(t *testing.T, w *claimWorld) (int, []byte) {
			t.Helper()

			return w.call(t, http.MethodPost, claimPath(w.wsID), w.otherWorkspaceToken(t),
				registerBody(w, "job-1", "aws_instance.a"))
		}},
		{"a claim for another job", identity.ActionUnitClaimRegister, otherJob, func(t *testing.T, w *claimWorld) (int, []byte) {
			t.Helper()

			return w.call(t, http.MethodPost, claimPath(w.wsID), w.bearer("job-1"),
				registerBody(w, "job-2", "aws_instance.a"))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			log := newTestAudit()
			w := newClaimWorldAudited(t, allowAllAuthorizer{}, log)

			if status, raw := tc.send(t, w); status < http.StatusBadRequest {
				t.Fatalf("answer = %d %s, want a refusal", status, raw)
			}

			denied := deniedEntries(t, log, string(tc.action))
			if len(denied) != 1 || !strings.HasPrefix(denied[0].Reason, tc.reason) {
				t.Errorf("denied entries = %+v, want one with %q", denied, tc.reason)
			}
		})
	}
}

// TestARefusalDoesNotHideAnotherOne sends four different refusals of one job token, two
// times each. Each cause writes one entry: a refusal never hides one with another cause.
func TestARefusalDoesNotHideAnotherOne(t *testing.T) {
	t.Parallel()

	log := newTestAudit()
	w := newClaimWorldWith(t, allowAllAuthorizer{}, func(b runnerapi.JobBlocker) runnerapi.JobBlocker { return b },
		func(cfg *runnerapi.Config) { cfg.Audit, cfg.Jobs = log, planOnlyJobs{JobReader: cfg.Jobs} })

	other := w.otherWorkspaceToken(t)

	for range 2 {
		for _, send := range []func() (int, []byte){
			func() (int, []byte) {
				return w.call(t, http.MethodPost, renewPath(w.wsID, "clm-x"), w.bearer("job-1"), nil)
			},
			func() (int, []byte) {
				return w.call(t, http.MethodPost, claimPath(w.wsID), other, registerBody(w, "job-1", "aws_instance.a"))
			},
			func() (int, []byte) {
				return w.call(t, http.MethodPost, claimPath(w.wsID), w.bearer("job-1"),
					registerBody(w, "job-2", "aws_instance.a"))
			},
			func() (int, []byte) {
				return w.call(t, http.MethodPost, claimPath(w.wsID), w.bearer("job-1"),
					registerBody(w, "job-1", "aws_instance.a"))
			},
		} {
			if status, raw := send(); status < http.StatusBadRequest {
				t.Fatalf("answer = %d %s, want a refusal", status, raw)
			}
		}
	}

	denied := deniedEntries(t, log, string(identity.ActionUnitClaimRegister))

	for _, reason := range []string{
		"a job token renews no claim", "the job token is for another workspace",
		"the caller is not the job of the claim", "the job has no apply phase",
	} {
		n := 0

		for i := range denied {
			if strings.HasPrefix(denied[i].Reason, reason) {
				n++
			}
		}

		if n != 1 {
			t.Errorf("entries with %q = %d, want 1: %+v", reason, n, denied)
		}
	}
}
