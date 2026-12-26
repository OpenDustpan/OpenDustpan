//go:build e2e

package e2e_test

import (
	"encoding/json"
	"net/http"
	"os/exec"
	"runtime"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/e2e"
	"opendustpan.org/opendustpan/pkg/access"
)

// TestRunTriggersMachinePlan follows a manual fire through the signed runner
// claim and the OpenTofu plan. The unit supplies the pool and code location.
func TestRunTriggersMachinePlan(t *testing.T) {
	t.Parallel()

	if runtime.GOOS != "linux" || !onMemoryVolume() {
		t.Skip("the launcher needs Linux and " + memoryDir + " on tmpfs")
	}

	stores, err := e2e.Databases()
	if err != nil {
		t.Fatalf("stores: %v", err)
	}

	bin := buildLauncherBinary(t)
	cli := planConflictsInstallTofu(t)

	for _, store := range stores {
		t.Run(string(store), func(t *testing.T) {
			t.Parallel()

			ctx := t.Context()
			env := e2e.NewEnvWithRealTimeSignIn(ctx, t, cli, store)
			runs := tofuRuns()
			poolID := realRunSetup(t, env)
			runs.prepare(t, env)
			plannerUnitSettings(t, env, poolID)

			person := scopeIssuePerson(ctx, t, env, "trigger-maintainer")
			principalCall(ctx, t, env, principalStep{
				http.MethodPost,
				"/api/server/namespaces/" + e2e.Namespace + "/grants",
				`{"subject":"principal:` + person.principal.ID + `","role":"` + access.RoleMaintainer + `"}`,
				http.StatusCreated,
			}, nil)

			saved := saveMachineTrigger(t, env, person)
			jobID := fireMachineTrigger(t, env, person.token.Secret, saved)

			modules := newHeldFile(t, runs.held(t))
			modules.release()

			machine := env.StartMachineRunner(ctx, t, e2e.MachineRunnerConfig{
				Launcher:   func(args, env []string) *exec.Cmd { return process(bin, args, env) },
				CLI:        cli,
				SecretsDir: memoryDir,
				CodeDir:    realRunCode(t, runs, modules.server.URL),
				Join: e2e.RunnerJoin{
					Namespace: e2e.Namespace,
					Pool:      poolID,
					Name:      "host-1",
					Labels:    nil,
					Isolation: "",
				},
			})

			realRunWait(t, env, jobID)
			plannerJobs(t, env, 1)
			want := triggerPlanWant{trigger: saved, jobID: jobID, poolID: poolID, runnerID: machine.ID()}
			want.check(t, env, person.token.Secret)
		})
	}
}

// saveMachineTrigger stores a schedule as the namespace maintainer.
func saveMachineTrigger(t *testing.T, env *e2e.Env, person *scopePerson) triggerDoc {
	t.Helper()

	ctx := t.Context()
	token := person.token.Secret

	const units = contextNamespace + "/units"

	status, body, err := env.APIStatusAs(ctx, token, http.MethodGet, units, "")

	var list unitListDoc
	if err != nil || status != http.StatusOK || json.Unmarshal([]byte(body), &list) != nil || len(list.Units) != 1 {
		t.Fatalf("list units = %d, want one unit", status)
	}

	unit := list.Units[0]
	if unit.Name != jobsUnit || unit.UnitID == "" {
		t.Fatal("want the ID of the jobs unit")
	}

	path := units + "/" + unit.UnitID + "/triggers"

	var saved triggerDoc

	env.APIStep(ctx, t, token, e2e.APIStepSpec{
		UserAgent: triggersAgent,
		Scheme:    "token",
		Name:      "save a schedule",
		Method:    http.MethodPost,
		Path:      path,
		Body:      `{"kind":"schedule","frequency":{"preset":"daily"}}`,
		Want:      http.StatusCreated,
		Check:     decodeTrigger(&saved),
	})

	if saved.LastSaver == "" || saved.ID == "" || saved.Unit.ID != unit.UnitID ||
		saved.LastSaver != person.principal.Subject {
		t.Fatal("the saved trigger must identify the unit and the maintainer")
	}

	return saved
}

