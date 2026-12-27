//go:build e2e

package e2e_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/e2e"
)

const (
	// featureCLI knows the replaceWith option, and oldFeatureCLI does not.
	featureCLI    = "3.262.0"
	oldFeatureCLI = "3.200.0"
	// replaceWith is the feature that the program of the step uses.
	replaceWith = "replaceWith"
)

// qualifiedStack is the full name of the stack of the step.
const qualifiedStack = e2e.Namespace + "/" + e2e.Project + "/" + stackName

// errFeatureNotNamed reports a refusal that does not name the feature.
var errFeatureNotNamed = errors.New("the output does not name the feature")

// featureProgram is the default program with two stashed values. The engine
// replaces the second value together with the first one. That option is a
// feature that a CLI must know to read the state. Each resource waits for the
// one before it, so that each run gives the same order.
const featureProgram = "name: " + e2e.Project + "\nruntime: yaml\n" +
	"resources:\n" +
	"  ref:\n" +
	"    type: pulumi:pulumi:StackReference\n" +
	"    properties:\n" +
	"      name: " + e2e.Namespace + "/" + e2e.Project + "/other\n" +
	"  first:\n" +
	"    type: pulumi:index:Stash\n" +
	"    properties:\n" +
	"      input: one\n" +
	"    options:\n" +
	"      dependsOn:\n" +
	"        - ${ref}\n" +
	"  second:\n" +
	"    type: pulumi:index:Stash\n" +
	"    properties:\n" +
	"      input: two\n" +
	"    options:\n" +
	"      replaceWith:\n" +
	"        - ${first}\n" +
	"      dependsOn:\n" +
	"        - ${first}\n"

// TestPulumiFeaturesOfAStack proves what a team with two CLI versions gets. A
// stack with no such feature stays readable for each CLI of the matrix. When
// the program uses a feature, the state names it, with journaling on and off,
// and a CLI that does not know the feature refuses the stack and changes
// nothing.
func TestPulumiFeaturesOfAStack(t *testing.T) {
	t.Parallel()

	fetcher := sharedFetcher(t)

	databases, err := e2e.Databases()
	if err != nil {
		t.Fatalf("stores: %v", err)
	}

	installCtx, cancel := context.WithTimeout(t.Context(), installLimit)
	t.Cleanup(cancel)

	named := installBackupCLIs(installCtx, t, fetcher, e2e.Pulumi(), []string{featureCLI, oldFeatureCLI})
	matrix := installBackupCLIs(installCtx, t, fetcher, e2e.Pulumi(), e2e.Pulumi().Versions())

	for _, db := range databases {
		t.Run(string(db), func(t *testing.T) {
			t.Parallel()
			runPulumiFeatures(t, featureRun{cli: named[0], old: named[1], matrix: matrix, store: db})
		})
	}
}

// featureRun is one run of the step on one store.
type featureRun struct {
	cli    e2e.Install
	old    e2e.Install
	store  e2e.Store
	matrix []e2e.Install
}

// runPulumiFeatures runs the step on one store.
func runPulumiFeatures(t *testing.T, run featureRun) {
	t.Helper()

	if run.store == e2e.StorePostgres && e2e.PostgresURL() == "" {
		t.Skip("set DUSTPAN_TEST_POSTGRES_URL to run the PostgreSQL suite")
	}

	ctx := t.Context()
	on := e2e.NewEnv(ctx, t, run.cli, run.store)
	off := e2e.NewEnvWithJournalingOff(ctx, t, run.cli, run.store)

	checkStateFormat(t, pairedUp(ctx, t, on), 3)
	checkStateFormat(t, pairedUp(ctx, t, off), 3)

	// Each CLI of the harness has its own home directory, so each one signs in
	// and names the stack.
	for _, cli := range run.matrix {
		on.SetCLI(cli)
		on.Step(ctx, t, step("login by "+cli.Label, contains(on.URL), "login"))
		on.Step(ctx, t, step("stack export without a feature by "+cli.Label, nil,
			"stack", "export", "--stack", qualifiedStack))
	}

	on.SetCLI(run.cli)

	journaled, saved := upWithFeature(ctx, t, on), upWithFeature(ctx, t, off)
	if got, want := featureExport(t, journaled), featureExport(t, saved); got != want {
		t.Errorf("the export with journaling on differs from the one with it off:\non=%s\noff=%s",
			clipCanonical(got), clipCanonical(want))
	}

	for _, env := range []*e2e.Env{on, off} {
		checkOldCLIRefuses(ctx, t, env, run)
	}

	checkImportKeepsFeature(ctx, t, on, journaled)
	checkOlderSaveGetsFeature(ctx, t, on, journaled)
	checkRestoreKeepsFeature(ctx, t, on, run)
}

// featureExport returns the canonical export with the random ID of each stashed
// value replaced, because the two runs never have the same one.
func featureExport(t *testing.T, exported string) string {
	t.Helper()

	return providerIDPattern.ReplaceAllString(canonicalExport(t, exported), "random-id")
}

