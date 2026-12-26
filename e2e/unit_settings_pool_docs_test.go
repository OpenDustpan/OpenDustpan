//go:build e2e

package e2e_test

import (
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"reflect"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/e2e"
	"opendustpan.org/opendustpan/pkg/access"
)

// Only these fixed commands reach the shell. The page is comparison data.
const (
	listPoolUnits = `printf 'Authorization: Bearer %s\n' "$MAINTAINER" | curl -q -sS -H @- -w '\n%{http_code}\n' \
  "$SERVER/api/dustpan/v1/namespaces/acme/units"`
	readPoolSettings = `printf 'Authorization: Bearer %s\n' "$MAINTAINER" | curl -q -sS -H @- -w '\n%{http_code}\n' \
  "$SERVER/api/dustpan/v1/namespaces/acme/units/$UNIT_ID/settings"`
	savePoolSettings = `printf 'Authorization: Bearer %s\n' "$MAINTAINER" | curl -q -sS -H @- -w '\n%{http_code}\n' \
  -X PUT -H 'If-Match: "0"' \
  --json '{"pool":"'"$POOL_ID"'","codeLocation":{"repository":"acme/infra","ref":"main","directory":"net"}}' \
  "$SERVER/api/dustpan/v1/namespaces/acme/units/$UNIT_ID/settings"`
	requestPoolPlan = `printf 'Authorization: Bearer %s\n' "$PLANNER" | curl -q -sS -H @- -w '\n%{http_code}\n' \
  --json '{"unit":{"tool":"opentofu","name":"jobs-network"},"operation":"plan","reason":"review"}' \
  "$SERVER/api/dustpan/v1/namespaces/acme/jobs"`
	readPoolPlan = `printf 'Authorization: Bearer %s\n' "$PLANNER" | curl -q -sS -H @- -w '\n%{http_code}\n' \
  "$SERVER/api/dustpan/v1/namespaces/acme/jobs/$JOB_ID"`
)

// TestE2EUnitSettingsPoolDocs checks the guide in order on fresh stores.
func TestE2EUnitSettingsPoolDocs(t *testing.T) {
	t.Parallel()
	page, err := os.ReadFile("../docs/guides/unit-settings-pool.md")
	if err != nil {
		t.Fatal(err)
	}
	rest := string(page)
	for _, command := range []string{listPoolUnits, readPoolSettings, savePoolSettings, requestPoolPlan, readPoolPlan} {
		before, after, ok := strings.Cut(rest, "```sh\n"+command+"\n```")
		if !ok || strings.Contains(before, "```") {
			t.Fatal("unexpected or missing command in the unit settings guide")
		}
		rest = after
	}
	if strings.Contains(rest, "```") {
		t.Fatal("extra command in the unit settings guide")
	}
	stores, err := e2e.Databases()
	if err != nil {
		t.Fatal(err)
	}
	for _, store := range stores {
		t.Run(string(store), func(t *testing.T) {
			t.Parallel()
			if store == e2e.StorePostgres && e2e.PostgresURL() == "" {
				t.Skip("no PostgreSQL fixture")
			}
			env := e2e.NewEnvWithSignIn(t.Context(), t, e2e.NoCLI(), store)
			runPoolGuide(t, env)
		})
	}
}

func poolGuidePerson(t *testing.T, env *e2e.Env, role string) *scopePerson {
	t.Helper()
	person := scopeIssuePerson(t.Context(), t, env, "pool-"+role)
	principalCall(t.Context(), t, env, principalStep{
		http.MethodPost, "/api/server/namespaces/" + e2e.Namespace + "/grants",
		`{"subject":"principal:` + person.principal.ID + `","role":"` + role + `"}`, http.StatusCreated,
	}, nil)
	return person
}

