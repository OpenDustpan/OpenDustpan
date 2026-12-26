//go:build e2e

package e2e_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/e2e"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// errStrictOpenTofu names the failures of the strict claim step with OpenTofu.
var errStrictOpenTofu = errors.New("the strict claim step with OpenTofu failed")

// Files of the project of the strict claim step. The data source is of the
// built-in provider, so the step reads no registry.
const (
	strictOtherState = `{"version":4,"terraform_version":"1.8.0","serial":1,"lineage":"other",` +
		`"outputs":{"name":{"value":"a","type":"string"}},"resources":[]}`
	strictOpenTofuConfig = mergeBaseConfig + `
data "terraform_remote_state" "other" {
  backend = "local"
  config  = { path = "${path.module}/other.tfstate" }
}
resource "terraform_data" "a" { input = data.terraform_remote_state.other.outputs.name }
output "name" { value = data.terraform_remote_state.other.outputs.name }
`
)

// TestStrictClaimOpenTofu proves the turns of a strict claim with the plan and
// the state of a real OpenTofu run: the claim of a plan that reads a data source
// is refused while another claim is live, a new job applies after that claim
// ended, and the history names the case.
func TestStrictClaimOpenTofu(t *testing.T) {
	t.Parallel()

	cli := installOneVersion(t, e2e.OpenTofu())

	for _, store := range databasesUnderTest(t) {
		t.Run(string(store), func(t *testing.T) {
			t.Parallel()

			env := e2e.NewEnvWithRealTimeSignIn(t.Context(), t, e2e.NoCLI(), store)
			strictClaimOpenTofu(t, env, cli)
		})
	}
}

func strictClaimOpenTofu(t *testing.T, env *e2e.Env, cli e2e.Install) {
	t.Helper()

	ctx := t.Context()
	a, credA := jobTokenOfAJob(t, env)
	storeClaimPlan(ctx, t, a, claimPlanManaged)

	ws := env.WorkspaceIDByName(ctx, t, jobsUnit)
	seedDir := t.TempDir()
	writeFile(t, filepath.Join(seedDir, "main.tf"), mergeBaseConfig)

	if !applyMergeConfig(ctx, env, cli, seedDir) {
		t.Fatal("OpenTofu base apply failed")
	}

	base := publishMerge(t, env, ws, env.TokenA(), mergeStateFile(t, seedDir))
	run := mergeRun{env: env, ws: ws, base: base.id}
	run.register(t, a.job, credA.Token, "terraform_data.b")

	project := t.TempDir()
	writeFile(t, filepath.Join(project, "main.tf"), strictOpenTofuConfig)
	writeFile(t, filepath.Join(project, "other.tfstate"), strictOtherState)
	writeFile(t, filepath.Join(project, "terraform.tfstate"), mergeStateFile(t, seedDir))

	tofu := func(args ...string) string {
		result, err := env.RunAs(ctx, cli, project, nil, args...)
		if err != nil || result.ExitCode != 0 {
			t.Fatalf("tofu %s = %d, %v", args[0], result.ExitCode, err)
		}

		return result.Stdout
	}

	tofu("plan", "-input=false", "-no-color", "-out=saved.tfplan")
	display := tofu("show", "-json", "saved.tfplan")

	b, credB := nextJobToken(ctx, t, env, "builder-2")
	storeClaimPlan(ctx, t, b, display)
	refuseStrictClaim(t, run, b.job, credB.Token)

	// The claim of job A ends with its job. A new job takes the turn.
	a.endsTheSteps(ctx, t, a.launcher.Assignment.Steps)
	wantNoContent(t, "finish the phase of job A", func() (int, []byte) {
		return a.launcher.Post(ctx, t, protocol.PathSessionFinish,
			protocol.Finish{Succeeded: true, Message: "job A changed nothing"})
	})

	c, credC := nextJobToken(ctx, t, env, "builder-3")
	storeClaimPlan(ctx, t, c, display)
	claim := run.register(t, c.job, credC.Token, "terraform_data.a")
	// Only a job that passed the apply decision writes state.
	env.PassApplyOfJob(ctx, t, c.job)

	tofu("apply", "-input=false", "-no-color", "saved.tfplan")

	published := publishMerge(t, env, ws, credC.Token, mergeStateFile(t, project))

	stored := downloadStateVersion(ctx, t, env, published.id)
	for _, part := range []string{`"terraform_remote_state"`, `"base"`, `"outputs"`} {
		if !strings.Contains(stored, part) {
			t.Fatalf("the stored state holds no %s", part)
		}
	}

	if err := checkStrictHistory(t, run, published.id, claim); err != nil {
		t.Fatal(err)
	}
}

// refuseStrictClaim registers the claim of a job and expects the refusal of a
// strict claim, although no accepted claim has the address.
func refuseStrictClaim(t *testing.T, m mergeRun, jobID, token string) {
	t.Helper()

	m.env.APIStepWithHeadersAs(t.Context(), t, token, e2e.APIStepSpec{
		UserAgent: claimsAgent, Name: "strict claim: refuse the claim of a real plan with a data source",
		Method: http.MethodPost, Path: "/runner/v1/workspaces/" + m.ws + "/claims",
		Body: fmt.Sprintf(`{"base":%q,"jobID":%q,"addresses":["terraform_data.a"]}`, m.base, jobID),
		Want: http.StatusConflict, Scheme: "",
		Check: func(body string) error {
			// The proof read the plan, so the case is not data-source-unproven.
			if !strings.Contains(body, protocol.ErrorClaimOverlap) || !strings.Contains(body, `case data-source"`) {
				return fmt.Errorf("%w: the refusal names no data source: %s", errStrictOpenTofu, body)
			}

			return nil
		},
	}, map[string]string{"Dustpan-Release": claimsRelease, "Content-Type": "application/json"})
}

// checkStrictHistory checks that the history names the case on the version of
// the claim, and no case on the version before it.
func checkStrictHistory(t *testing.T, m mergeRun, version, claim string) error {
	t.Helper()

	path := mergeGuidePath(t, "/api/dustpan/v1/namespaces/", "ws-example", m.ws)

	status, body, err := m.env.TFEStatusA(t.Context(), http.MethodGet, path, "")
	if err != nil {
		return fmt.Errorf("read the history: %w", err)
	}

	if status != http.StatusOK {
		return fmt.Errorf("%w: history = %d", errStrictOpenTofu, status)
	}

	type item struct {
		ID         string `json:"id"`
		Claim      string `json:"claim"`
		StrictCase string `json:"strictCase"`
	}

	type unit struct {
		Versions []item `json:"versions"`
	}

	var doc struct {
		Units []unit `json:"units"`
	}

	if err = json.Unmarshal([]byte(body), &doc); err != nil {
		return fmt.Errorf("%w: decode the history: %w", errStrictOpenTofu, err)
	}

	if len(doc.Units) != 1 || len(doc.Units[0].Versions) != 2 {
		return fmt.Errorf("%w: want two versions in the history", errStrictOpenTofu)
	}

	newest, first := doc.Units[0].Versions[0], doc.Units[0].Versions[1]
	if newest != (item{ID: version, Claim: claim, StrictCase: "data-source"}) || first.StrictCase != "" {
		return fmt.Errorf(
			"%w: history %+v names no case on version %s",
			errStrictOpenTofu,
			doc.Units[0].Versions,
			version,
		)
	}

	return nil
}
