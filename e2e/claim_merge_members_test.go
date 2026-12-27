//go:build e2e

package e2e_test

import (
	"encoding/json"
	"path/filepath"
	"slices"
	"testing"

	"opendustpan.org/opendustpan/e2e"
)

// Configurations of the step. A changed trigger replaces terraform_data.a, and
// OpenTofu creates the new object first. In the second configuration, the
// resource gate reads a file whose name has the ID of the new object, so OpenTofu
// can read it only during the apply. The file is missing. OpenTofu stops there,
// does not destroy the old object and keeps it in the state as a deposed one. A
// precondition would also stop the apply, but it writes a top-level member of the
// state, which needs the whole workspace lock.
const (
	memberConfig = mergeBaseConfig + `
resource "terraform_data" "a" {
  input            = "a"
  triggers_replace = "1"
  lifecycle { create_before_destroy = true }
}
`
	memberReplaceConfig = mergeBaseConfig + `
resource "terraform_data" "a" {
  input            = "a"
  triggers_replace = "2"
  lifecycle { create_before_destroy = true }
}
resource "terraform_data" "gate" {
  input = file("${path.module}/missing-${terraform_data.a.id}")
}
`
)

// memberCase is one change of terraform_data.a that a merge can lose.
type memberCase struct {
	name string
	// seed and change run in the project before and after the base upload.
	seed, change func(p memberProject)
	// want holds the status of each object of terraform_data.a after the change,
	// the current object first, and "deposed" for a deposed object.
	want []string
}

// memberProject is the OpenTofu project of one case.
type memberProject struct {
	t   *testing.T
	env *e2e.Env
	cli e2e.Install
	dir string
}

// run runs OpenTofu in the project and expects the exit code.
func (p memberProject) run(code int, args ...string) {
	p.t.Helper()

	result, err := p.env.RunAs(p.t.Context(), p.cli, p.dir, nil, args...)
	if err != nil || result.ExitCode != code {
		p.t.Fatalf("tofu %s = %d, %v, want %d", args[0], result.ExitCode, err, code)
	}
}

func memberCases() []memberCase {
	nothing := func(memberProject) {}
	taint := func(p memberProject) { p.run(0, "taint", "-no-color", "terraform_data.a") }

	return []memberCase{
		{name: "taint", seed: nothing, change: taint, want: []string{"tainted"}},
		{
			name: "untaint", seed: taint, want: []string{""},
			change: func(p memberProject) { p.run(0, "untaint", "-no-color", "terraform_data.a") },
		},
		{
			name: "deposed", seed: nothing, want: []string{"", "deposed"},
			change: func(p memberProject) {
				writeFile(p.t, filepath.Join(p.dir, "main.tf"), memberReplaceConfig)
				p.run(1, "apply", "-auto-approve", "-input=false", "-no-color")
			},
		},
	}
}

// TestClaimMergeKeepsInstanceMembersOpenTofu proves with the state files of real
// OpenTofu runs that the merge under a claim keeps a new taint, removes an old
// one, and keeps the deposed object of an apply that stopped before its destroy.
func TestClaimMergeKeepsInstanceMembersOpenTofu(t *testing.T) {
	t.Parallel()

	cli := installOneVersion(t, e2e.OpenTofu())

	for _, store := range databasesUnderTest(t) {
		for _, tc := range memberCases() {
			t.Run(string(store)+"/"+tc.name, func(t *testing.T) {
				t.Parallel()

				env := e2e.NewEnvWithRealTimeSignIn(t.Context(), t, e2e.NoCLI(), store)
				mergeInstanceMembers(t, env, cli, tc)
			})
		}
	}
}

func mergeInstanceMembers(t *testing.T, env *e2e.Env, cli e2e.Install, tc memberCase) {
	t.Helper()

	ctx := t.Context()
	p := memberProject{t: t, env: env, cli: cli, dir: t.TempDir()}
	writeFile(t, filepath.Join(p.dir, "main.tf"), memberConfig)
	p.run(0, "apply", "-auto-approve", "-input=false", "-no-color")
	tc.seed(p)

	job, cred := jobTokenOfAJob(t, env)
	storeClaimPlan(ctx, t, job, claimPlanManaged)
	ws := env.WorkspaceIDByName(ctx, t, jobsUnit)
	base := publishMerge(t, env, ws, env.TokenA(), mergeStateFile(t, p.dir))
	// Only a job that applies registers a claim.
	env.AddApplyPhaseToJob(ctx, t, job.job)
	mergeRun{env: env, ws: ws, base: base.id}.register(t, job.job, cred.Token, "terraform_data.a")
	// Only a job that passed the apply decision writes state.
	env.PassApplyOfJob(ctx, t, job.job)

	tc.change(p)

	local := mergeStateFile(t, p.dir)
	if got := memberStatuses(t, local); !slices.Equal(got, tc.want) {
		t.Fatalf("objects in the state of OpenTofu = %q, want %q", got, tc.want)
	}

	stored := publishMerge(t, env, ws, cred.Token, local)
	if got := memberStatuses(t, downloadStateVersion(ctx, t, env, stored.id)); !slices.Equal(got, tc.want) {
		t.Fatalf("objects in the merged state = %q, want %q", got, tc.want)
	}
}

// memberInstance is the part of an instance object that the step reads.
type memberInstance struct {
	Status  string `json:"status"`
	Deposed string `json:"deposed"`
}

// memberStatuses returns the status of each object of terraform_data.a in a
// state, the current object first, and "deposed" for a deposed object.
func memberStatuses(t *testing.T, body string) []string {
	t.Helper()

	type resource struct {
		Name      string           `json:"name"`
		Instances []memberInstance `json:"instances"`
	}

	var state struct {
		Resources []resource `json:"resources"`
	}

	if err := json.Unmarshal([]byte(body), &state); err != nil {
		t.Fatal("decode the OpenTofu state")
	}

	var out []string

	for _, r := range state.Resources {
		if r.Name != "a" {
			continue
		}

		for _, object := range r.Instances {
			if object.Deposed != "" {
				object.Status = "deposed"
			}

			out = append(out, object.Status)
		}
	}

	slices.Sort(out)

	return out
}
