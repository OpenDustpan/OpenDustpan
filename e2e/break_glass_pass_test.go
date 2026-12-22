//go:build e2e

package e2e_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"testing"

	"opendustpan.org/opendustpan/e2e"
	"opendustpan.org/opendustpan/pkg/gate"
)

// brokenGateProject is the project of the scenario. The first value is the
// address of the workspace, three times, and the last one the output.
const brokenGateProject = `terraform {
  backend "http" {
    address        = %q
    lock_address   = %q
    unlock_address = %q
  }
}

output "greeting" {
  value = %q
}
`

// brokenCondition passes the checks of a save and fails at each evaluation: the
// sum is above the largest integer.
const brokenCondition = "context.state.available || context.state.resources + 9223372036854775807 + 1 > 0"

// recordInText finds the ID of a decision record in the text of a refusal.
var recordInText = regexp.MustCompile(`gdr-[a-z0-9]{20}`)

// TestTofuHTTPBreakGlassPass proves the break-glass of a gate in error with the
// real OpenTofu CLI on the http backend: the gate refuses the lock of an apply,
// the person gets a pass for the decision record in a console session with a
// fresh sign-in, the CLI sends the pass with the setting headers of the backend
// and the apply goes on, and the next apply with the same pass is refused.
func TestTofuHTTPBreakGlassPass(t *testing.T) {
	t.Parallel()

	tool := e2e.OpenTofu()

	if runtime.GOOS != "linux" {
		// OpenTofu must trust the test server's certificate, and Go honors
		// SSL_CERT_FILE only on Linux; elsewhere it uses the system store.
		t.Skipf("the OpenTofu suite needs Linux, not %s", runtime.GOOS)
	}

	fetcher := sharedFetcher(t)

	databases, err := e2e.Databases()
	if err != nil {
		t.Fatalf("stores: %v", err)
	}

	for _, label := range tool.Versions() {
		t.Run(label, func(t *testing.T) {
			t.Parallel()

			installCtx, cancel := context.WithTimeout(t.Context(), installLimit)
			defer cancel()

			cli, err := fetcher.Install(installCtx, tool, label)
			if err != nil {
				t.Fatalf("install %s %s: %v", tool.Name, label, err)
			}

			for _, db := range databases {
				t.Run(string(db), func(t *testing.T) {
					t.Parallel()
					runBreakGlassPassOnStore(t, cli, db)
				})
			}
		})
	}
}

// breakPassRun is one run of the scenario.
type breakPassRun struct {
	t       *testing.T
	env     *e2e.Env
	cliEnv  []string
	path    string
	console func(e2e.SessionRequest) (int, string)
}

// runBreakGlassPassOnStore runs the scenario on one store.
func runBreakGlassPassOnStore(t *testing.T, cli e2e.Install, store e2e.Store) {
	t.Helper()

	if store == e2e.StorePostgres && e2e.PostgresURL() == "" {
		t.Skip("set DUSTPAN_TEST_POSTGRES_URL to run the PostgreSQL suite")
	}

	ctx := t.Context()
	env := e2e.NewEnvWithSignIn(ctx, t, cli, store)
	person := breakPassPerson(ctx, t, env)

	r := &breakPassRun{
		t: t, env: env,
		cliEnv: []string{
			"TF_HTTP_USERNAME=dustpan",
			"TF_HTTP_PASSWORD=" + env.PersonalToken(ctx, t, person.ID, "break-glass").Secret,
		},
		path:    "/tofu/state/" + e2e.Namespace + "/" + e2e.Workspace,
		console: env.FreshSession(ctx, t, person.ID),
	}

	r.write("first")
	r.tofu("break-glass: init", false, "init", "-input=false", "-no-color")
	r.apply("break-glass: apply with no gate", false)

	var broken gate.Gate

	broken.Scope, broken.ID = gate.NamespaceScope(e2e.Namespace), "broken-e2e"
	broken.DecisionPoint = gate.PointStateWrite
	broken.Condition, broken.Outcome, broken.Message = brokenCondition, gate.OutcomeDeny, "No writes"
	broken.Mode, broken.OnError = gate.ModeEnforce, gate.OnErrorFail

	if err := env.PutGate(ctx, t, broken); err != nil {
		t.Fatalf("save the gate that fails: %v", err)
	}

	r.write("second")
	r.apply("break-glass: apply under the gate in error", true)
	record := r.refusedRecord("break-glass: apply under the gate in error")

	r.checkTokenGetsNoPass(record)

	r.sendPass(r.issue(record))
	r.apply("break-glass: apply with the pass", false)
	r.env.Step(ctx, t, e2e.StepSpec{
		Check: contains(`"second"`), Name: "break-glass: state after the pass", Args: []string{"state", "pull"},
		Env: r.cliEnv, Stdin: "", Fail: false, Redact: false,
	})

	r.checkOverrides()

	r.write("third")
	r.apply("break-glass: apply with the used pass", true)
	r.refusedRecord("break-glass: apply with the used pass")
}

// breakPassPerson makes a person who writes state in the namespace and holds
// the action of the break-glass through a custom role. The bootstrap token makes
// both, because no built-in role holds the action and a granter must hold each
// action that it gives.
func breakPassPerson(ctx context.Context, t *testing.T, env *e2e.Env) e2ePrincipal {
	t.Helper()

	person := expiryPerson(ctx, t, env, "gwen")

	var breaker struct {
		ID string `json:"id"`
	}

	principalCallWithToken(ctx, t, env, principalStep{
		http.MethodPost, "/api/server/roles", `{"name":"gate-breaker","actions":["namespace:break-gate-error"]}`,
		http.StatusCreated,
	}, &breaker)

	for _, role := range []string{"maintainer", breaker.ID} {
		principalCallWithToken(ctx, t, env, principalStep{
			http.MethodPost, "/api/server/namespaces/" + e2e.Namespace + "/grants",
			`{"subject":"principal:` + person.ID + `","role":"` + role + `"}`, http.StatusCreated,
		}, nil)
	}

	return person
}

