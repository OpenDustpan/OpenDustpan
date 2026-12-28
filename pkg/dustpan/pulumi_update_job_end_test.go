package dustpan_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
)

// endPool is the runner pool of the job that the SQL store holds.
const endPool = "rpl-default"

// storeJobClaim stores job-1 on unit in the SQL store, dispatched, and claims
// the operation of its phase for an hour. The start of an update reads this
// claim, while the job token service reads the records of the fixture.
func (e gateEnv) storeJobClaim(t *testing.T, unit identity.Object) {
	t.Helper()

	e.storeJob(t, "job-1", unit)
	e.claimJob(t)
}

// storeJob stores the job id on unit in the SQL store, dispatched. No runner
// has a claim on its phase.
func (e gateEnv) storeJob(t *testing.T, id job.ID, unit identity.Object) {
	t.Helper()

	var (
		j     job.Job
		plan  job.Phase
		apply job.Phase
		step  job.Step
	)

	plan.Kind, apply.Kind = job.PhasePlan, job.PhaseApply
	step.Name, step.Role, step.Phase, step.Args = "up", job.RoleTool, job.PhaseApply, []string{"pulumi", "up"}

	j.ID, j.State, j.Source, j.StartedBy = id, job.StateQueued, job.SourceAPI, "alice"
	j.Phases = []job.Phase{plan, apply}
	j.Spec.Unit, j.Spec.Operation, j.Spec.Executor = unit, job.OperationApply, job.ExecutorRunner
	j.Spec.Steps, j.Spec.Pool, j.Spec.Profile = []job.Step{step}, endPool, "prf-default"

	n, err := e.f.store.GetNamespace(t.Context(), "acme")
	if err != nil {
		t.Fatalf("namespace acme: %v", err)
	}

	start := &durable.StartRequest{
		Key: job.PhaseKey(j.ID, 0), Kind: job.RunnerKind(endPool), Version: 1, Input: nil,
	}
	if _, _, err := e.f.store.Jobs().Create(t.Context(), j, start, n.Fence(), nil); err != nil {
		t.Fatalf("store %s: %v", id, err)
	}
}

// claimJob claims the operation of job-1 in the SQL store.
func (e gateEnv) claimJob(t *testing.T) {
	t.Helper()

	*e.claim = e.claimNext(t)
}

// claimNext claims the operation of the oldest dispatched phase in the SQL store
// for an hour.
func (e gateEnv) claimNext(t *testing.T) durable.Claim {
	t.Helper()

	op, err := e.f.store.DurableOperationsPort().Claim(t.Context(), durable.ClaimRequest{
		Owner: "runner-a", Kinds: []durable.Kind{job.RunnerKind(endPool)}, MaxVersions: nil, Lease: time.Hour,
		TakeCanceled: false,
	})
	if err != nil {
		t.Fatalf("claim a phase: %v", err)
	}

	return op.Claim
}

// releaseJob ends the claim of job-1 in the SQL store.
func (e gateEnv) releaseJob(t *testing.T) {
	t.Helper()

	if err := e.f.store.DurableOperationsPort().Release(t.Context(), *e.claim); err != nil {
		t.Fatalf("release the phase of job-1: %v", err)
	}
}

// cancelStoredJob cancels job-1 in the SQL store.
func (e gateEnv) cancelStoredJob(t *testing.T) {
	t.Helper()

	stored, err := e.f.store.Jobs().Get(t.Context(), "job-1")
	if err != nil {
		t.Fatalf("read job-1: %v", err)
	}

	n, err := e.f.store.GetNamespace(t.Context(), "acme")
	if err != nil {
		t.Fatalf("namespace acme: %v", err)
	}

	var c job.Change
	c.Job, c.Version, c.Event = stored.ID, stored.Version, job.EventCancel

	if _, err := e.f.store.Jobs().Apply(t.Context(), c, n.Fence(), nil); err != nil {
		t.Fatalf("cancel job-1: %v", err)
	}
}

// startByJob creates and starts an update of acme/web/prod with the job token.
func (e gateEnv) startByJob(t *testing.T, create string) gateUpdate {
	t.Helper()

	var created struct {
		UpdateID string `json:"updateID"`
	}

	status, body := e.send(t, e.token, pulumiReq(http.MethodPost, "/update", create))
	if err := json.Unmarshal([]byte(body), &created); err != nil || status != http.StatusOK {
		t.Fatalf("create with the job token = %d %s, %v", status, body, err)
	}

	var started gateUpdateStarted

	status, body = e.send(t, e.token, pulumiReq(http.MethodPost, "/update/"+created.UpdateID, `{}`))
	if err := json.Unmarshal([]byte(body), &started); err != nil || status != http.StatusOK || started.Token == "" {
		t.Fatalf("start with the job token = %d %s, %v", status, body, err)
	}

	return gateUpdate{id: created.UpdateID, lease: schemeLease + " " + started.Token}
}

