//go:build e2e

package e2e_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/e2e"
)

const (
	removalStack    = refusalNamespace + "/web/prod"
	hiddenWorkspace = "hidden-canary"
)

// TestPulumiStackRemoveWithHiddenFollower uses one pinned CLI. TestCLIs owns
// the report for that version and store.
func TestPulumiStackRemoveWithHiddenFollower(t *testing.T) {
	t.Parallel()
	cli := installOneVersion(t, e2e.Pulumi())
	for _, store := range databasesUnderTest(t) {
		t.Run(string(store), func(t *testing.T) {
			t.Parallel()
			skipWithoutStore(t, store)
			checkStackRemoval(t, cli, store)
		})
	}
}

// TestPulumiStackRemoveWithReadableFollower checks that the CLI prints the name
// of a follower that the person can read.
func TestPulumiStackRemoveWithReadableFollower(t *testing.T) {
	t.Parallel()
	cli := installOneVersion(t, e2e.Pulumi())
	for _, store := range databasesUnderTest(t) {
		t.Run(string(store), func(t *testing.T) {
			t.Parallel()
			skipWithoutStore(t, store)
			env, admin := newRemovalStack(t, cli, store)
			original := removalStackID(t, env)
			declareHiddenFollower(t, env, admin)
			res := runRefusalCLI(t, env, cli, admin, "stack", "rm", "--yes", "--stack", removalStack)
			const want = removalMessage + " Readable dependents: " + hiddenWorkspace + "."
			if res.ExitCode == 0 || !strings.Contains(res.Stdout+res.Stderr, want) {
				t.Errorf("stack rm exited with %d, want a refusal that prints %q", res.ExitCode, want)
			}
			if removalStackID(t, env) != original {
				t.Fatal("stack ID changed after refusal")
			}
		})
	}
}

func newRemovalStack(t *testing.T, cli e2e.Install, store e2e.Store) (*e2e.Env, *refusalPerson) {
	t.Helper()
	ctx := t.Context()
	env := e2e.NewEnvWithSignIn(ctx, t, cli, store)
	env.CreateNamespace(ctx, t, refusalNamespace)
	admin := issueRefusalPerson(ctx, t, env, "ann", "admin")
	env.WritePulumiProject(t, refusedProgram)
	if res := runRefusalCLI(t, env, cli, admin, "stack", "init", refusalNamespace+"/prod"); res.ExitCode != 0 {
		t.Fatalf("stack init exited with %d", res.ExitCode)
	}
	return env, admin
}

func hideRemovalFollower(t *testing.T, env *e2e.Env, admin *refusalPerson) (e2ePrincipalToken, []string, func()) {
	t.Helper()
	ctx := t.Context()
	manager := newTriggerPerson(ctx, t, env, "bo", "")
	principalCall(ctx, t, env, principalStep{
		http.MethodPost,
		"/api/server/namespaces/" + refusalNamespace + "/unit-grants?" + unitGrantQuery("pulumi:"+removalStack),
		`{"subject":"principal:` + manager.principal.ID + `","role":"maintainer"}`,
		http.StatusCreated,
	}, nil)
	hidden, removeTrigger := declareHiddenFollower(t, env, admin)
	status, _, err := env.ServerAPIStatusAs(ctx, manager.token.Secret, http.MethodGet,
		"/api/v2/organizations/"+refusalNamespace+"/workspaces/"+hiddenWorkspace, "")
	if err != nil || status != http.StatusNotFound {
		t.Errorf("expected a hidden workspace, status %d", status)
	}

	return manager, hidden, removeTrigger
}

func checkStackRemoval(t *testing.T, cli e2e.Install, store e2e.Store) {
	t.Helper()
	ctx := t.Context()
	env, admin := newRemovalStack(t, cli, store)
	original := removalStackID(t, env)
	manager, hidden, removeTrigger := hideRemovalFollower(t, env, admin)
	remove := func() e2e.Result {
		t.Helper()
		res, runErr := env.RunAs(
			ctx,
			cli,
			env.ProjectDir(),
			[]string{"PULUMI_ACCESS_TOKEN=" + manager.token.Secret},
			"stack",
			"rm",
			"--yes",
			"--stack",
			removalStack,
		)
		if runErr != nil {
			t.Fatal("cannot run stack rm")
		}
		return res
	}
	start := len(env.Recorder.Entries())
	res := remove()
	checkRemovalResponse(t, env.Recorder.Entries()[start:], hidden)
	checkRemovalOutput(t, res, hidden)
	if strings.Contains(strings.ToLower(res.Stdout+res.Stderr), "resources") {
		t.Error("stack rm reported resources on an empty stack")
	}
	checkRemovalAudit(t, env)
	if removalStackID(t, env) != original {
		t.Fatal("stack ID changed after refusal")
	}

	removeTrigger()
	if retry := remove(); retry.ExitCode != 0 {
		t.Fatalf("stack rm after trigger removal exited with %d", retry.ExitCode)
	}
	_, status, err := env.StackID(ctx, refusalNamespace, "web", "prod")
	if err != nil || status != http.StatusNotFound {
		t.Fatalf("expected no stack after removal, status %d", status)
	}
}

