//go:build e2e

package e2e_test

import (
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

func checkStackRemoval(t *testing.T, cli e2e.Install, store e2e.Store) {
	t.Helper()
	ctx := t.Context()
	env := e2e.NewEnvWithSignIn(ctx, t, cli, store)
	env.CreateNamespace(ctx, t, refusalNamespace)
	admin := issueRefusalPerson(ctx, t, env, "ann", "admin")
	env.WritePulumiProject(t, refusedProgram)
	if res := runRefusalCLI(t, env, cli, admin, "stack", "init", refusalNamespace+"/prod"); res.ExitCode != 0 {
		t.Fatalf("stack init exited with %d", res.ExitCode)
	}
	original := removalStackID(t, env)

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
	checkRemovalAudit(t, env)
	if removalStackID(t, env) != original {
		t.Fatal("stack ID changed after refusal")
	}

	removeTrigger()
	if retry := remove(); retry.ExitCode != 0 {
		t.Fatalf("stack rm after trigger removal exited with %d", retry.ExitCode)
	}
	_, status, err = env.StackID(ctx, refusalNamespace, "web", "prod")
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
		t.Error("expected stack rm to fail with the count and force hint")
	}
	if strings.Contains(strings.ToLower(output), "resources") {
		t.Error("stack rm reported resources on an empty stack")
	}
	for _, value := range hidden {
		if strings.Contains(output, value) {
			t.Error("stack rm disclosed the follower or trigger")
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
