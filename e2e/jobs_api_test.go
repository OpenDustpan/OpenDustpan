//go:build e2e

package e2e_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/e2e"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// jobsAgent is the User-Agent of the job API requests. The route coverage
// check counts requests that do not carry the harness agent.
const jobsAgent = "opendustpan-e2e-jobs"

var errJobDoc = errors.New("the job document is not the expected one")

// jobDoc is the part of the job document that the steps read.
type jobDoc struct {
	ID        string      `json:"id"`
	Namespace string      `json:"namespace"`
	Unit      jobDocUnit  `json:"unit"`
	Operation string      `json:"operation"`
	Executor  string      `json:"executor"`
	State     string      `json:"state"`
	Wait      string      `json:"wait"`
	WaitsFor  string      `json:"waitsFor"`
	Pool      string      `json:"pool"`
	PoolID    string      `json:"poolID"`
	Phases    []jobDocRow `json:"phases"`
	Steps     []jobDocRow `json:"steps"`
}

// jobDocUnit is the unit of a job document.
type jobDocUnit struct {
	ID   string `json:"id"`
	Tool string `json:"tool"`
	Name string `json:"name"`
}

// jobDocRow is a phase or a step of a job document. A phase has a kind and a
// step has a name.
type jobDocRow struct {
	Kind string `json:"kind"`
	Name string `json:"name"`
}

// Names of the unit and the pool that the scenario uses.
const (
	jobsUnit = "jobs-network"
	jobsPool = "ci"
)

// TestJobsAPI starts a plan job through the API on a server of each store,
// and reads it back. The workspace comes from the TFE-compatible API and the
// runner pool from the runner management API: no step writes to the store,
// except the last one, which damages the row of the job.
// It proves the answer for the person who may start the job, a start with the
// same Idempotency-Key, the refusals of a start that is not valid, a person
// who may not start it, and a job that does not exist or belongs to another
// namespace.
func TestJobsAPI(t *testing.T) {
	t.Parallel()

	stores, err := e2e.Databases()
	if err != nil {
		t.Fatalf("stores: %v", err)
	}

	for _, store := range stores {
		t.Run(string(store), func(t *testing.T) {
			t.Parallel()

			// The runner management API needs the public URL, which the sign-in setup gives.
			env := e2e.NewEnvWithSignIn(t.Context(), t, e2e.NoCLI(), store)

			jobsScenario(t, env)
		})
	}

	// The list and the log read need a launcher session, which has its own
	// server of each store.
	t.Run("list_and_log", func(t *testing.T) {
		t.Parallel()

		for _, store := range stores {
			t.Run(string(store), func(t *testing.T) {
				t.Parallel()

				listAndLog(t, e2e.NewEnvWithRealTimeSignIn(t.Context(), t, e2e.NoCLI(), store))
			})
		}
	})

	// The plan upload and commit need a launcher session, which has its own
	// server of each store.
	t.Run("plan_parts", func(t *testing.T) {
		t.Parallel()

		for _, store := range stores {
			t.Run(string(store), func(t *testing.T) {
				t.Parallel()

				planPartsScenario(t, e2e.NewEnvWithRealTimeSignIn(t.Context(), t, e2e.NoCLI(), store))
			})
		}
	})

	// The session round trip has its own server of each store: the read of
	// the stored log stops the server.
	t.Run("session_round_trip", func(t *testing.T) {
		t.Parallel()

		for _, store := range stores {
			t.Run(string(store), func(t *testing.T) {
				t.Parallel()

				sessionRoundTrip(t, e2e.NewEnvWithRealTimeSignIn(t.Context(), t, e2e.NoCLI(), store))
			})
		}
	})
}

// jobPath returns the job route of the job id in the namespace ns.
func jobPath(ns, id string) string {
	return "/api/dustpan/v1/namespaces/" + ns + "/jobs/" + id
}

// jobsRoute is the route that starts the jobs of the scenario namespace.
const jobsRoute = "/api/dustpan/v1/namespaces/" + e2e.Namespace + "/jobs"

// startBody returns the body of a start with the fields that a case changes.
func startBody(pool, operation string) string {
	return fmt.Sprintf(`{"unit":{"tool":"opentofu","name":%q},"operation":%q,"pool":%q,`+
		`"location":{"repository":"acme/infra","ref":"main","directory":"net"},"reason":"e2e"}`,
		jobsUnit, operation, pool)
}

func createJobsWorkspace(t *testing.T, env *e2e.Env) {
	t.Helper()
	ctx := t.Context()
	env.APIStepA(ctx, t, e2e.APIStepSpec{
		UserAgent: jobsAgent, Name: "create the workspace", Method: http.MethodPost,
		Path: "/api/v2/organizations/" + e2e.Namespace + "/workspaces",
		Body: `{"data":{"type":"workspaces","attributes":{"name":"` + jobsUnit + `"}}}`,
		Want: http.StatusCreated, Scheme: "", Check: nil,
	})
}

func checkJobDenial(ctx context.Context, t *testing.T, env *e2e.Env, reasonPrefix string) {
	t.Helper()

	checkDenialOf(ctx, t, env, identity.ActionUnitRunPlan, reasonPrefix)
}

// checkDenialOf checks that the audit log of the namespace holds a denied entry of
// the action whose reason starts with reasonPrefix.
func checkDenialOf(
	ctx context.Context, t *testing.T, env *e2e.Env, action identity.Action, reasonPrefix string,
) {
	t.Helper()

	entries, auditErr := fetchAuditEntries(ctx, env, e2e.Namespace)
	if auditErr != nil {
		t.Fatalf("audit entries: %v", auditErr)
	}

	for i := range entries {
		e := &entries[i]
		if e.Action == string(action) && e.Outcome == string(audit.OutcomeDenied) &&
			strings.HasPrefix(e.Reason, reasonPrefix) {
			return
		}
	}

	t.Fatalf("no denied %s entry with the reason %q among %d entries", action, reasonPrefix, len(entries))
}

