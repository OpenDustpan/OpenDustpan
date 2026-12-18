//go:build e2e

package e2e_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"opendustpan.org/opendustpan/e2e"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
)

// confirmRejectAgent is the User-Agent of the steps of the refused rejection.
const confirmRejectAgent = "opendustpan-e2e-confirm-reject"

// confirmApproveBody is a confirmation with a plan binding, so that the body
// check passes and only the requester check can refuse it.
const confirmApproveBody = `{"verdict":"approve","planBinding":{"plan":"pln-1","displaySha256":"d1",` +
	`"applySha256":"a1","stateVersion":"sv-1"}}`

// confirmRejectReason is the start of the reason of the audit entry of a
// verdict by a person who did not start the job.
const confirmRejectReason = "only the person who started the job"

// TestConfirmRejectNeedsTheRequester drives the confirmation route on the
// server of each store. A person who holds the start action of a plan job, and
// not job:cancel, rejects and then confirms a job that another principal
// started. The server answers 403 to each verdict, writes a denied audit
// entry and keeps the job.
func TestConfirmRejectNeedsTheRequester(t *testing.T) {
	t.Parallel()

	stores, err := e2e.Databases()
	if err != nil {
		t.Fatalf("stores: %v", err)
	}

	for _, store := range stores {
		t.Run(string(store), func(t *testing.T) {
			t.Parallel()

			confirmRejectScenario(t, e2e.NewEnvWithRealTimeSignIn(t.Context(), t, e2e.NoCLI(), store))
		})
	}
}

func confirmRejectScenario(t *testing.T, env *e2e.Env) {
	t.Helper()

	ctx := t.Context()

	createJobsWorkspace(t, env)
	env.APIStepA(ctx, t, e2e.APIStepSpec{
		UserAgent: confirmRejectAgent, Name: "create the runner pool", Method: http.MethodPost,
		Path: "/api/dustpan/v1/namespaces/" + e2e.Namespace + "/runner-pools",
		Body: `{"name":"` + jobsPool + `","purpose":"jobs"}`, Want: http.StatusCreated, Scheme: "token", Check: nil,
	})

	var started jobDoc

	env.APIStepA(ctx, t, e2e.APIStepSpec{
		UserAgent: confirmRejectAgent, Name: "start a plan job", Method: http.MethodPost, Path: jobsRoute,
		Body: startBody(jobsPool, "plan"), Want: http.StatusCreated, Scheme: "token",
		Check: func(body string) error {
			doc, err := checkStarted(body)
			started = doc

			return err
		},
	})

	token := confirmRejectPlanner(ctx, t, env)
	path := jobPath(e2e.Namespace, started.ID)

	env.APIStep(ctx, t, token, e2e.APIStepSpec{
		UserAgent: confirmRejectAgent, Name: "refuse the rejection of another person", Method: http.MethodPost,
		Path: path + "/confirmations", Body: `{"verdict":"reject"}`, Want: http.StatusForbidden, Scheme: "token",
		Check: codeCheck("access.denied"),
	})

	env.APIStep(ctx, t, token, e2e.APIStepSpec{
		UserAgent: confirmRejectAgent, Name: "refuse the confirmation of another person", Method: http.MethodPost,
		Path: path + "/confirmations", Body: confirmApproveBody, Want: http.StatusForbidden, Scheme: "token",
		Check: codeCheck("access.denied"),
	})

	env.APIStepA(ctx, t, e2e.APIStepSpec{
		UserAgent: confirmRejectAgent, Name: "the refused verdicts keep the job", Method: http.MethodGet,
		Path: path, Body: "", Want: http.StatusOK, Scheme: "token",
		Check: func(body string) error {
			var doc jobDoc
			if err := json.Unmarshal([]byte(body), &doc); err != nil {
				return fmt.Errorf("decode the job: %w", err)
			}

			if doc.State == "rejected" || doc.State != started.State {
				return fmt.Errorf("%w: job in state %s, want %s", errJobDoc, doc.State, started.State)
			}

			return nil
		},
	})

	checkConfirmRejectDenial(ctx, t, env)
}

// confirmRejectPlanner makes a person who holds the start action of a plan
// job and not job:cancel, and returns a personal token of that person.
func confirmRejectPlanner(ctx context.Context, t *testing.T, env *e2e.Env) string {
	t.Helper()

	var person e2ePrincipal
	principalCall(ctx, t, env, principalStep{
		method: http.MethodPost, path: "/api/server/principals",
		body: `{"subject":"` + e2e.SignInSubject("confirm-planner") + `","kind":"person"}`, want: http.StatusCreated,
	}, &person)

	var role e2eRole
	principalCall(ctx, t, env, principalStep{
		method: http.MethodPost, path: "/api/server/roles",
		body: `{"name":"confirm-planner","actions":["namespace:read","unit:read","job:read","unit:run-plan"]}`,
		want: http.StatusCreated,
	}, &role)
	principalCall(ctx, t, env, principalStep{
		method: http.MethodPost, path: "/api/server/namespaces/" + e2e.Namespace + "/grants",
		body: `{"subject":"principal:` + person.ID + `","role":"` + role.ID + `"}`, want: http.StatusCreated,
	}, nil)

	return env.PersonalToken(ctx, t, person.ID, "confirm-planner").Secret
}

// checkConfirmRejectDenial finds the one denied entry of the start action that
// the refused verdicts wrote. The two refusals have the same person, action,
// unit and reason in one window, so the server writes the entry of the first
// and counts the second in the limiter of denied entries.
func checkConfirmRejectDenial(ctx context.Context, t *testing.T, env *e2e.Env) {
	t.Helper()

	entries, err := fetchAuditEntries(ctx, env, e2e.Namespace)
	if err != nil {
		t.Fatalf("audit entries: %v", err)
	}

	found := 0

	for i := range entries {
		e := &entries[i]
		if e.Action == string(identity.ActionUnitRunPlan) && e.Outcome == string(audit.OutcomeDenied) &&
			len(e.Reason) >= len(confirmRejectReason) && e.Reason[:len(confirmRejectReason)] == confirmRejectReason {
			found++
		}
	}

	if found != 1 {
		t.Fatalf("denied unit:run-plan entries of the two verdicts = %d, want 1 among %d entries", found, len(entries))
	}
}
