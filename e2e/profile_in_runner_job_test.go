//go:build e2e

package e2e_test

import (
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/e2e"
	"opendustpan.org/opendustpan/pkg/launcher"
)

// jobProfileCode prints the values of the profile in the plan. The variable is not
// sensitive, so only the launcher hides the secret. The server also hides an exact copy of
// a value that OpenTofu marks, so the marked value has another text.
const jobProfileCode = `variable "region" { type = string }
variable "password" { type = string }
resource "terraform_data" "known" { input = { region = var.region, plain = var.password } }
resource "terraform_data" "marked" { input = sensitive("pw:${var.password}") }
resource "terraform_data" "unknown" { input = [var.password, terraform_data.known.id] }
output "shown" { value = "${var.region}/${var.password}" }
`

// jobProfileUnit is the workspace of the jobs in a start request.
const jobProfileUnit = `{"tool":"opentofu","name":"` + jobsUnit + `"}`

// jobProfileProgram stands in front of OpenTofu. It prints the variable and the
// credential file of the profile, as a tool with debug output does. The output of show
// is the readable plan, so it stays as OpenTofu writes it.
const jobProfileProgram = `#!/bin/sh
if [ "$1" != show ]; then
  echo "stage=$APP_STAGE"
  echo "key=$(cat "$GOOGLE_APPLICATION_CREDENTIALS")"
  while [ ! -e %s/"$DUSTPAN_JOB_ID" ]; do sleep 0.05; done
fi
exec %s "$@"
`

// TestProfileInRunnerJob proves that a job of a real runner reads the profile of
// its workspace with the real OpenTofu, that its log holds no secret, and that a
// new revision changes the next job and not a job that started before it.
func TestProfileInRunnerJob(t *testing.T) {
	t.Parallel()

	if runtime.GOOS != "linux" || !onMemoryVolume() {
		t.Skip("the launcher needs Linux and " + memoryDir + " on tmpfs")
	}

	stores, err := e2e.Databases()
	if err != nil {
		t.Fatalf("stores: %v", err)
	}

	bin := buildLauncherBinary(t)
	cli := installOneVersion(t, e2e.OpenTofu())

	for _, store := range stores {
		t.Run(string(store), func(t *testing.T) {
			t.Parallel()
			skipWithoutStore(t, store)

			fake := e2e.NewGitHostFakeWithWorker(t)
			env := e2e.NewEnvWithGitHostAndCLI(t.Context(), t, cli, store, fake)
			profileInRunnerJob(t, env, fake, cli, bin)
		})
	}
}

// jobProfileDoc returns the document of the profile for one region.
func jobProfileDoc(region string) string {
	return "schemaVersion: 1\nvalues:\n  db:\n    password: { $secret: " + profileSecret + " }\nexports:\n" +
		"  variables:\n    APP_STAGE: stage-" + region + "\n" +
		"  files:\n    key.json:\n      variable: GOOGLE_APPLICATION_CREDENTIALS\n      content: ${ values.db.password }\n" +
		"  opentofu:\n    region: " + region + "\n    password: ${ values.db.password }\n"
}