// TestJobsAPIWithoutPool needs its own denial window so that the gate
// scenario can also check the first refusal of a plan.
func TestJobsAPIWithoutPool(t *testing.T) {
	t.Parallel()
	stores, err := e2e.Databases()
	if err != nil {
		t.Fatalf("stores: %v", err)
	}

	for _, store := range stores {
		t.Run(string(store), func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			env := e2e.NewEnvWithSignIn(ctx, t, e2e.NoCLI(), store)
			createJobsWorkspace(t, env)
			env.APIStepA(ctx, t, e2e.APIStepSpec{
				UserAgent: jobsAgent, Name: "start before the first pool exists", Method: http.MethodPost,
				Path: jobsRoute, Body: noPoolBody(), Want: http.StatusConflict, Scheme: "token",
				Check: codeCheck("runner.pool-required"),
			})
			checkJobDenial(ctx, t, env, "runner.pool-required")
		})
	}
}

func jobsScenario(t *testing.T, env *e2e.Env) {
	t.Helper()

	ctx := t.Context()
	env.CreateNamespace(ctx, t, "elsewhere")

	// The unit and the pool come from the public API of the server.
	createJobsWorkspace(t, env)
	env.APIStepA(ctx, t, e2e.APIStepSpec{
		UserAgent: jobsAgent, Name: "create the runner pool", Method: http.MethodPost,
		Path: "/api/dustpan/v1/namespaces/" + e2e.Namespace + "/runner-pools",
		Body: `{"name":"` + jobsPool + `","purpose":"jobs"}`,
		Want: http.StatusCreated, Scheme: "token", Check: nil,
	})

	started := startsAJob(ctx, t, env)
	checkStartPolicy(t, env, started.ID)
	readsTheJob(ctx, t, env, started)
	// The gate steps come before any other refusal: the limiter of denials
	// writes the first entry of a principal, an action and a namespace in a
	// window, and the check reads that entry.
	gatesAndLimitsRefuseAStart(ctx, t, env)
	aManualLockQueuesAJob(ctx, t, env)
	refusesBadStarts(ctx, t, env)
	defaultsAndPools(ctx, t, env)
	missingJobsAnswerNotFound(ctx, t, env, started)
	approvalsRefuseWhatDoesNotWait(ctx, t, env, started)
	approvalsRejectNeedsCancel(ctx, t, env, started)
	memberStartsNothing(ctx, t, env, started)
	aGateStopsAClaim(ctx, t, env)
	aDisjointClaimsAccepted(ctx, t, env)
	aDamagedJobIsRefusedAndCanceled(ctx, t, env, started)
}

// aDamagedJobIsRefusedAndCanceled damages the stored body of the started job.
// Each route that reads or changes the job then answers 409 with the code
// job.damaged, the same job under another namespace answers 404, and the
// cancel route clears the job. This step comes last: it ends the job.
func aDamagedJobIsRefusedAndCanceled(ctx context.Context, t *testing.T, env *e2e.Env, started jobDoc) {
	t.Helper()

	env.DamageJob(ctx, t, started.ID)

	env.APIStepA(ctx, t, e2e.APIStepSpec{
		UserAgent: jobsAgent, Name: "list a damaged job", Method: http.MethodGet, Path: jobsRoute, Body: "",
		Want: http.StatusOK, Scheme: "token", Check: func(body string) error {
			return checkDamagedListed(body, started.ID)
		},
	})

	for _, step := range []struct {
		name, method, path, body string
	}{
		{"read a damaged job", http.MethodGet, jobPath(e2e.Namespace, started.ID), ""},
		{"read the edits of a damaged job", http.MethodGet, jobPath(e2e.Namespace, started.ID) + "/edits", ""},
		{"approve a damaged job", http.MethodPost, approvalsRoute(started.ID), `{"verdict":"reject"}`},
		{
			"confirm a damaged job", http.MethodPost, jobPath(e2e.Namespace, started.ID) + "/confirmations",
			`{"verdict":"reject"}`,
		},
	} {
		env.APIStepA(ctx, t, e2e.APIStepSpec{
			UserAgent: jobsAgent, Name: step.name, Method: step.method, Path: step.path, Body: step.body,
			Want: http.StatusConflict, Scheme: "token", Check: checkDamagedRefusal,
		})
	}

	env.APIStepA(ctx, t, e2e.APIStepSpec{
		UserAgent: jobsAgent, Name: "read a damaged job under another namespace", Method: http.MethodGet,
		Path: jobPath("elsewhere", started.ID), Body: "", Want: http.StatusNotFound, Scheme: "token",
		Check: codeCheck("job.not-found"),
	})
	env.APIStepA(ctx, t, e2e.APIStepSpec{
		UserAgent: jobsAgent, Name: "cancel a damaged job", Method: http.MethodPost,
		Path: jobPath(e2e.Namespace, started.ID) + "/cancel", Body: `{"reason":"damaged"}`,
		Want: http.StatusOK, Scheme: "token", Check: checkDamagedCanceled,
	})
}

// checkDamagedRefusal checks the 409 for a damaged job: it names the workspace
// of the inventory and the state of the row, and not the name in the body.
func checkDamagedRefusal(body string) error {
	if err := codeCheck("job.damaged")(body); err != nil {
		return err
	}

	var got struct {
		ErrorArgs damagedRow `json:"errorArgs"`
	}

	if err := json.Unmarshal([]byte(body), &got); err != nil {
		return fmt.Errorf("decode the refusal of a damaged job: %w", err)
	}

	if got.ErrorArgs.Unit.Name != jobsUnit || got.ErrorArgs.State == "" || strings.Contains(body, e2e.DamagedUnitName) {
		return fmt.Errorf("%w: the refusal %s, want the unit %s and a state", errJobDoc, body, jobsUnit)
	}

	return nil
}