func removalStackID(t *testing.T, env *e2e.Env) string {
	t.Helper()
	id, status, err := env.StackID(t.Context(), refusalNamespace, "web", "prod")
	if err != nil || status != http.StatusOK || id == "" {
		t.Fatalf("cannot read the stack ID, status %d", status)
	}
	return id
}

func declareHiddenFollower(t *testing.T, env *e2e.Env, admin *refusalPerson) ([]string, func()) {
	t.Helper()
	ctx := t.Context()
	var fx triggersFixture
	fx.env = env
	fx.createJobsPool(ctx, t)
	step := func(name, method, path, body string, want int, check func(string) error) {
		t.Helper()
		env.APIStep(ctx, t, admin.token.Secret, e2e.APIStepSpec{
			UserAgent: triggersAgent,
			Scheme:    "",
			Name:      name,
			Method:    method,
			Path:      path,
			Body:      body,
			Want:      want,
			Check:     check,
		})
	}
	var workspace string
	step(
		"create the follower",
		http.MethodPost,
		"/api/v2/organizations/"+refusalNamespace+"/workspaces",
		`{"data":{"type":"workspaces","attributes":{"name":"`+hiddenWorkspace+`"}}}`,
		http.StatusCreated,
		workspaceID(&workspace),
	)
	follower := unitIDOf(ctx, t, env, admin.token.Secret, hiddenWorkspace)
	source := unitIDOf(ctx, t, env, admin.token.Secret, "web/prod")
	path := fx.triggers(follower)
	var saved triggerDoc
	step(
		"follow the stack",
		http.MethodPost,
		path,
		`{"kind":"follows","source":{"id":"`+source+`"}}`,
		http.StatusCreated,
		decodeTrigger(&saved),
	)
	return []string{hiddenWorkspace, workspace, follower, saved.ID}, func() {
		t.Helper()
		step("remove the trigger", http.MethodDelete, path+"/"+saved.ID, "", http.StatusNoContent, nil)
	}
}

const removalMessage = "Dependent stacks and workspaces: 1. To delete this stack, use pulumi stack rm --force."

func checkRemovalResponse(t *testing.T, entries []e2e.Entry, hidden []string) {
	t.Helper()
	const want = `{"message":"` + removalMessage + `","code":409,"errorCode":"trigger.dependents"}`
	attempts := 0
	for i := range entries {
		entry := &entries[i]
		checkResponseHides(t, entry, hidden)
		if entry.Method == http.MethodDelete && entry.Path == "/api/stacks/"+removalStack {
			attempts++
			if entry.Status != http.StatusConflict || strings.TrimSpace(entry.ResponseBody) != want {
				t.Fatalf("unexpected stack delete response, status %d", entry.Status)
			}
		}
	}
	if attempts != 1 {
		t.Fatalf("got %d stack delete requests, want 1", attempts)
	}
}

// checkResponseHides checks one response that the server sent during the
// removal. The CLI does not print each response, so the output check alone
// cannot find a disclosure. A cut body cannot be checked in full, so it fails.
func checkResponseHides(t *testing.T, entry *e2e.Entry, hidden []string) {
	t.Helper()
	if entry.ResponseCut {
		t.Errorf("a %s %s response is longer than the recorder keeps", entry.Method, entry.Path)
	}
	for _, value := range hidden {
		if strings.Contains(entry.ResponseBody, value) {
			t.Errorf("a %s %s response disclosed the follower or trigger", entry.Method, entry.Path)
		}
	}
}

func checkRemovalOutput(t *testing.T, res e2e.Result, hidden []string) {
	t.Helper()
	output := res.Stdout + res.Stderr
	if res.ExitCode == 0 || !strings.Contains(output, removalMessage) {
		t.Error("expected stack removal to fail with the count and force hint")
	}
	for _, value := range hidden {
		if strings.Contains(output, value) {
			t.Error("stack removal disclosed the follower or trigger")
		}
	}
}

func checkRemovalAudit(t *testing.T, env *e2e.Env) {
	t.Helper()
	count := 0
	entries := readAuditEntries(t.Context(), t, env, refusalNamespace)
	for i := range entries {
		entry := &entries[i]
		if entry.Subject != e2e.SignInSubject("bo@example.com") || entry.Action != "unit:manage" {
			continue
		}
		count++
		if entry.Object != "pulumi:"+removalStack || entry.Kind != "change" || entry.Outcome != "denied" ||
			entry.Reason != "trigger.dependents on DELETE /api/stacks/{namespace}/{project}/{stack}" {
			t.Error("unexpected stack removal audit entry")
		}
	}
	if count != 1 {
		t.Fatalf("got %d stack management entries, want 1", count)
	}
}