func profileInRunnerJob(t *testing.T, env *e2e.Env, fake *e2e.GitHostFake, cli e2e.Install, bin string) {
	t.Helper()

	poolID := realRunSetup(t, env)

	createJobsWorkspace(t, env)

	unitID := plannerUnitSettings(t, env, poolID)

	host := newHostScenario(env, fake)
	host.operatorRegisters(t)
	connection := host.makeConnection(t).ID
	repo := fake.Events().AddGitRepo(t, jobSourceRepo)
	repo.Commit(t, map[string]string{"main.tf": jobProfileCode})

	env.APIStepA(t.Context(), t, e2e.APIStepSpec{
		UserAgent: jobsAgent, Name: "profile in a job: protect the branch main", Method: http.MethodPut,
		Path: sourceFilterPath,
		Body: `{"submodules":[],"largeFiles":[],"failOnDenied":false,"protectedBranches":["main"]}`,
		Want: http.StatusOK, Scheme: "token", Check: nil,
	})

	var tag profileTag

	profileStep(t, env, profileRequest("profile in a job: create the profile", http.MethodPost, profilesBase,
		http.StatusCreated).checking(tag.remember).
		withBody(profileJSON(t, map[string]string{"name": "job-profile", "document": jobProfileDoc("eu-1")})))
	attachToUnit(t, env, tag.id, unitID)

	// The profile gives its secrets to the code location of the unit, and the
	// job starts from the protected branch of the repository of the connection.
	env.APIStepWithHeadersAs(t.Context(), t, env.AdminToken(), e2e.APIStepSpec{
		UserAgent: jobsAgent, Name: "profile in a job: set the code location of the unit", Method: http.MethodPut,
		Path: "/api/dustpan/v1/namespaces/" + e2e.Namespace + "/units/" + unitID + "/settings",
		Body: `{"pool":"` + poolID + `","codeLocation":{"connection":"` + connection + `","repository":"` +
			jobSourceRepo + `","ref":"main","directory":"net"}}`,
		Want: http.StatusOK, Scheme: "token", Check: nil,
	}, map[string]string{"If-Match": `"1"`})

	// No runner is there yet, so the first job waits while the profile changes.
	before := profileJobStart(t, env, connection)

	profileStep(t, env, profileRequest("profile in a job: save a new revision", http.MethodPost,
		profilesBase+"/"+tag.id+"/revisions", http.StatusCreated).withTag(tag.etag).
		withBody(profileJSON(t, map[string]string{"document": jobProfileDoc("eu-2")})))

	after := profileJobStart(t, env, connection)

	sync := t.TempDir()
	runner := env.StartMachineRunner(t.Context(), t, e2e.MachineRunnerConfig{
		Launcher:   func(args, env []string) *exec.Cmd { return process(bin, args, env) },
		CLI:        jobProfileCLI(t, cli, sync),
		SecretsDir: memoryDir,
		CodeDir:    "",
		Join:       e2e.RunnerJoin{Namespace: e2e.Namespace, Pool: poolID, Name: "host-1", Labels: nil, Isolation: ""},
	})

	planner := serviceWithRole(t, env, "profile-planner", "planner").token.Secret

	for id, region := range map[string]string{before: "eu-1", after: "eu-2"} {
		streamProfileLog(t, env, id, sync)
		realRunWait(t, env, id)
		plannerSeesNoSecret(t, env, planner, id)

		log := realRunLog(t, env, id)
		for _, want := range []string{
			"stage=stage-" + region, "key=" + launcher.MaskText, `"` + region + "/" + launcher.MaskText + `"`,
		} {
			if !strings.Contains(log, want) {
				t.Errorf("the log of the job at %s has no %q:\n%s", region, want, e2e.ReportText(log, profileSecret))
			}
		}

		if strings.Contains(log, profileSecret) {
			t.Errorf("the log of the job at %s holds the secret of the profile", region)
		}
	}

	if err := runner.Stop(); err != nil {
		t.Fatalf("the runner ended with %v", err)
	}

	if env.InProcess() {
		return
	}

	if found := env.ServerLogHolds(t, profileSecret); len(found) != 0 {
		t.Error("the log of the server holds the secret of the profile")
	}
}