// checkDamagedCanceled checks the answer of the cancel of a damaged job: it does not
// say canceled, because the server cannot tell if a change began.
func checkDamagedCanceled(body string) error {
	var got struct {
		State  string `json:"state"`
		Reason string `json:"reason"`
	}

	if err := json.Unmarshal([]byte(body), &got); err != nil {
		return fmt.Errorf("decode the canceled job: %w", err)
	}

	if got.State != string(job.StateFailed) || got.Reason != job.ReasonDamagedCancel {
		return fmt.Errorf("%w: the canceled job = %+v, want failed with the reason", errJobDoc, got)
	}

	return nil
}

// damagedPage is the part of a job list that checkDamagedListed reads.
type damagedPage struct {
	Jobs        []jobDoc    `json:"jobs"`
	Damaged     int         `json:"damaged"`
	DamagedJobs damagedRows `json:"damagedJobs"`
}

// damagedRows is the object of the damaged rows of a job list.
type damagedRows struct {
	Rows []damagedRow `json:"rows"`
}

// damagedRow is one entry of damagedJobs in a job list.
type damagedRow struct {
	ID     string     `json:"id"`
	Reason string     `json:"reason"`
	State  string     `json:"state"`
	Unit   jobDocUnit `json:"unit"`
}

// checkDamagedListed checks that the job list in body names the damaged job
// id with a reason, and does not hold it in jobs.
func checkDamagedListed(body, id string) error {
	var page damagedPage
	if err := json.Unmarshal([]byte(body), &page); err != nil {
		return fmt.Errorf("%w: list %s: %w", errJobDoc, body, err)
	}

	for i := range page.Jobs {
		if page.Jobs[i].ID == id {
			return fmt.Errorf("%w: the damaged job %s is in jobs: %s", errJobDoc, id, body)
		}
	}

	for _, row := range page.DamagedJobs.Rows {
		if row.ID == id && row.Reason != "" && row.Unit.Name == jobsUnit && page.Damaged == len(page.DamagedJobs.Rows) {
			return nil
		}
	}

	return fmt.Errorf("%w: damagedJobs does not name %s with a reason and the unit %s: %s", errJobDoc, id,
		jobsUnit, body)
}

// approvalsRoute returns the route that records the verdicts of the job id.
func approvalsRoute(id string) string { return jobPath(e2e.Namespace, id) + "/approvals" }

// approvalsRefuseWhatDoesNotWait proves the approvals route of the server for
// a job that does not wait: a
// plan job waits for no approval. So a verdict on the started job answers 409,
// and a verdict that is not valid, or for a job that does not exist, or with a
// key that the route does not take, is refused before it writes anything. The
// two-approver path has its tests in the job service and in the store suites.
func approvalsRefuseWhatDoesNotWait(ctx context.Context, t *testing.T, env *e2e.Env, started jobDoc) {
	t.Helper()

	for _, step := range []struct {
		name, id, body string
		want           int
		code           string
	}{
		{
			"a verdict on a job that waits for no approval", started.ID, `{"verdict":"reject","comment":"e2e"}`,
			http.StatusConflict, "job.not-awaiting-approval",
		},
		{
			"a verdict that is not valid", started.ID, `{"verdict":"approve; drop"}`, http.StatusUnprocessableEntity,
			"job.invalid",
		},
		{
			"a verdict with a field that the route does not know", started.ID, `{"verdict":"reject","agent":"dusty"}`,
			http.StatusBadRequest, "request.body-invalid",
		},
		{
			"a verdict on a job that does not exist", "job-doesnotexistdoesnot", `{"verdict":"reject"}`,
			http.StatusNotFound, "job.not-found",
		},
	} {
		env.APIStepA(ctx, t, e2e.APIStepSpec{
			UserAgent: jobsAgent, Name: step.name, Method: http.MethodPost,
			Path: approvalsRoute(step.id), Body: step.body, Want: step.want, Scheme: "token",
			Check: codeCheck(step.code),
		})
	}

	env.APIStepA(ctx, t, e2e.APIStepSpec{
		UserAgent: jobsAgent, Name: "read the edits of a job with no edits", Method: http.MethodGet,
		Path: jobPath(e2e.Namespace, started.ID) + "/edits", Body: "", Want: http.StatusNotFound, Scheme: "token",
		Check: codeCheck("job.not-found"),
	})

	env.APIStepWithHeaders(ctx, t, e2e.APIStepSpec{
		UserAgent: jobsAgent, Name: "a verdict with an Idempotency-Key", Method: http.MethodPost,
		Path: approvalsRoute(started.ID), Body: `{"verdict":"reject"}`,
		Want: http.StatusBadRequest, Scheme: "token", Check: codeCheck("request.idempotency-key-invalid"),
	}, map[string]string{"Idempotency-Key": "approve-e2e-key"})
}

