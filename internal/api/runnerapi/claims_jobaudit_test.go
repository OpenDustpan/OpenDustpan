package runnerapi_test

import (
	"net/http"
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
)

// TestRefusedJobClaimIsAudited sends claims calls with a job token for another job,
// another workspace and a renewal. Each refused call writes one denied entry that
// names the job of the token and the workspace.
func TestRefusedJobClaimIsAudited(t *testing.T) {
	t.Parallel()

	register := identity.ActionUnitClaimRegister

	for _, tc := range []struct {
		name   string
		action identity.Action
		status int
		send   func(t *testing.T, w *claimWorld) (int, []byte)
	}{
		{"register for another job", register, http.StatusForbidden, func(t *testing.T, w *claimWorld) (int, []byte) {
			t.Helper()

			return w.call(t, http.MethodPost, claimPath(w.wsID), w.bearer("job-1"), registerBody(w, "job-2", "a.b"))
		}},
		{"register for no job", register, http.StatusForbidden, func(t *testing.T, w *claimWorld) (int, []byte) {
			t.Helper()

			return w.call(t, http.MethodPost, claimPath(w.wsID), w.bearer("job-1"), registerBody(w, "", "a.b"))
		}},
		{"register in another workspace", register, http.StatusNotFound, func(t *testing.T, w *claimWorld) (int, []byte) {
			t.Helper()

			return w.call(t, http.MethodPost, claimPath(w.wsID), w.otherWorkspaceToken(t), registerBody(w, "job-1", "a.b"))
		}},
		{
			"list another workspace", identity.ActionUnitRead, http.StatusNotFound,
			func(t *testing.T, w *claimWorld) (int, []byte) {
				t.Helper()

				return w.call(t, http.MethodGet, claimPath(w.wsID), w.otherWorkspaceToken(t), nil)
			},
		},
		{"renew", register, http.StatusNotFound, func(t *testing.T, w *claimWorld) (int, []byte) {
			t.Helper()

			return w.call(t, http.MethodPost, renewPath(w.wsID, w.wrapperClaim(t, "a.b").ID), w.bearer("job-1"), nil)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			log := newTestAudit()
			w := newClaimWorldAudited(t, allowAllAuthorizer{}, log)

			if status, raw := tc.send(t, w); status != tc.status {
				t.Fatalf("answer = %d %s, want %d", status, raw, tc.status)
			}

			denied := deniedClaimEntries(log)
			if len(denied) != 1 || denied[0].Action != string(tc.action) || denied[0].JobID != "job-1" ||
				denied[0].Object != w.unit.String() {
				t.Fatalf("denied entries = %+v, want one %s entry of job-1 on %s", denied, tc.action, w.unit)
			}
		})
	}
}

// deniedClaimEntries returns the entries of log with the outcome denied.
func deniedClaimEntries(log *testAudit) []audit.Entry {
	log.mu.Lock()
	defer log.mu.Unlock()

	var out []audit.Entry

	for i := range log.entries {
		if log.entries[i].Outcome == audit.OutcomeDenied {
			out = append(out, log.entries[i])
		}
	}

	return out
}