func TestPulumiDestroyRemoveWithHiddenFollower(t *testing.T) {
	t.Parallel()
	cli := installOneVersion(t, e2e.Pulumi())
	for _, store := range databasesUnderTest(t) {
		t.Run(string(store), func(t *testing.T) {
			t.Parallel()
			skipWithoutStore(t, store)
			checkDestroyRemoval(t, cli, store)
		})
	}
}

func checkDestroyRemoval(t *testing.T, cli e2e.Install, store e2e.Store) {
	t.Helper()
	env, admin := newRemovalStack(t, cli, store)
	original := removalStackID(t, env)
	// The built-in provider deletes this reference without a cloud account.
	// Keep the checkpoint small so the recorder can check each full export.
	const provider = "urn:pulumi:prod::web::pulumi:providers:pulumi::default"
	const deployment = `{"version":3,"deployment":{"manifest":{},"resources":[` +
		`{"urn":"` + provider + `","type":"pulumi:providers:pulumi","custom":true,"id":"provider"},` +
		`{"urn":"urn:pulumi:prod::web::pulumi:pulumi:StackReference::ref","type":"pulumi:pulumi:StackReference",` +
		`"provider":"` + provider + `::provider","custom":true,"id":"refuse/web/other","inputs":{"name":"refuse/web/other"}}]}}`
	file := writeImportFile(t, deployment)
	imported := runRefusalCLI(t, env, cli, admin, "stack", "import", "--stack", removalStack, "--file", file)
	if imported.ExitCode != 0 {
		t.Fatalf("stack import exited with %d", imported.ExitCode)
	}
	before := removalResources(t, env, cli, admin)
	if len(before) != 2 || before[1]["type"] != "pulumi:pulumi:StackReference" {
		t.Fatal("missing managed stack reference before destroy")
	}
	custom, ok := before[1]["custom"].(bool)
	if !ok || !custom {
		t.Fatal("stack reference is not a custom resource")
	}
	manager, hidden, _ := hideRemovalFollower(t, env, admin)
	start := len(env.Recorder.Entries())
	res, err := env.RunAs(t.Context(), cli, env.ProjectDir(), []string{"PULUMI_ACCESS_TOKEN=" + manager.token.Secret},
		"destroy", "--remove", "--stack", removalStack, "--yes", "--non-interactive", "--skip-preview")
	if err != nil {
		t.Fatal("cannot run destroy --remove")
	}
	entries := env.Recorder.Entries()[start:]
	checkRemovalResponse(t, entries, hidden)
	checkDestroyOrder(t, entries)
	if strings.Contains(res.Stdout+res.Stderr, "Stack still contains resources") {
		t.Error("destroy --remove reported that resources remain")
	}
	checkRemovalOutput(t, res, hidden)
	checkRemovalAudit(t, env)
	if removalStackID(t, env) != original {
		t.Fatal("stack ID changed after refusal")
	}
	if len(removalResources(t, env, cli, admin)) != 0 {
		t.Error("resources remain after destroy")
	}
}

func removalResources(t *testing.T, env *e2e.Env, cli e2e.Install, admin *refusalPerson) []exportResource {
	t.Helper()
	res := runRefusalCLI(t, env, cli, admin, "stack", "export", "--stack", removalStack)
	if res.ExitCode != 0 {
		t.Fatalf("stack export exited with %d", res.ExitCode)
	}
	var doc struct {
		Deployment *exportDeployment `json:"deployment"`
	}
	if json.Unmarshal([]byte(res.Stdout), &doc) != nil || doc.Deployment == nil {
		t.Fatal("invalid stack export")
	}
	return doc.Deployment.Resources
}

func checkDestroyOrder(t *testing.T, entries []e2e.Entry) {
	t.Helper()
	const path = "/api/stacks/" + removalStack
	var completionPath string
	complete := false
	for i := range entries {
		entry := &entries[i]
		switch {
		case entry.Method == http.MethodPost && entry.Path == path+"/destroy":
			completionPath = path + "/update/" + destroyUpdateID(t, entry) + "/complete"
			complete = false
		case entry.Method == http.MethodPost && entry.Path == completionPath:
			complete = entry.Status == http.StatusOK && strings.TrimSpace(entry.RequestBody) == `{"status":"succeeded"}`
		case entry.Method == http.MethodDelete && entry.Path == path:
			if !complete || entry.Query != "force=false" {
				t.Fatal("expected a successful destroy before DELETE without force")
			}
		default:
			continue
		}
	}
}

func destroyUpdateID(t *testing.T, entry *e2e.Entry) string {
	t.Helper()
	var destroy struct {
		ID string `json:"updateID"`
	}
	err := json.Unmarshal([]byte(entry.ResponseBody), &destroy)
	if entry.Status != http.StatusOK || err != nil || destroy.ID == "" {
		t.Fatal("missing destroy update ID")
	}
	return destroy.ID
}
