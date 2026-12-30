//go:build e2e

package e2e_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/e2e"
)

// Configurations of the snapshot step. The change replaces terraform_data.a.
// OpenTofu stores a snapshot when a resource ends more than 20 seconds after the
// first one, so a provisioner keeps the replacement open for longer than that.
const (
	snapshotSlow = `provisioner "local-exec" {
    when    = destroy
    command = "sleep 24"
  }`
	snapshotEarly = `
resource "terraform_data" "b" {}
`
	// snapshotDependent ends after the new object of terraform_data.a exists and
	// before OpenTofu destroys the old one.
	snapshotDependent = `
resource "terraform_data" "c" {
  input = terraform_data.a.id
  provisioner "local-exec" { command = "sleep 24" }
}
`
)

// snapshotCase is a replacement that OpenTofu stores in more than one upload.
type snapshotCase struct {
	name string
	// lifecycle is the lifecycle block of terraform_data.a.
	lifecycle string
	// more holds the resources that the change adds.
	more string
}

func snapshotCases() []snapshotCase {
	return []snapshotCase{
		{name: "replace", lifecycle: "", more: snapshotEarly},
		{
			name:      "create before destroy",
			lifecycle: "lifecycle { create_before_destroy = true }",
			more:      snapshotEarly + snapshotDependent,
		},
	}
}

// TestClaimSnapshotsOpenTofu applies a slow replacement with a real OpenTofu and the
// token of a job that holds a claim. OpenTofu uploads the state more than once and
// changes the replaced instance in more than one upload. The server must accept
// each upload, so that the stored state names the new resource.
func TestClaimSnapshotsOpenTofu(t *testing.T) {
	t.Parallel()

	cli := installOneVersion(t, e2e.OpenTofu())

	for _, store := range databasesUnderTest(t) {
		for _, tc := range snapshotCases() {
			t.Run(string(store)+"/"+tc.name, func(t *testing.T) {
				t.Parallel()

				env := e2e.NewEnvWithRealTimeSignIn(t.Context(), t, e2e.NoCLI(), store)
				claimSnapshots(t, env, cli, tc)
			})
		}
	}
}

func claimSnapshots(t *testing.T, env *e2e.Env, cli e2e.Install, tc snapshotCase) {
	t.Helper()

	ctx := t.Context()
	job, cred := jobTokenOfAJob(t, env)
	storeClaimPlan(ctx, t, job, claimPlanManaged)

	ws := env.WorkspaceIDByName(ctx, t, jobsUnit)
	p := memberProject{t: t, env: env, cli: cli, dir: t.TempDir()}

	apply := []string{"apply", "-auto-approve", "-input=false", "-no-color"}

	useSnapshotConfig(p, env.TokenA(), snapshotResource(tc, "1"))
	p.run(0, apply...)

	base := currentVersion(t, env, ws)
	// A plan-only job cannot register a claim. Keep the job in its plan
	// phase until the claim names the stored plan.
	env.AddApplyPhaseToJob(ctx, t, job.job)
	mergeRun{env: env, ws: ws, base: base}.register(t, job.job, cred.Token,
		"terraform_data.a", "terraform_data.b", "terraform_data.c")
	// Only a job that passed the apply decision writes state.
	env.PassApplyOfJob(ctx, t, job.job)

	readOrganizationAsUser(env)

	before := len(env.Recorder.Entries())

	changed := snapshotResource(tc, "2") + tc.more
	useSnapshotConfig(p, cred.Token, changed)
	p.run(0, apply...)

	uploads := snapshotUploads(env.Recorder.Entries()[before:])
	if len(uploads) < 2 || slices.ContainsFunc(uploads, func(status int) bool { return status != http.StatusOK }) {
		t.Fatalf("statuses of the state uploads = %v, want two or more of 200", uploads)
	}

	if _, err := os.Stat(filepath.Join(p.dir, "errored.tfstate")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("errored.tfstate exists after the apply: %v", err)
	}

	stored := downloadStateVersion(ctx, t, env, currentVersion(t, env, ws))
	if got := memberStatuses(t, stored); !slices.Equal(got, []string{""}) {
		t.Fatalf("objects of terraform_data.a in the stored state = %q, want one current object", got)
	}

	// The stored state agrees with the resources, so OpenTofu finds no change. A
	// person reads it, because the job reads the base of its claim.
	useSnapshotConfig(p, env.TokenA(), changed)
	p.run(0, "plan", "-detailed-exitcode", "-input=false", "-no-color", "-lock=false")
}

// readOrganizationAsUser sends the reads of the organization with the access token of
// a person. OpenTofu reads its entitlements before each command, and a job token
// reaches only the workspace of its job. All requests for the workspace keep the job
// token.
func readOrganizationAsUser(env *e2e.Env) {
	prefix := "/api/v2/organizations/" + e2e.Namespace + "/"

	env.Recorder.BeforeRequest(func(r *http.Request) {
		if strings.HasPrefix(r.URL.Path, prefix) && !strings.Contains(r.URL.Path, "/workspaces/") &&
			r.Header.Get("Authorization") != "" {
			r.Header.Set("Authorization", "Bearer "+env.TokenA())
		}
	})
}

func snapshotResource(tc snapshotCase, trigger string) string {
	return fmt.Sprintf("resource \"terraform_data\" \"a\" {\n  triggers_replace = %q\n  %s\n  %s\n}\n",
		trigger, tc.lifecycle, snapshotSlow)
}

// useSnapshotConfig writes the configuration of the resources and prepares OpenTofu
// to use the workspace of the job with the token.
func useSnapshotConfig(p memberProject, token, resources string) {
	p.t.Helper()

	backend := fmt.Sprintf(`terraform {
  backend "remote" {
    hostname     = %q
    organization = %q
    token        = %q
    workspaces { name = %q }
  }
}
`, strings.TrimPrefix(p.env.URL, "https://"), e2e.Namespace, token, jobsUnit)

	writeFile(p.t, filepath.Join(p.dir, "main.tf"), backend+resources)
	p.run(0, "init", "-reconfigure", "-input=false", "-no-color")
}

// currentVersion returns the ID of the current state version of the workspace.
func currentVersion(t *testing.T, env *e2e.Env, ws string) string {
	t.Helper()

	status, body, err := env.TFEStatusA(
		t.Context(), http.MethodGet, "/api/v2/workspaces/"+ws+"/current-state-version", "",
	)
	if err != nil || status != http.StatusOK {
		t.Fatalf("read the current state version = %d, %v", status, err)
	}

	type resource struct {
		ID string `json:"id"`
	}

	var doc struct {
		Data resource `json:"data"`
	}

	if err = json.Unmarshal([]byte(body), &doc); err != nil {
		t.Fatalf("decode the current state version: %v", err)
	}

	return doc.Data.ID
}

// snapshotUploads returns the status of each upload of a state document.
func snapshotUploads(entries []e2e.Entry) []int {
	var out []int

	for i := range entries {
		e := &entries[i]
		if e.Method == http.MethodPut && strings.Contains(e.Path, "/state-uploads/") &&
			!strings.Contains(e.Path, "json-state") {
			out = append(out, e.Status)
		}
	}

	return out
}