func streamProfileLog(t *testing.T, env *e2e.Env, id, sync string) {
	t.Helper()

	release := filepath.Join(sync, id)
	defer func() {
		if err := os.WriteFile(release, []byte("release\n"), 0o600); err != nil {
			t.Errorf("release the step of %s: %v", id, err)
		}
	}()

	realRunWaitFor(t, env, id, "a started plan step", func(doc *realRunDoc) bool {
		return len(doc.Phases) == 1 && len(doc.Phases[0].Steps) > 0
	})

	stream := openLogStream(t.Context(), t, env, id, "")
	defer closeStream(t, stream)

	var log strings.Builder
	for {
		line := stream.next(t)
		if line.Done {
			t.Fatal("the log stream ended before the masked line")
		}

		log.WriteString(line.Text)
		if strings.Contains(log.String(), profileSecret) {
			t.Fatal("the live log stream holds the profile secret")
		}

		if strings.Contains(log.String(), "key="+launcher.MaskText) {
			if state := realRunRead(t, env, id).State; realRunEnded(state) {
				t.Errorf("the job state after the live masked line = %s, want a state that is not final", state)
			}

			return
		}
	}
}

// plannerSeesNoSecret proves that a person with the role planner alone reads the plan
// summary and the log of the job id with no secret of the profile, and that the summary
// still shows each change.
func plannerSeesNoSecret(t *testing.T, env *e2e.Env, token, id string) {
	t.Helper()

	for _, path := range []string{"/plan/summary", "/logs/plan"} {
		status, body, err := env.APIStatusAs(t.Context(), token, http.MethodGet, jobPath(e2e.Namespace, id)+path, "")
		if err != nil || status != http.StatusOK {
			t.Fatalf("read %s as the planner = %d, %v", path, status, err)
		}

		if strings.Contains(body, profileSecret) {
			t.Errorf("%s shows the secret of the profile to the planner", path)
		}

		if path == "/logs/plan" {
			continue
		}

		for _, want := range []string{
			"terraform_data.known", "terraform_data.marked", "terraform_data.unknown", `"masked"`,
		} {
			if !strings.Contains(body, want) {
				t.Errorf("the summary has no %s:\n%s", want, e2e.ReportText(body, profileSecret))
			}
		}
	}
}

// attachToUnit attaches the profile id to the unit as a service account, which
// becomes the authority of the attachment.
func attachToUnit(t *testing.T, env *e2e.Env, id, unitID string) {
	t.Helper()

	env.APIStepWithHeadersAs(t.Context(), t, attachOwner(t, env, "job").token.Secret, e2e.APIStepSpec{
		UserAgent: profileAgent, Name: "profile in a job: attach the profile", Method: http.MethodPost,
		Path: attachmentsBase, Scheme: "token", Want: http.StatusCreated, Check: nil,
		Body: fmt.Sprintf(`{"profile":%q,"object":{"kind":"unit","id":%q},"position":1,"reason":"e2e"}`, id, unitID),
	}, nil)
}

// jobProfileCLI returns cli with jobProfileProgram in front of it.
func jobProfileCLI(t *testing.T, cli e2e.Install, sync string) e2e.Install {
	t.Helper()

	path := filepath.Join(t.TempDir(), "tofu")
	// #nosec G306 -- the steps run the program.
	if err := os.WriteFile(path, fmt.Appendf(nil, jobProfileProgram, shellQuote(sync), cli.Binary()), 0o700); err != nil {
		t.Fatalf("write the program: %v", err)
	}

	return cli.WithBinary(path)
}

// profileJobStart starts a plan job of the profile workspace from the
// protected branch main of the repository of the connection.
func profileJobStart(t *testing.T, env *e2e.Env, connection string) string {
	t.Helper()

	var id string

	env.APIStepA(t.Context(), t, e2e.APIStepSpec{
		UserAgent: jobsAgent, Name: "profile in a job: start a plan job", Method: http.MethodPost,
		Path: jobsRoute, Want: http.StatusCreated, Scheme: "token",
		Body: `{"unit":` + jobProfileUnit + `,"operation":"plan","pool":"` + jobsPool + `",` +
			`"location":{"connection":"` + connection + `","repository":"` + jobSourceRepo +
			`","ref":"main","directory":""},"reason":"e2e"}`,
		Check: func(body string) error { return decodeLoopID(body, &id) },
	})

	return id
}