// fireMachineTrigger retries the same request before a runner can claim the job.
func fireMachineTrigger(t *testing.T, env *e2e.Env, token string, saved triggerDoc) string {
	t.Helper()

	path := contextNamespace + "/units/" + saved.Unit.ID + "/triggers/" + saved.ID + "/fire"

	var jobID string

	for _, name := range []string{"fire by hand", "retry the fire"} {
		var doc fireDoc

		env.APIStepWithHeadersAs(t.Context(), t, token, e2e.APIStepSpec{
			UserAgent: triggersAgent, Scheme: "token", Name: name, Method: http.MethodPost, Path: path,
			Body: `{"reason":"e2e"}`, Want: http.StatusCreated,
			Check: func(body string) error { return json.Unmarshal([]byte(body), &doc) },
		}, map[string]string{"Idempotency-Key": "triggers-machine-plan"})

		if !strings.HasPrefix(doc.Job.ID, "job-") || (jobID != "" && jobID != doc.Job.ID) {
			t.Fatal("both fires must return the same job ID")
		}

		jobID = doc.Job.ID
	}

	return jobID
}

// triggerPlanWant holds the identities from setup, fire and runner registration.
type triggerPlanWant struct {
	trigger  triggerDoc
	jobID    string
	poolID   string
	runnerID string
}

// check reads the job and its plan log as the maintainer.
func (want *triggerPlanWant) check(t *testing.T, env *e2e.Env, token string) {
	t.Helper()

	var job triggerPlanDoc

	path := jobPath(e2e.Namespace, want.jobID)
	status, body, err := env.APIStatusAs(t.Context(), token, http.MethodGet, path, "")
	if err != nil || status != http.StatusOK || json.Unmarshal([]byte(body), &job) != nil {
		t.Fatalf("read the job as the maintainer = %d, want 200 and a job", status)
	}

	job.checkIdentity(t, want.trigger, want.jobID)
	job.checkClaim(t, want.poolID, want.runnerID)

	status, log, err := env.APIStatusAs(t.Context(), token, http.MethodGet, path+"/logs/plan", "")
	if err != nil || status != http.StatusOK || !strings.Contains(log, plannerPlanMark) {
		t.Fatalf("read the plan log = %d, want 200 with the OpenTofu plan", status)
	}
}

// triggerPlanDoc adds the trigger and the claim of each phase to the job fields.
type triggerPlanDoc struct {
	ID        string              `json:"id"`
	Namespace string              `json:"namespace"`
	Unit      jobDocUnit          `json:"unit"`
	Operation string              `json:"operation"`
	Executor  string              `json:"executor"`
	State     string              `json:"state"`
	PoolID    string              `json:"poolID"`
	Source    string              `json:"source"`
	Trigger   triggerPlanOrigin   `json:"trigger"`
	Location  triggerPlanLocation `json:"location"`
	Phases    []realRunPhase      `json:"phases"`
}

// triggerPlanOrigin identifies the saved trigger on a job.
type triggerPlanOrigin struct {
	ID    string `json:"id"`
	Saver string `json:"saver"`
}

// triggerPlanLocation identifies where the job got its code location.
type triggerPlanLocation struct {
	Source string `json:"source"`
}

// checkIdentity matches the job to the fire response and the saved trigger.
func (job *triggerPlanDoc) checkIdentity(t *testing.T, saved triggerDoc, jobID string) {
	t.Helper()

	if job.ID != jobID || job.Namespace != e2e.Namespace || job.Unit.ID != saved.Unit.ID ||
		job.Source != "api" || job.Trigger.ID != saved.ID || job.Trigger.Saver != saved.LastSaver {
		t.Fatal("the job must identify the manual fire, its unit and its saver")
	}
}

// checkClaim checks that only the plan ran and that the machine claimed it once.
func (job *triggerPlanDoc) checkClaim(t *testing.T, poolID, runnerID string) {
	t.Helper()

	if job.Operation != "plan" || job.Executor != "runner" || job.State != "succeeded" ||
		job.PoolID != poolID || job.Location.Source != "unit" {
		t.Fatal("want a successful runner plan with the settings of the unit")
	}

	if len(job.Phases) != 1 || job.Phases[0].Kind != "plan" || job.Phases[0].Claims != 1 ||
		job.Phases[0].Executor != runnerID {
		t.Fatal("want one plan phase with one claim by the machine runner")
	}
}