// approvalsRejectNeedsCancel proves that a rejection by a person who is not
// the starter needs job:cancel. A member with job:approve and job:read, and no
// job:cancel, rejects the job that the administrator started. The grant list
// shows the role of the member, and the server answers 403 that names
// job:cancel.
func approvalsRejectNeedsCancel(ctx context.Context, t *testing.T, env *e2e.Env, started jobDoc) {
	t.Helper()

	var person e2ePrincipal

	principalCall(ctx, t, env, principalStep{
		method: http.MethodPost, path: "/api/server/principals",
		body: `{"subject":"` + e2e.SignInSubject("reject-no-cancel") + `","kind":"person"}`,
		want: http.StatusCreated,
	}, &person)

	var role e2eRole

	principalCall(ctx, t, env, principalStep{
		method: http.MethodPost, path: "/api/server/roles",
		body: `{"name":"reject-no-cancel","description":"approve and read, no cancel",` +
			`"actions":["namespace:read","unit:read","job:approve","job:read"]}`,
		want: http.StatusCreated,
	}, &role)

	principalCall(ctx, t, env, principalStep{
		method: http.MethodPost, path: "/api/server/namespaces/" + e2e.Namespace + "/grants",
		body: `{"subject":"principal:` + person.ID + `","role":"` + role.ID + `"}`,
		want: http.StatusCreated,
	}, nil)

	checkRejectorGrant(ctx, t, env, person, role)

	token := env.PersonalToken(ctx, t, person.ID, "reject-no-cancel")

	status, body, err := env.ServerAPIStatusAs(
		ctx, token.Secret, http.MethodPost, approvalsRoute(started.ID), `{"verdict":"reject"}`,
	)
	if err != nil {
		t.Fatalf("reject as a member without job:cancel: %v", err)
	}

	if status != http.StatusForbidden || !strings.Contains(body, `"errorCode":"access.denied"`) ||
		!strings.Contains(body, "job:cancel") {
		t.Fatalf("reject as a member without job:cancel = %d %s, want 403 access.denied naming job:cancel",
			status, body)
	}
}

// checkRejectorGrant proves that the grant list shows the role of person, and
// that the stored role holds job:approve and not job:cancel.
func checkRejectorGrant(ctx context.Context, t *testing.T, env *e2e.Env, person e2ePrincipal, role e2eRole) {
	t.Helper()

	var grants e2eGrantList

	principalCall(ctx, t, env, principalStep{
		method: http.MethodGet,
		path:   "/api/server/namespaces/" + e2e.Namespace + "/grants?holder=principal:" + person.ID,
		body:   "",
		want:   http.StatusOK,
	}, &grants)

	held := false

	for i := range grants.Grants {
		if grants.Grants[i].Subject == "principal:"+person.ID && grants.Grants[i].Role == role.ID {
			held = true

			break
		}
	}

	if !held {
		t.Fatalf("grant list of %s holds no grant of %s with role %s", e2e.Namespace, person.ID, role.ID)
	}

	// Read the role that the server stored, not the body that the create
	// answered with.
	var stored e2eRole

	principalCall(ctx, t, env, principalStep{
		method: http.MethodGet, path: "/api/server/roles/" + role.ID, body: "", want: http.StatusOK,
	}, &stored)

	if stored.ID != role.ID {
		t.Fatalf("GET role %s answered role %q", role.ID, stored.ID)
	}

	approve, cancel := false, false

	for _, action := range stored.Actions {
		if action == string(identity.ActionJobApprove) {
			approve = true
		}

		if action == string(identity.ActionJobCancel) {
			cancel = true
		}
	}

	if !approve || cancel {
		t.Fatalf("stored role actions = %q, want job:approve and no job:cancel", stored.Actions)
	}
}

// startsAJob starts the plan job, starts it again with the same key, and
// returns the job.
func startsAJob(ctx context.Context, t *testing.T, env *e2e.Env) jobDoc {
	t.Helper()

	var first jobDoc

	headers := map[string]string{"Idempotency-Key": "jobs-e2e-key-1"}

	env.APIStepWithHeaders(ctx, t, e2e.APIStepSpec{
		UserAgent: jobsAgent, Name: "start a plan job", Method: http.MethodPost, Path: jobsRoute,
		Body: startBody(jobsPool, "plan"), Want: http.StatusCreated, Scheme: "token",
		Check: func(body string) error {
			doc, err := checkStarted(body)
			first = doc

			return err
		},
	}, headers)

	env.APIStepWithHeaders(ctx, t, e2e.APIStepSpec{
		UserAgent: jobsAgent, Name: "start it again with the same key", Method: http.MethodPost,
		Path: jobsRoute, Body: startBody(jobsPool, "plan"), Want: http.StatusCreated, Scheme: "token",
		Check: func(body string) error {
			var doc jobDoc
			if err := json.Unmarshal([]byte(body), &doc); err != nil {
				return fmt.Errorf("decode job: %w", err)
			}

			if doc.ID != first.ID {
				return fmt.Errorf("%w: the second start made job %s, not %s", errJobDoc, doc.ID, first.ID)
			}

			return nil
		},
	}, headers)

	return first
}

// checkStarted checks the document of the job that the start made.
func checkStarted(body string) (jobDoc, error) {
	var doc jobDoc
	if err := json.Unmarshal([]byte(body), &doc); err != nil {
		return jobDoc{}, fmt.Errorf("decode job: %w", err)
	}

	if !strings.HasPrefix(doc.ID, "job-") || doc.Namespace != e2e.Namespace {
		return doc, fmt.Errorf("%w: job %s in %s", errJobDoc, doc.ID, doc.Namespace)
	}

	if doc.Unit.ID == "" || doc.Unit.Tool != "OpenTofu" || doc.Unit.Name != jobsUnit {
		return doc, fmt.Errorf("%w: unit %+v", errJobDoc, doc.Unit)
	}

	// The name comes from the pool reader of the server, the ID from the job.
	if doc.Pool != jobsPool || doc.PoolID == "" {
		return doc, fmt.Errorf("%w: pool %q, poolID %q, want the pool %s", errJobDoc, doc.Pool, doc.PoolID, jobsPool)
	}

	// With no runner online the phase waits dispatched: the claim comes later.
	if doc.Operation != "plan" || doc.Executor != "runner" || doc.State != "dispatched" {
		return doc, fmt.Errorf("%w: operation %s, executor %s, state %s", errJobDoc, doc.Operation, doc.Executor,
			doc.State)
	}

	err := checkJobRows(body, &doc)

	return doc, err
}