// TestUpdateLeaseEndsWithTheJob starts an update with a job token and ends the
// claim of the job. The lease of the update then changes nothing: each route
// that takes the lease answers 401, the state stays, and a person can still
// cancel the update.
func TestUpdateLeaseEndsWithTheJob(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		end    func(t *testing.T, e gateEnv)
		name   string
		create string
		apply  bool
	}{
		{name: "the job is canceled", create: `{}`, apply: true, end: func(t *testing.T, e gateEnv) {
			t.Helper()
			e.cancelStoredJob(t)
			e.releaseJob(t)
		}},
		{name: "another claim takes the phase", create: `{}`, apply: true, end: func(t *testing.T, e gateEnv) {
			t.Helper()
			e.releaseJob(t)
			e.claimJob(t)
		}},
		{
			name: "the plan phase ends during a dry run", create: `{"options":{"dryRun":true}}`, apply: false,
			end: func(t *testing.T, e gateEnv) {
				t.Helper()
				e.releaseJob(t)
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			e := setupJobTokenStateGate(t)
			e.bindJobToStack(t)

			if tc.apply {
				e.setApplyPhase(t, "job-1")
			}

			u := e.startByJob(t, tc.create)
			renew := pulumiReq(http.MethodPost, "/update/"+u.id+"/renew_lease", `{"token":"","duration":300}`)

			if status, body := e.sendLease(t, u, renew); status != http.StatusOK {
				t.Fatalf("renewal while the job runs = %d %s, want 200", status, body)
			}

			before := stackState(t, e.f)

			tc.end(t, e)

			e.checkLeaseEnded(t, u)
			e.checkLeaseRefusals(t, u)

			if after := stackState(t, e.f); after != before {
				t.Errorf("state after the refused writes:\n%s\nwant\n%s", after, before)
			}

			status, body := e.send(t, adminToken, pulumiReq(http.MethodPost, "/update/"+u.id+"/cancel", ""))
			if status/100 != 2 {
				t.Errorf("cancel by a person after the job = %d %s, want success", status, body)
			}
		})
	}
}

// checkLeaseEnded sends each request that takes a lease with the lease of u, and
// wants 401.
func (e gateEnv) checkLeaseEnded(t *testing.T, u gateUpdate) {
	t.Helper()

	for _, r := range []struct{ method, suffix, body string }{
		{http.MethodPost, "/renew_lease", `{"token":"","duration":300}`},
		{http.MethodPatch, "/checkpoint", `{"version":3,"deployment":` + hostileDeployment + `}`},
		{http.MethodPost, "/events/batch", `{"events":[]}`},
		{http.MethodPost, "/complete", `{"status":"succeeded"}`},
	} {
		status, body := e.sendLease(t, u, pulumiReq(r.method, "/update/"+u.id+r.suffix, r.body))
		if status != http.StatusUnauthorized {
			t.Errorf("%s after the job = %d %s, want 401", r.suffix, status, body)
		}
	}
}

// leaseRefusalEntry is what the tests read of one audit entry.
type leaseRefusalEntry struct {
	Subject string `json:"subject"`
	Version string `json:"version"`
	Outcome string `json:"outcome"`
	Reason  string `json:"reason"`
	JobID   string `json:"jobID"`
}

// refuses reports whether e is the denied entry of a refused request of the
// update id, which job-1 started.
func (e leaseRefusalEntry) refuses(request, id string) bool {
	return strings.HasPrefix(e.Reason, "the job phase that started the update ended: refused "+request+" on ") &&
		e.Outcome == "denied" && e.JobID == "job-1" && e.Version == id && e.Subject != ""
}

// checkLeaseRefusals wants one denied audit entry for each kind of request that
// checkLeaseEnded sent. Each entry names the job and the update, so that a
// person sees which writes of the job the state does not hold.
func (e gateEnv) checkLeaseRefusals(t *testing.T, u gateUpdate) {
	t.Helper()

	status, body := e.f.do(t, http.MethodGet, "/api/audit/entries?organization=acme&pageSize=100", adminToken, "")

	var list struct {
		Entries []leaseRefusalEntry `json:"entries"`
	}
	if err := json.Unmarshal([]byte(body), &list); err != nil || status != http.StatusOK {
		t.Fatalf("list the audit log = %d, %v", status, err)
	}

	for _, request := range []string{"renewal", "checkpoint", "events", "end"} {
		found := 0

		for _, entry := range list.Entries {
			if entry.refuses(request, u.id) {
				found++
			}
		}

		if found != 1 {
			t.Errorf("denied entries of the refused %s = %d, want 1", request, found)
		}
	}
}

// sendLease sends r with the lease of u.
func (e gateEnv) sendLease(t *testing.T, u gateUpdate, r gateReq) (int, string) {
	t.Helper()

	return doWithAuth(t, e.f, authRequest{method: r.method, path: r.path, auth: u.lease, body: r.body})
}
