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
// sensitive, so only the launcher hides the secret.
const jobProfileCode = `variable "region" { type = string }
variable "password" { type = string }
output "shown" { value = "${var.region}/${var.password}" }
`

// jobProfileProgram stands in front of OpenTofu. It prints the variable and the
// credential file of the profile, as a tool with debug output does.
const jobProfileProgram = `#!/bin/sh
echo "stage=$APP_STAGE"
echo "key=$(cat "$GOOGLE_APPLICATION_CREDENTIALS")"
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

			profileInRunnerJob(t, e2e.NewEnvWithRealTimeSignIn(t.Context(), t, cli, store), cli, bin)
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

func profileInRunnerJob(t *testing.T, env *e2e.Env, cli e2e.Install, bin string) {
	t.Helper()

	poolID := realRunSetup(t, env)
	unitID := plannerUnitSettings(t, env, poolID)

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

	// No runner is there yet, so the first job waits while the profile changes.
	before := realRunStart(t, env, "")

	profileStep(t, env, profileRequest("profile in a job: save a new revision", http.MethodPost,
		profilesBase+"/"+tag.id+"/revisions", http.StatusCreated).withTag(tag.etag).
		withBody(profileJSON(t, map[string]string{"document": jobProfileDoc("eu-2")})))

	after := realRunStart(t, env, "")

	runner := env.StartMachineRunner(t.Context(), t, e2e.MachineRunnerConfig{
		Launcher:   func(args, env []string) *exec.Cmd { return process(bin, args, env) },
		CLI:        jobProfileCLI(t, cli),
		SecretsDir: memoryDir,
		CodeDir:    jobProfileCodeDir(t),
		Join:       e2e.RunnerJoin{Namespace: e2e.Namespace, Pool: poolID, Name: "host-1", Labels: nil, Isolation: ""},
	})

	for id, region := range map[string]string{before: "eu-1", after: "eu-2"} {
		realRunWait(t, env, id, "succeeded")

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
func jobProfileCLI(t *testing.T, cli e2e.Install) e2e.Install {
	t.Helper()

	path := filepath.Join(t.TempDir(), "tofu")
	// #nosec G306 -- the steps run the program.
	if err := os.WriteFile(path, fmt.Appendf(nil, jobProfileProgram, cli.Binary()), 0o700); err != nil {
		t.Fatalf("write the program: %v", err)
	}

	return cli.WithBinary(path)
}

func jobProfileCodeDir(t *testing.T) string {
	t.Helper()

	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "main.tf"), []byte(jobProfileCode), 0o600); err != nil {
		t.Fatalf("write the code: %v", err)
	}

	return dir
}
