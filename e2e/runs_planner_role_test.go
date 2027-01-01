//go:build e2e

package e2e_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os/exec"
	"runtime"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/e2e"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
)

// plannerPlanMark is the text that the plan of realRunCode puts in the log.
const plannerPlanMark = "1 to add, 0 to change, 0 to destroy"

// TestPlannerStartsPlanJobOnly proves what a person with only the planner role
// can start: a plan job, which a runner completes and whose log the person
// reads. The server refuses an apply job and a destroy job of the same person
// with 403, stores no job for them and writes each refusal to the audit log.
func TestPlannerStartsPlanJobOnly(t *testing.T) {
	t.Parallel()

	if runtime.GOOS != "linux" || !onMemoryVolume() {
		t.Skip("the launcher needs Linux and " + memoryDir + " on tmpfs")
	}

	stores, err := e2e.Databases()
	if err != nil {
		t.Fatalf("stores: %v", err)
	}

	bin := buildLauncherBinary(t)
	tool, fetcher := e2e.OpenTofu(), sharedFetcher(t)

	for _, label := range tool.Versions() {
		t.Run(label, func(t *testing.T) {
			t.Parallel()

			ctx, cancel := context.WithTimeout(t.Context(), installLimit)
			defer cancel()

			cli, err := fetcher.Install(ctx, tool, label)
			if err != nil {
				t.Fatalf("install %s %s: %v", tool.Name, label, err)
			}

			for _, store := range stores {
				t.Run(string(store), func(t *testing.T) {
					t.Parallel()

					env := e2e.NewEnvWithRealTimeSignIn(t.Context(), t, cli, store)
					plannerStartsPlanOnly(t, env, cli, bin)
				})
			}
		})
	}
}

// plannerStartsPlanOnly runs the steps on one server.
func plannerStartsPlanOnly(t *testing.T, env *e2e.Env, cli e2e.Install, bin string) {
	t.Helper()

	ctx := t.Context()
	runs := tofuRuns()
	poolID := realRunSetup(t, env)
	runs.prepare(t, env)
	plannerUnitSettings(t, env, poolID)

	// The person comes before the runner: the real server binary restarts when
	// the suite makes a person, and a poll of a runner delays that stop.
	person := scopeIssuePerson(ctx, t, env, "run-planner")

	// Without the role, the same person cannot start the plan job.
	env.APIStep(ctx, t, person.token.Secret, plannerStart("plan", http.StatusNotFound, nil))

	principalCall(ctx, t, env, principalStep{
		http.MethodPost, "/api/server/namespaces/" + e2e.Namespace + "/grants",
		`{"subject":"principal:` + person.principal.ID + `","role":"` + access.RolePlanner + `"}`, http.StatusCreated,
	}, nil)

	modules := newHeldFile(t, runs.held(t))
	modules.release()

	env.StartMachineRunner(ctx, t, e2e.MachineRunnerConfig{
		Launcher:   func(args, env []string) *exec.Cmd { return process(bin, args, env) },
		CLI:        cli,
		SecretsDir: memoryDir,
		CodeDir:    realRunCode(t, runs, modules.server.URL),
		Join:       e2e.RunnerJoin{Namespace: e2e.Namespace, Pool: poolID, Name: "host-1", Labels: nil, Isolation: ""},
	})

	// The refusals come first, so the list of jobs shows that they store none.
	refused := map[string]identity.Action{
		"apply": identity.ActionUnitRunApply, "destroy": identity.ActionUnitRunDestroy,
	}
	for operation := range refused {
		env.APIStep(ctx, t, person.token.Secret,
			plannerStart(operation, http.StatusForbidden, codeCheck("access.denied")))
	}

	plannerJobs(t, env, 0)

	for operation, action := range refused {
		plannerDenialAudited(t, env, person, operation, action)
	}

	var jobID string

	env.APIStep(ctx, t, person.token.Secret, plannerStart("plan", http.StatusCreated,
		func(body string) error { return decodeLoopID(body, &jobID) }))
	realRunWait(t, env, jobID)
	plannerJobs(t, env, 1)

	status, log, err := env.APIStatusAs(ctx, person.token.Secret, http.MethodGet,
		jobPath(e2e.Namespace, jobID)+"/logs/plan", "")
	if err != nil || status != http.StatusOK || !strings.Contains(log, plannerPlanMark) {
		t.Fatalf("read the log as the planner = %d, %v, want 200 with the plan:\n%s", status, err, log)
	}
}