// readsTheJob reads the job that the start made.
func readsTheJob(ctx context.Context, t *testing.T, env *e2e.Env, started jobDoc) {
	t.Helper()

	env.APIStepA(ctx, t, e2e.APIStepSpec{
		UserAgent: jobsAgent, Name: "read the job", Method: http.MethodGet, Path: jobPath(e2e.Namespace, started.ID),
		Body: "", Want: http.StatusOK, Scheme: "token",
		Check: func(body string) error {
			doc, err := checkStarted(body)
			if err == nil && doc.ID != started.ID {
				err = fmt.Errorf("%w: job %s, want %s", errJobDoc, doc.ID, started.ID)
			}

			return err
		},
	})
}

// aManualLockQueuesAJob proves a manual lock on the workspace does not refuse
// the start: the job waits queued with the wait reason locked, and no runner
// can claim it until a person removes the lock.
func aManualLockQueuesAJob(ctx context.Context, t *testing.T, env *e2e.Env) {
	t.Helper()

	lock := "/api/inventory/unit-lock?unit=" + url.QueryEscape("opentofu:"+e2e.Namespace+"/"+jobsUnit)

	env.APIStepA(ctx, t, e2e.APIStepSpec{
		UserAgent: jobsAgent, Name: "lock the workspace", Method: http.MethodPut, Path: lock,
		Body: `{"reason":"change window closed"}`, Want: http.StatusOK, Scheme: "", Check: nil,
	})

	env.APIStepA(ctx, t, e2e.APIStepSpec{
		UserAgent: jobsAgent, Name: "start a plan job on a locked workspace", Method: http.MethodPost,
		Path: jobsRoute, Body: startBody(jobsPool, "plan"), Want: http.StatusCreated, Scheme: "token",
		Check: func(body string) error {
			if !strings.Contains(body, `"state":"queued"`) || !strings.Contains(body, `"wait":"locked"`) {
				return fmt.Errorf("%w: body %s, want a queued job that waits for the lock", errJobDoc, body)
			}

			return nil
		},
	})

	theUnitShowsTheQueuedJob(ctx, t, env)
	t.Run("unit states guide", func(t *testing.T) {
		checkUnitStatesGuide(ctx, t, env)
	})

	env.APIStepA(ctx, t, e2e.APIStepSpec{
		UserAgent: jobsAgent, Name: "unlock the workspace", Method: http.MethodDelete, Path: lock, Body: "",
		Want: http.StatusNoContent, Scheme: "", Check: nil,
	})
}

// unitsRoute is the unit list of the scenario namespace.
const unitsRoute = "/api/dustpan/v1/namespaces/" + e2e.Namespace + "/units"

// unitState is one state of a unit in the unit list.
type unitState struct {
	State string `json:"state"`
	Since string `json:"since"`
}

// unitWithStates is the part of a unit that the state steps read.
type unitWithStates struct {
	Name   string      `json:"name"`
	States []unitState `json:"states"`
}

// unitStates is the part of the unit list that the state steps read.
type unitStates struct {
	Units []unitWithStates `json:"units"`
}

// checkQueuedAndLocked checks that the unit list in body holds the workspace
// of the scenario with start times for both queued and locked.
func checkQueuedAndLocked(body string) error {
	var page unitStates
	if err := json.Unmarshal([]byte(body), &page); err != nil {
		return fmt.Errorf("decode units: %w", err)
	}

	i := slices.IndexFunc(page.Units, func(u unitWithStates) bool { return u.Name == jobsUnit })
	if i < 0 {
		return fmt.Errorf("%w: body %s has no unit %s", errJobDoc, body, jobsUnit)
	}

	states := page.Units[i].States

	for _, want := range []string{"queued", "locked"} {
		index := slices.IndexFunc(states, func(s unitState) bool { return s.State == want })
		if index < 0 {
			return fmt.Errorf("%w: missing %s state", errJobDoc, want)
		}

		if _, err := time.Parse(time.RFC3339, states[index].Since); err != nil {
			return fmt.Errorf("%w: invalid %s start time", errJobDoc, want)
		}
	}

	return nil
}

// checkNoUnits checks that the unit list in body is empty.
func checkNoUnits(body string) error {
	var page unitStates
	if err := json.Unmarshal([]byte(body), &page); err != nil {
		return fmt.Errorf("decode units: %w", err)
	}

	if len(page.Units) != 0 {
		return fmt.Errorf("%w: %d units wait for an approval, want none", errJobDoc, len(page.Units))
	}

	return nil
}

// theUnitShowsTheQueuedJob reads the unit list while the job of the locked
// workspace waits. The workspace shows queued next to locked, with a since
// time, and the state filter finds it by queued. No job of the namespace waits
// for an approval: the jobs of the scenario are plan jobs, and a plan phase has no
// approval gate. So the filter by awaiting-approval answers no unit.
func theUnitShowsTheQueuedJob(ctx context.Context, t *testing.T, env *e2e.Env) {
	t.Helper()

	env.APIStepA(ctx, t, e2e.APIStepSpec{
		UserAgent: jobsAgent, Name: "list the units while a job waits", Method: http.MethodGet, Path: unitsRoute,
		Body: "", Want: http.StatusOK, Scheme: "token", Check: checkQueuedAndLocked,
	})

	env.APIStepA(ctx, t, e2e.APIStepSpec{
		UserAgent: jobsAgent, Name: "filter the units by queued", Method: http.MethodGet,
		Path: unitsRoute + "?state=queued", Body: "", Want: http.StatusOK, Scheme: "token", Check: checkQueuedAndLocked,
	})

	env.APIStepA(ctx, t, e2e.APIStepSpec{
		UserAgent: jobsAgent, Name: "filter the units by awaiting-approval", Method: http.MethodGet,
		Path: unitsRoute + "?state=awaiting-approval", Body: "", Want: http.StatusOK, Scheme: "token",
		Check: checkNoUnits,
	})
}