// write writes the project with the output greeting.
func (r *breakPassRun) write(greeting string) {
	r.t.Helper()

	address := r.env.URL + r.path
	config := fmt.Sprintf(brokenGateProject, address, address, address, greeting)

	if err := os.WriteFile(filepath.Join(r.env.ProjectDir(), "main.tf"), []byte(config), 0o600); err != nil {
		r.t.Fatalf("write the project: %v", err)
	}
}

func (r *breakPassRun) tofu(name string, fail bool, args ...string) {
	r.t.Helper()

	r.env.Step(r.t.Context(), r.t, e2e.StepSpec{
		Check: nil, Name: name, Args: args, Env: r.cliEnv, Stdin: "", Fail: fail, Redact: false,
	})
}

func (r *breakPassRun) apply(name string, fail bool) {
	r.t.Helper()

	r.tofu(name, fail, "apply", "-input=false", "-auto-approve", "-no-color", "-lock-timeout=0s")
}

// refusedRecord checks that the server answered the lock of the step with 403
// for a gate in error, and returns the ID of the decision record.
func (r *breakPassRun) refusedRecord(step string) string {
	r.t.Helper()

	entries := r.env.Recorder.Entries()
	for i := range entries {
		e := &entries[i]
		if e.Step != step || e.Method != "LOCK" {
			continue
		}

		if err := checkRefusalBody(e, []string{"gate.rule-failed"}); err != nil {
			r.t.Fatal(err)
		}

		if id := recordInText.FindString(e.ResponseBody); id != "" {
			return id
		}
	}

	r.t.Fatalf("step %q has no refused lock with a decision record", step)

	return ""
}

// passPath is the route that issues a pass for record.
func passPath(record string) string {
	return "/api/dustpan/v1/namespaces/" + e2e.Namespace + "/decision-records/" + record + "/break-glass"
}

const breakReasonBody = `{"reason":"incident 42: the gate text is broken"}`

// checkTokenGetsNoPass checks that an access token gets no pass.
func (r *breakPassRun) checkTokenGetsNoPass(record string) {
	r.t.Helper()

	status, body, err := r.env.ServerAPIStatus(r.t.Context(), http.MethodPost, passPath(record), breakReasonBody)
	if err != nil || status != http.StatusForbidden {
		r.t.Fatalf("a pass for an access token = %d, %v: %s, want 403", status, err, body)
	}
}

// issue gets a pass for record with the console session of the person.
func (r *breakPassRun) issue(record string) string {
	r.t.Helper()

	status, body := r.console(e2e.SessionRequest{Method: http.MethodPost, Path: passPath(record), Body: breakReasonBody})
	if status != http.StatusCreated {
		r.t.Fatalf("issue the pass = %d: %s, want 201", status, body)
	}

	var pass struct {
		ID        string `json:"id"`
		Operation string `json:"operation"`
	}

	if err := json.Unmarshal([]byte(body), &pass); err != nil || pass.ID == "" || pass.Operation != "lock" {
		r.t.Fatalf("pass = %s, %v, want an ID and the operation lock", body, err)
	}

	return pass.ID
}

// sendPass configures the backend with the header that names pass.
func (r *breakPassRun) sendPass(pass string) {
	r.t.Helper()

	file := filepath.Join(r.t.TempDir(), "break-glass.tfbackend")
	if err := os.WriteFile(file, []byte("headers = { \"X-Dustpan-Break-Glass-Pass\" = \""+pass+"\" }\n"), 0o600); err != nil {
		r.t.Fatalf("write the backend settings: %v", err)
	}

	r.tofu("break-glass: init with the pass", false,
		"init", "-reconfigure", "-input=false", "-no-color", "-backend-config="+file)
}

// overrideEntry is the part of an audit entry that the scenario reads.
type overrideEntry struct {
	Action  string `json:"action"`
	Kind    string `json:"kind"`
	Outcome string `json:"outcome"`
	Reason  string `json:"reason"`
}

// checkOverrides checks that the issue and the use of the pass have one audit
// entry of the kind override each, and that the issue holds the reason.
func (r *breakPassRun) checkOverrides() {
	r.t.Helper()

	status, body, err := r.env.ServerAPIStatus(
		r.t.Context(), http.MethodGet, "/api/audit/entries?organization="+e2e.Namespace, "",
	)
	if err != nil || status != http.StatusOK {
		r.t.Fatalf("read the audit log = %d, %v: %s", status, err, body)
	}

	var got struct {
		Entries []overrideEntry `json:"entries"`
	}

	if err = json.Unmarshal([]byte(body), &got); err != nil {
		r.t.Fatalf("decode the audit log: %v", err)
	}

	total, reasons := 0, 0

	for _, e := range got.Entries {
		if e.Action != "namespace:break-gate-error" || e.Kind != "override" || e.Outcome != "success" {
			continue
		}

		total++

		if e.Reason == "incident 42: the gate text is broken" {
			reasons++
		}
	}

	if total != 2 || reasons == 0 {
		r.t.Fatalf("override entries = %d with the reason in %d, want 2 with the reason: %s", total, reasons, body)
	}
}