// checkStateFormat fails when exported does not name version and features.
func checkStateFormat(t *testing.T, exported string, version int, features ...string) {
	t.Helper()

	var got struct {
		Features []string `json:"features"`
		Version  int      `json:"version"`
	}

	if err := json.Unmarshal([]byte(exported), &got); err != nil {
		t.Fatalf("decode the stack export: %v", err)
	}

	if got.Version != version || !slices.Equal(got.Features, features) {
		t.Fatalf("the export has version %d with features %q, want %d with %q",
			got.Version, got.Features, version, features)
	}
}

// upWithFeature runs the program with the feature and returns the export.
func upWithFeature(ctx context.Context, t *testing.T, env *e2e.Env) string {
	t.Helper()

	env.WritePulumiProject(t, featureProgram)
	env.Step(ctx, t, step("up with a feature", nil, "up", "--yes", "--non-interactive"))

	exported := env.Step(ctx, t, step("stack export with a feature", nil, "stack", "export")).Stdout
	checkStateFormat(t, exported, 4, replaceWith)

	return exported
}

// checkOldCLIRefuses proves that a CLI that does not know the feature refuses
// the stack, names the feature, and leaves the state as it was.
func checkOldCLIRefuses(ctx context.Context, t *testing.T, env *e2e.Env, run featureRun) {
	t.Helper()

	before := env.Step(ctx, t, step("stack export before the old CLI", nil, "stack", "export")).Stdout

	env.SetCLI(run.old)
	env.Step(ctx, t, step("login by the old CLI", contains(env.URL), "login"))

	for _, refusal := range []struct {
		command string
		text    string
	}{
		{command: "up", text: "uses features that are not supported by this version of the Pulumi CLI"},
		{command: "destroy", text: "needs support for the following features"},
	} {
		refused := step(refusal.command+" by a CLI that does not know the feature", func(res e2e.Result) error {
			out := res.Stdout + res.Stderr
			if !strings.Contains(out, refusal.text) || !strings.Contains(out, replaceWith) {
				return fmt.Errorf("%w: %s", errFeatureNotNamed, out)
			}

			return nil
		}, refusal.command, "--yes", "--non-interactive", "--stack", qualifiedStack)
		refused.Fail = true
		env.Step(ctx, t, refused)
	}

	env.SetCLI(run.cli)

	after := env.Step(ctx, t, step("stack export after the old CLI", nil, "stack", "export")).Stdout
	if after != before {
		t.Fatalf("the state changed after a refused update:\nbefore=%s\nafter=%s",
			clipCanonical(before), clipCanonical(after))
	}
}

// checkImportKeepsFeature proves that an export and an import keep the feature.
func checkImportKeepsFeature(ctx context.Context, t *testing.T, env *e2e.Env, exported string) {
	t.Helper()

	imported := step("stack import with a feature", nil, "stack", "import")
	imported.Stdin = exported
	env.Step(ctx, t, imported)

	checkStateFormat(t, env.Step(ctx, t, step("stack export after the import", nil, "stack", "export")).Stdout,
		4, replaceWith)
}

// checkOlderSaveGetsFeature proves the move of a state that a server saved
// before it kept features: version 3 with no list. The CLI reads it, and the
// next update names the feature.
func checkOlderSaveGetsFeature(ctx context.Context, t *testing.T, env *e2e.Env, exported string) {
	t.Helper()

	var state struct {
		Deployment json.RawMessage `json:"deployment"`
	}

	if err := json.Unmarshal([]byte(exported), &state); err != nil {
		t.Fatalf("decode the stack export: %v", err)
	}

	path := fmt.Sprintf("/api/stacks/%s/%s/%s/import", e2e.Namespace, e2e.Project, stackName)

	status, body, err := env.APIStatus(ctx, "POST", path, `{"version":3,"deployment":`+string(state.Deployment)+`}`)
	if err != nil || status != 200 {
		t.Fatalf("import the older save: status %d, %v: %s", status, err, body)
	}

	env.Step(ctx, t, step("up on an older save", nil, "up", "--yes", "--non-interactive", "--expect-no-changes"))
	checkStateFormat(t, env.Step(ctx, t, step("stack export of an older save", nil, "stack", "export")).Stdout,
		4, replaceWith)
}

// checkRestoreKeepsFeature proves that a backup restores the feature. The
// backup needs the server binary.
func checkRestoreKeepsFeature(ctx context.Context, t *testing.T, source *e2e.Env, run featureRun) {
	t.Helper()

	if !e2e.UseBinaryServer() {
		return
	}

	id := runBackupCommand(ctx, t, source)
	dest := e2e.NewEnv(ctx, t, run.cli, run.store)
	copyBackupTree(t, source.BackupTargetDir(t), dest.BackupTargetDir(t))
	runRestoreCommand(ctx, t, dest, id)

	dest.Step(ctx, t, step("login", contains(dest.URL), "login"))

	restored := dest.Step(
		ctx,
		t,
		step("stack export after the restore", nil, "stack", "export", "--stack", qualifiedStack),
	)
	checkStateFormat(t, restored.Stdout, 4, replaceWith)
}