// refusesBadStarts proves a start that is not valid makes no job, with the
// stable code of the refusal.
func refusesBadStarts(ctx context.Context, t *testing.T, env *e2e.Env) {
	t.Helper()

	withCode := func(code string) func(string) error {
		return func(body string) error {
			if !strings.Contains(body, `"errorCode":"`+code+`"`) {
				return fmt.Errorf("%w: body %s, want the code %s", errJobDoc, body, code)
			}

			return nil
		}
	}

	for _, step := range []struct {
		name, body string
		want       int
		code       string
	}{
		{"a start with an invalid pool name", startBody("a b", "plan"), http.StatusBadRequest, "job.invalid"},
		{"a start in a pool that does not exist", startBody("nowhere", "plan"), http.StatusConflict, "runner.pool-required"},
		{"a start of an apply", startBody(jobsPool, "apply"), http.StatusUnprocessableEntity, "job.no-source"},
		{"a start of a destroy", startBody(jobsPool, "destroy"), http.StatusUnprocessableEntity, "job.no-source"},
		{"a start of a refresh", startBody(jobsPool, "refresh"), http.StatusUnprocessableEntity, "job.unsupported"},
		{
			"a start with an operation that does not exist", startBody(jobsPool, "reboot"), http.StatusBadRequest,
			"job.invalid",
		},
		{"a start that picks its source kind", strings.Replace(startBody(jobsPool, "plan"), `"reason"`,
			`"source":"schedule","reason"`, 1), http.StatusBadRequest, "request.body-invalid"},
		{"a start that sends its own steps", strings.Replace(startBody(jobsPool, "plan"), `"reason"`,
			`"steps":[{"args":["sh"]}],"reason"`, 1), http.StatusBadRequest, "request.body-invalid"},
		{"a start with a directory above the checkout", strings.Replace(startBody(jobsPool, "plan"), `"net"`,
			`"../net"`, 1), http.StatusBadRequest, "job.invalid"},
	} {
		env.APIStepA(ctx, t, e2e.APIStepSpec{
			UserAgent: jobsAgent, Name: step.name, Method: http.MethodPost, Path: jobsRoute,
			Body: step.body, Want: step.want, Scheme: "token", Check: withCode(step.code),
		})
	}

	// Each refused start has a denied entry that names both missing parts.
	for _, action := range []identity.Action{identity.ActionUnitRunApply, identity.ActionUnitRunDestroy} {
		checkDenialOf(ctx, t, env, action, "the server cannot give the code of the job to a runner; "+
			"the server cannot check the claim on the resources of the job")
	}

	// A runner runs the Pulumi CLI plan of a live stack.
	createStack(ctx, t, env, e2e.Namespace+"/"+jobsUnit+"/prod")
	env.APIStepA(ctx, t, e2e.APIStepSpec{
		UserAgent: jobsAgent, Name: "a start of a plan of a Pulumi stack", Method: http.MethodPost,
		Path: jobsRoute, Body: strings.Replace(startBody(jobsPool, "plan"), `"tool":"opentofu","name":"`+jobsUnit+`"`,
			`"tool":"pulumi","name":"`+jobsUnit+`/prod"`, 1),
		Want: http.StatusCreated, Scheme: "token", Check: func(body string) error {
			var doc jobDoc
			if err := json.Unmarshal([]byte(body), &doc); err != nil {
				return fmt.Errorf("%w: decode Pulumi plan job: %w", errJobDoc, err)
			}
			if doc.Unit.Tool != "Pulumi" || doc.Operation != "plan" || doc.State == "" {
				return fmt.Errorf("%w: Pulumi plan job = %+v", errJobDoc, doc)
			}
			return nil
		},
	})

	env.APIStepA(ctx, t, e2e.APIStepSpec{
		UserAgent: jobsAgent, Name: "a start on a unit that does not exist", Method: http.MethodPost,
		Path: jobsRoute, Body: strings.Replace(startBody(jobsPool, "plan"), jobsUnit, "no-such", 1),
		Want: http.StatusForbidden, Scheme: "token", Check: nil,
	})

	withUnitConflict := map[string]string{"Idempotency-Key": "jobs-e2e-key-1"}

	env.APIStepWithHeaders(ctx, t, e2e.APIStepSpec{
		UserAgent: jobsAgent, Name: "a start with the key of another request", Method: http.MethodPost,
		Path: jobsRoute, Body: strings.Replace(startBody(jobsPool, "plan"), `"e2e"`, `"another reason"`, 1),
		Want: http.StatusUnprocessableEntity, Scheme: "token", Check: withCode("request.idempotency-key-reused"),
	}, withUnitConflict)

	env.APIStepWithHeaders(ctx, t, e2e.APIStepSpec{
		UserAgent: jobsAgent, Name: "a start with a bad key", Method: http.MethodPost, Path: jobsRoute,
		Body: startBody(jobsPool, "plan"), Want: http.StatusBadRequest, Scheme: "token",
		Check: withCode("request.idempotency-key-invalid"),
	}, map[string]string{"Idempotency-Key": strings.Repeat("k", 256)})
}