func runPoolGuide(t *testing.T, env *e2e.Env) {
	t.Helper()
	poolID := realRunSetup(t, env)
	createJobsWorkspace(t, env)
	env.APIStepA(t.Context(), t, e2e.APIStepSpec{
		UserAgent: jobsAgent, Name: "add another jobs pool", Method: http.MethodPost,
		Path: "/api/dustpan/v1/namespaces/" + e2e.Namespace + "/runner-pools",
		Body: `{"name":"deploy","purpose":"jobs","lease":30000,"isolation":["process"]}`,
		Want: http.StatusCreated, Scheme: "token", Check: nil,
	})
	maintainer := poolGuidePerson(t, env, access.RoleMaintainer)
	planner := poolGuidePerson(t, env, access.RolePlanner)
	vars := make([]string, 0, 8)
	vars = append(vars, "PATH="+os.Getenv("PATH"), "SERVER="+env.URL, "CURL_CA_BUNDLE="+env.CABundle(),
		"MAINTAINER="+maintainer.token.Secret, "PLANNER="+planner.token.Secret, "POOL_ID="+poolID)
	run := func(step, command, status string) string {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), "sh", "-s")
		cmd.Stdin = strings.NewReader(command)
		cmd.Env = vars
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("%s: %v", step, err)
		}
		answer := splitAgentDocsAnswer(t, step, string(out))
		if answer.status != status {
			t.Fatalf("%s: got %s, want %s", step, answer.status, status)
		}
		return answer.body
	}
	var list unitListDoc
	err := json.Unmarshal([]byte(run("list units", listPoolUnits, "200")), &list)
	if err != nil || len(list.Units) != 1 ||
		list.Units[0].Name != jobsUnit || list.Units[0].UnitID == "" {
		t.Fatal("expected only the new workspace")
	}
	unitID := list.Units[0].UnitID
	vars = append(vars, "UNIT_ID="+unitID)
	if err = checkOrigins(0, nil)(run("read settings", readPoolSettings, "200")); err != nil {
		t.Fatal(err)
	}
	checkPoolSettings(t, run("save settings", savePoolSettings, "200"), unitID, poolID)
	checkPoolSettings(t, run("read back settings", readPoolSettings, "200"), unitID, poolID)

	plannerJobs(t, env, 0)
	checkPoolOverrides(t, env, planner)
	var created jobDoc
	err = json.Unmarshal([]byte(run("request plan", requestPoolPlan, "201")), &created)
	if err != nil || created.ID == "" {
		t.Fatal("missing job ID")
	}
	vars = append(vars, "JOB_ID="+created.ID)
	body := run("read plan", readPoolPlan, "200")
	checkStoredPlan(t, body, created.ID, unitID, poolID)
	plannerJobs(t, env, 1)
}

func checkPoolSettings(t *testing.T, body, unitID, poolID string) {
	t.Helper()
	var doc unitSettingsDoc
	if err := json.Unmarshal([]byte(body), &doc); err != nil || doc.UnitID != unitID || doc.Version != 1 {
		t.Fatal("wrong settings identity or version")
	}
	for key, value := range map[string]string{"pool": poolID, "repository": "acme/infra", "ref": "main", "directory": "net"} {
		if field := doc.Effect[key]; field.Origin != "unit" || field.Value != value {
			t.Fatalf("wrong stored %s: %v", key, field)
		}
	}
}

func checkStoredPlan(t *testing.T, body, jobID, unitID, poolID string) {
	t.Helper()
	var job jobDoc
	unit := jobDocUnit{ID: unitID, Name: jobsUnit, Tool: "OpenTofu"}
	err := json.Unmarshal([]byte(body), &job)
	if err != nil || job.ID != jobID || job.Namespace != e2e.Namespace || job.Unit != unit ||
		job.Operation != "plan" || job.PoolID != poolID || job.Pool != jobsPool || job.State != "dispatched" {
		t.Fatalf("unexpected plan: %+v", job)
	}
	check := inDoc(
		`"location":{"repository":"acme/infra","ref":"main","directory":"net","source":"unit"}`,
		`"defaulted":["pool","location"]`,
	)
	if err := check(body); err != nil {
		t.Fatal(err)
	}
}

func checkPoolOverrides(t *testing.T, env *e2e.Env, planner *scopePerson) {
	t.Helper()
	for _, tc := range []struct{ override, action, kind string }{
		{`"pool":"deploy"`, "namespace:manage-runners", "namespace"},
		{`"location":{"repository":"acme/infra","ref":"main","directory":"other"}`, "unit:define-steps", "unit"},
	} {
		step := plannerStart("plan", http.StatusForbidden, func(body string) error {
			var got map[string]any
			if err := json.Unmarshal([]byte(body), &got); err != nil {
				t.Fatal(err)
			}
			expected := map[string]any{
				"code": float64(http.StatusForbidden), "errorCode": "access.denied",
				"message":   "forbidden: you need the action " + tc.action + " on this " + tc.kind,
				"errorArgs": map[string]any{"action": tc.action, "objectKind": tc.kind},
			}
			if !reflect.DeepEqual(got, expected) {
				t.Fatalf("unexpected denial for %s", tc.action)
			}
			return nil
		})
		step.Body = strings.TrimSuffix(step.Body, "}") + "," + tc.override + "}"
		env.APIStep(t.Context(), t, planner.token.Secret, step)
		plannerJobs(t, env, 0)
	}
	entries, err := fetchAuditEntries(t.Context(), env, e2e.Namespace)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"unit:define-steps": "opentofu:acme/jobs-network", "namespace:manage-runners": "acme"}
	for i := range entries {
		entry := &entries[i]
		if entry.Subject != planner.principal.Subject {
			continue
		}
		scope, ok := want[entry.Action]
		if !ok || entry.Object != scope || entry.Outcome != "denied" ||
			entry.Reason != "denied by policy on POST /api/dustpan/v1/namespaces/{namespace}/jobs" {
			t.Fatal("unexpected planner audit entry")
		}
		delete(want, entry.Action)
	}
	if len(want) != 0 {
		t.Fatalf("missing planner denials: %v", want)
	}
}