// plannerUnitSettings stores the pool and the code location in the settings of
// the unit. A planner may not name them in a request: that needs other actions.
// It returns the ID of the unit.
func plannerUnitSettings(t *testing.T, env *e2e.Env, poolID string) string {
	t.Helper()

	base := "/api/dustpan/v1/namespaces/" + e2e.Namespace + "/units"

	status, body, err := env.APIStatus(t.Context(), http.MethodGet, base, "")
	if err != nil || status != http.StatusOK {
		t.Fatalf("list the units = %d, %v: %s", status, err, body)
	}

	var list unitListDoc
	if err = json.Unmarshal([]byte(body), &list); err != nil || len(list.Units) != 1 {
		t.Fatalf("the unit list = %s, %v, want one unit", body, err)
	}

	env.APIStepWithHeadersAs(t.Context(), t, env.AdminToken(), e2e.APIStepSpec{
		UserAgent: jobsAgent, Name: "planner job: store the settings of the unit", Method: http.MethodPut,
		Path: base + "/" + list.Units[0].UnitID + "/settings",
		Body: `{"pool":"` + poolID + `","codeLocation":{"repository":"acme/infra","ref":"main","directory":"net"}}`,
		Want: http.StatusOK, Scheme: "token", Check: nil,
	}, map[string]string{"If-Match": `"0"`})

	return list.Units[0].UnitID
}

// plannerStart is the step that starts a job of operation. It names no pool and
// no code location.
func plannerStart(operation string, want int, check func(string) error) e2e.APIStepSpec {
	return e2e.APIStepSpec{
		UserAgent: jobsAgent, Name: "planner job: start a job of the operation " + operation, Method: http.MethodPost,
		Path: jobsRoute,
		Body: fmt.Sprintf(`{"unit":{"tool":"opentofu","name":%q},"operation":%q,"reason":"e2e"}`, jobsUnit, operation),
		Want: want, Scheme: "token", Check: check,
	}
}

// plannerJobs fails if the namespace does not hold want jobs.
func plannerJobs(t *testing.T, env *e2e.Env, want int) {
	t.Helper()

	status, body, err := env.APIStatus(t.Context(), http.MethodGet, jobsRoute, "")
	if err != nil || status != http.StatusOK {
		t.Fatalf("list the jobs = %d, %v: %s", status, err, body)
	}

	var list struct {
		Jobs *[]jobDoc `json:"jobs"`
	}

	if err = json.Unmarshal([]byte(body), &list); err != nil || list.Jobs == nil {
		t.Fatalf("decode the list of jobs: %v: %s", err, body)
	}

	if len(*list.Jobs) != want {
		t.Fatalf("the namespace holds %d jobs, want %d: a refused start stores none: %s", len(*list.Jobs), want, body)
	}
}

// plannerDenialAudited fails if the audit log has no denied entry of action
// with the person as the actor.
func plannerDenialAudited(
	t *testing.T, env *e2e.Env, person *scopePerson, operation string, action identity.Action,
) {
	t.Helper()

	entries, err := fetchAuditEntries(t.Context(), env, e2e.Namespace)
	if err != nil {
		t.Fatalf("audit entries: %v", err)
	}

	for i := range entries {
		e := &entries[i]
		if e.Action == string(action) && e.Outcome == string(audit.OutcomeDenied) &&
			e.Subject == person.principal.Subject {
			return
		}
	}

	t.Fatalf("no denied %s entry of the planner for the %s job among %d entries", action, operation, len(entries))
}