// missingJobsAnswerNotFound proves the 404 of a job that does not exist, of a
// job under the path of another namespace and of a malformed ID, and that the
// job route takes no write.
func missingJobsAnswerNotFound(ctx context.Context, t *testing.T, env *e2e.Env, started jobDoc) {
	t.Helper()

	notFound := func(body string) error {
		if !strings.Contains(body, `"message":"not found"`) {
			return fmt.Errorf("%w: body %s", errJobDoc, body)
		}

		return nil
	}

	for _, step := range []struct{ name, path string }{
		{"a job that does not exist", jobPath(e2e.Namespace, "job-doesnotexistdoesnot")},
		{"a job under the path of another namespace", jobPath("elsewhere", started.ID)},
		{"a malformed job ID", jobPath(e2e.Namespace, "not-a-job")},
	} {
		env.APIStepA(ctx, t, e2e.APIStepSpec{
			UserAgent: jobsAgent, Name: step.name, Method: http.MethodGet, Path: step.path, Body: "",
			Want: http.StatusNotFound, Scheme: "token", Check: notFound,
		})
	}

	env.APIStepA(ctx, t, e2e.APIStepSpec{
		UserAgent: jobsAgent, Name: "a write on the job route", Method: http.MethodDelete,
		Path: jobPath(e2e.Namespace, started.ID), Body: "", Want: http.StatusMethodNotAllowed, Scheme: "token",
		Check: nil,
	})
}

// checkJobRows checks the phases and the steps of the job document, and that
// the document holds no argument of a step.
func checkJobRows(body string, doc *jobDoc) error {
	switch {
	case len(doc.Phases) != 1 || doc.Phases[0].Kind != "plan":
		return fmt.Errorf("%w: phases %+v", errJobDoc, doc.Phases)
	case len(doc.Steps) != 2 || doc.Steps[0].Name != "init" || doc.Steps[1].Name != "plan":
		return fmt.Errorf("%w: steps %+v", errJobDoc, doc.Steps)
	case strings.Contains(body, `"args"`):
		return fmt.Errorf("%w: the answer holds the arguments of a step", errJobDoc)
	default:
		return nil
	}
}

// memberStartsNothing proves a person with no grant can neither start a job
// nor read one: the namespace and the job answer 404. A binary server has no
// member token, so it skips.
func memberStartsNothing(ctx context.Context, t *testing.T, env *e2e.Env, started jobDoc) {
	t.Helper()

	token, ok := env.MemberToken()
	if !ok {
		return
	}

	status, body, err := env.ServerAPIStatusAs(ctx, token, http.MethodGet, jobPath(e2e.Namespace, started.ID), "")
	if err != nil {
		t.Fatalf("read the job as a member: %v", err)
	}

	if status != http.StatusNotFound || !strings.Contains(body, `"message":"not found"`) {
		t.Fatalf("member reads the job = %d %s, want the 404 of an unknown job", status, body)
	}

	status, body, err = env.ServerAPIStatusAs(ctx, token, http.MethodPost, jobsRoute,
		startBody(jobsPool, "plan"))
	if err != nil {
		t.Fatalf("start a job as a member: %v", err)
	}

	if status != http.StatusNotFound {
		t.Fatalf("member starts a job = %d %s, want 404", status, body)
	}
}

// noLocationBody is a start that names no code location.
func noLocationBody(pool string) string {
	if pool == "" {
		return fmt.Sprintf(`{"unit":{"tool":"opentofu","name":%q},"operation":"plan","reason":"e2e"}`, jobsUnit)
	}

	return fmt.Sprintf(`{"unit":{"tool":"opentofu","name":%q},"operation":"plan","pool":%q,"reason":"e2e"}`,
		jobsUnit, pool)
}

// noPoolBody is a start that names a code location and no pool.
func noPoolBody() string {
	return fmt.Sprintf(`{"unit":{"tool":"opentofu","name":%q},"operation":"plan",`+
		`"location":{"repository":"acme/infra","ref":"main","directory":"net"},"reason":"e2e"}`, jobsUnit)
}

// codeCheck returns a check of the stable code of a refusal.
func codeCheck(code string) func(string) error {
	return func(body string) error {
		if !strings.Contains(body, `"errorCode":"`+code+`"`) {
			return fmt.Errorf("%w: body %s, want the code %s", errJobDoc, body, code)
		}

		return nil
	}
}

// defaultsAndPools proves the default pool, the refusal of a start with no
// code location, and the refusal of a default when the namespace has two job
// pools. The administrator holds the actions of a pool and a location.
func defaultsAndPools(ctx context.Context, t *testing.T, env *e2e.Env) {
	t.Helper()

	env.APIStepA(ctx, t, e2e.APIStepSpec{
		UserAgent: jobsAgent, Name: "start on the only job pool", Method: http.MethodPost, Path: jobsRoute,
		Body: noPoolBody(), Want: http.StatusCreated, Scheme: "token", Check: nil,
	})
	env.APIStepA(ctx, t, e2e.APIStepSpec{
		UserAgent: jobsAgent, Name: "a start with no code location", Method: http.MethodPost, Path: jobsRoute,
		Body: noLocationBody(""), Want: http.StatusUnprocessableEntity, Scheme: "token",
		Check: codeCheck("job.unsupported"),
	})
	env.APIStepA(ctx, t, e2e.APIStepSpec{
		UserAgent: jobsAgent, Name: "create a second job pool", Method: http.MethodPost,
		Path: "/api/dustpan/v1/namespaces/" + e2e.Namespace + "/runner-pools",
		Body: `{"name":"deploy","purpose":"jobs"}`,
		Want: http.StatusCreated, Scheme: "token", Check: nil,
	})
	env.APIStepA(ctx, t, e2e.APIStepSpec{
		UserAgent: jobsAgent, Name: "a start with two job pools and no pool", Method: http.MethodPost,
		Path: jobsRoute, Body: noPoolBody(), Want: http.StatusUnprocessableEntity, Scheme: "token",
		Check: codeCheck("job.unsupported"),
	})
	env.APIStepA(ctx, t, e2e.APIStepSpec{
		UserAgent: jobsAgent, Name: "start on the second pool by name", Method: http.MethodPost, Path: jobsRoute,
		Body: startBody("deploy", "plan"), Want: http.StatusCreated, Scheme: "token", Check: nil,
	})
	env.APIStepA(ctx, t, e2e.APIStepSpec{
		UserAgent: jobsAgent, Name: "a start with a connection that the namespace does not hold",
		Method: http.MethodPost, Path: jobsRoute,
		Body: strings.Replace(startBody("deploy", "plan"), `"repository"`, `"connection":"other-conn","repository"`, 1),
		Want: http.StatusForbidden, Scheme: "token", Check: nil,
	})
}

// gatesAndLimitsRefuseAStart proves a start fails closed when an enforced
// gate at state.write or change.propose covers the unit, goes on when the
// gate is in evaluate mode, and fails when an access limit forbids the start
// action. Each refusal writes an audit entry. The steps write gates through
// the store: the binary server has no such step, and the scenario then skips.
func gatesAndLimitsRefuseAStart(ctx context.Context, t *testing.T, env *e2e.Env) {
	t.Helper()

	ns := namespace.Name(e2e.Namespace)

	unitScope, err := gate.UnitScope(ns, "opentofu", jobsUnit)
	if err != nil {
		t.Fatalf("unit scope: %v", err)
	}

	newGate := func(scope gate.Scope, id string, point gate.DecisionPoint, mode gate.Mode) gate.Gate {
		return gate.Gate{
			Scope:         scope,
			ID:            gate.ID(id),
			Version:       0,
			DecisionPoint: point,
			Condition:     "",
			Unless:        "",
			Outcome:       gate.OutcomeDeny,
			Message:       "Plans are frozen.",
			Mode:          mode,
			OnError:       gate.OnErrorFail,
			Final:         false,
			CheckedWith:   gate.CheckedWith{Engine: "", Schema: gate.SchemaVersion{Subject: "", Major: 0, Minor: 0}},
			State:         "",
			Reads:         nil,
		}
	}

	refused := func(name string, want int, code string) {
		check := codeCheck(code)
		if code == "" {
			check = nil
		}

		env.APIStepA(ctx, t, e2e.APIStepSpec{
			UserAgent: jobsAgent,
			Name:      name,
			Method:    http.MethodPost,
			Path:      jobsRoute,
			Body:      startBody(jobsPool, "plan"),
			Want:      want,
			Scheme:    "token",
			Check:     check,
		})
	}

	// An enforced gate at state.write on the unit.
	stateWrite := newGate(unitScope, "no-plans", gate.PointStateWrite, gate.ModeEnforce)
	must(t, env.PutGate(ctx, t, stateWrite))

	refused("a start with an enforced gate at state.write", http.StatusForbidden, "job.gate-enforced")
	checkJobDenial(ctx, t, env, "an enforced gate covers the unit: no-plans")
	must(t, env.DeleteGate(ctx, t, unitScope, stateWrite.ID))

	// An enforced gate at change.propose in the namespace.
	propose := newGate(gate.NamespaceScope(ns), "review-first", gate.PointChangePropose, gate.ModeEnforce)
	must(t, env.PutGate(ctx, t, propose))
	refused("a start with an enforced gate at change.propose", http.StatusForbidden, "job.gate-enforced")
	must(t, env.DeleteGate(ctx, t, propose.Scope, propose.ID))

	// A gate in evaluate mode does not stop the start.
	watch := newGate(unitScope, "watch-plans", gate.PointStateWrite, gate.ModeEvaluate)
	must(t, env.PutGate(ctx, t, watch))
	refused("a start with a gate in evaluate mode", http.StatusCreated, "")
	must(t, env.DeleteGate(ctx, t, unitScope, watch.ID))

	// An access limit that forbids the start action of the starter.
	limit := gate.AccessLimit{
		Scope: unitScope, ID: "no-plan-starts", Version: 0,
		Policy: `forbid (principal, action == OpenDustpan::Action::"unit:run-plan", resource);`,
	}
	must(t, env.PutAccessLimit(ctx, t, limit))
	refused("a start that an access limit forbids", http.StatusForbidden, "")
	must(t, env.DeleteAccessLimit(ctx, t, limit.Scope, limit.ID))

	refused("a start after the gates and the limit are gone", http.StatusCreated, "")
}

// checkStartPolicy finds the start by job ID, also after a repeat of the
// request with the same key. The policy returns a version even for a plan.
func checkStartPolicy(t *testing.T, env *e2e.Env, id string) {
	t.Helper()

	entries, err := fetchAuditEntries(t.Context(), env, e2e.Namespace)
	if err != nil {
		t.Fatalf("read job start audit entries: %v", err)
	}

	var versions []string
	for i := range entries {
		entry := &entries[i]
		if entry.Action != string(identity.ActionUnitRunPlan) || entry.Outcome != string(audit.OutcomeSuccess) {
			continue
		}

		changes := map[string]string{}
		for _, change := range entry.Changes {
			changes[change.Key] = change.New
		}
		if changes["job"] == id {
			versions = append(versions, changes["policy-version"])
		}
	}

	if len(versions) != 1 || versions[0] != "approval-defaults" {
		t.Fatalf("job %s start policy versions = %q, want one approval-defaults", id, versions)
	}
}
